package conference

import (
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
)

// Conference is one conference. Everything but the fields set by create is
// used on its loop only.
type Conference struct {
	s       *Service
	loop    *ua.Loop
	id, uri string
	route   string // the creator's S-CSCF, for the INVITEs we send
	from    string // the creator's From, without tag
	privacy string // the creator's Privacy
	service []sip.Header
	created time.Time
	log     *slog.Logger

	room    *mixer.Room
	creator *party
	parties []*party // those that left stay, for the notifications
	subs    []*watcher
	joins   int // parties so far
	over    bool
}

// Status values of RFC 4575 §5.7.3.
const (
	dialingIn    = "dialing-in"
	dialingOut   = "dialing-out"
	connected    = "connected"
	onHold       = "on-hold"
	disconnected = "disconnected"
)

// party is one user in the conference, and the handler of the call with it.
type party struct {
	c          *Conference
	n          int // which party it is, for one that is not named
	hold       bool
	who        identity
	status     string
	call       *ua.Session
	audio      *mixer.Party
	sdp        mixer.Description
	report     *ua.Subscription // to the user whose REFER brought it in
	ring       *ua.Timer
	unanswered bool
}

// start answers the INVITE that creates the conference.
func (c *Conference) start(tx *txn.Server, who identity, refuse func(int, string)) {
	c.room = c.s.mix.NewRoom()
	c.joins = 1
	c.creator = &party{c: c, n: 1, who: who, status: dialingIn}
	c.parties = []*party{c.creator}
	if err := c.creator.listen(); err != nil {
		c.log.Warn("conference: no media port", "err", err)
		refuse(503, "no media port")
		c.end("no media port")
		return
	}
	// TS 24.147 §5.3.2.3.1 — the conference URI in Contact, with "isfocus".
	// Preconditions that the phone does not require are left without an answer,
	// so the 200 comes at once.
	s, err := c.s.agent.Answer(c.loop, tx, c.identity(tx.Req), c.creator)
	if err != nil {
		c.end(err.Error())
		return
	}
	c.creator.call = s
	if !c.over {
		c.s.Counters.Created.Add(1)
		c.log.Info("conference created", "by", who.uri, "call_id", tx.Req.Get("Call-ID"))
	}
}

// identity is how the conference appears in a dialog: one that the request in
// starts, or one of ours (nil).
func (c *Conference) identity(in *sip.Message) ua.Identity {
	return ua.Identity{Contact: "<" + c.uri + ">;isfocus", Request: c.s.net.Requests(in), Response: c.s.net.Response}
}

// end is the one way a conference ends (TS 24.147 §5.3.2.7): every party is
// removed, and the URI is no longer allocated.
func (c *Conference) end(why string) {
	if c.over {
		return
	}
	c.over = true
	for _, p := range c.parties {
		if p.call != nil {
			p.call.End(why)
		}
	}
	for _, w := range slices.Clone(c.subs) {
		w.sub.End("noresource") // §5.3.3.4; RFC 6665 §4.1.3
	}
	c.room.Close()
	c.s.mu.Lock()
	delete(c.s.confs, c.id)
	c.s.mu.Unlock()
	c.log.Info("conference ended", "why", why, "lasted", time.Since(c.created).Round(time.Second))
	// The BYEs still wait for their answers, and may have to be repeated.
	c.loop.Idle(func() {
		c.loop.Stop()
		c.s.wg.Done()
	})
}

// here counts the parties that are in the conference or being brought in.
func (c *Conference) here() (n int) {
	for _, p := range c.parties {
		if p.status != disconnected {
			n++
		}
	}
	return n
}

func (c *Conference) info() Info {
	i := Info{ID: c.id, Created: c.created}
	for _, p := range c.parties {
		if p.status == disconnected {
			continue
		}
		x := Party{URI: p.who.uri, Status: p.status, Creator: p == c.creator}
		if p.audio != nil {
			x.Audio = p.audio.Stats()
		}
		i.Parties = append(i.Parties, x)
	}
	return i
}

// outside is a request to the conference URI outside any dialog.
func (c *Conference) outside(tx *txn.Server, who identity, refuse func(int, string)) {
	if c.over {
		refuse(404, "the conference is over")
		return
	}
	id := c.identity(tx.Req)
	switch tx.Req.Method {
	case "SUBSCRIBE":
		// RFC 4575 §3.5 — "all users in the conference be allowed to subscribe".
		p := c.find(who.uri)
		if p == nil {
			refuse(403, "not in the conference")
			return
		}
		if ua.Event(tx.Req) != eventPackage {
			refuse(489, "unknown event package")
			return
		}
		w := &watcher{c: c, p: p}
		c.subs = append(c.subs, w)
		sub, err := c.s.agent.Subscribe(c.loop, tx, id, w.options())
		if err != nil {
			w.gone()
			return
		}
		w.sub = sub
	case "REFER":
		r, err := c.s.agent.Referral(c.loop, tx, id)
		if err == nil {
			c.refer(r, c.find(who.uri))
		}
	case "INVITE":
		// TS 24.147 §5.3.2.4.1 leaves to the operator who may join by calling
		// the conference URI. Nobody may: parties are brought in by the
		// creator (IR.92 §2.3.3).
		refuse(403, "joining by the conference URI is not offered")
	default:
		c.s.reply(tx, 405, func(r *sip.Message) { r.Set("Allow", ua.Allow) })
	}
}

// find returns the party that is in the conference with this identity.
func (c *Conference) find(uri string) *party {
	for _, p := range c.parties {
		if p.status != disconnected && same(p.who.uri, uri) {
			return p
		}
	}
	return nil
}

// refer is TS 24.147 §5.3.2.5.2 (bring a party in) and §5.3.2.6.2.2 (remove
// one). from is who sent it, nil for a stranger. Only the creator may: the
// specifications leave that to the operator; in GSM, too, the served
// subscriber controls the call (TS 22.084 §1.3.8).
func (c *Conference) refer(r *ua.Referral, from *party) {
	refuse := func(code int, why string) {
		c.s.Counters.Refused.Add(1)
		c.log.Info("conference: REFER refused", "code", code, "why", why)
		r.Reject(code)
	}
	if from == nil || from != c.creator {
		refuse(403, "only the creator adds and removes parties")
		return
	}
	t, err := parseReferTo(r.Msg)
	if err != nil {
		refuse(400, "bad Refer-To")
		return
	}
	t.uri = c.s.net.Target(c.creator.who.uri, t.uri)
	switch t.method {
	case "BYE":
		c.remove(r, t, refuse)
	case "INVITE":
		c.invite(r, t, refuse)
	default:
		refuse(603, "method "+t.method+" in Refer-To") // RFC 3515 §2.4.2
	}
}

func (c *Conference) remove(r *ua.Referral, t referTo, refuse func(int, string)) {
	if same(t.uri, c.uri) { // step 5: the conference URI means everybody
		r.Accept(c.s.set.RingTime).Report(200, "OK")
		c.end("ended by the creator")
		return
	}
	p := c.find(t.uri)
	if p == nil || p.call == nil {
		refuse(404, "not in the conference") // step 2
		return
	}
	sub := r.Accept(c.s.set.RingTime)
	p.call.End("removed by the creator")
	sub.Report(200, "OK")
}

func (c *Conference) invite(r *ua.Referral, t referTo, refuse func(int, string)) {
	if c.here() >= c.s.set.MaxParties {
		// OPEN: neither TS 24.147 nor RFC 4579 names a code for a full
		// conference. 486: the conference is busy, and the creator's own call
		// with that party stays as it is.
		refuse(486, "the conference is full")
		return
	}
	if c.s.net.Barred(c.creator.who.uri, t.uri) {
		refuse(603, "barred by the creator's outgoing barring") // TS 24.605 §4.6.9
		return
	}
	p := &party{c: c, who: identity{uri: t.uri}, status: dialingOut}
	if err := p.listen(); err != nil {
		c.log.Warn("conference: no media port", "err", err)
		refuse(503, "no media port")
		return
	}
	c.parties = slices.DeleteFunc(c.parties, func(o *party) bool { return o.status == disconnected && same(o.who.uri, t.uri) })
	c.joins++
	p.n = c.joins
	c.parties = append(c.parties, p)
	p.report = r.Accept(c.s.set.RingTime + time.Minute)
	// TS 24.147 §5.3.2.5.4 — P-Asserted-Identity and Contact are the conference
	// URI. TS 24.229 §5.7.3 — the user whose service profile applies is in
	// P-Served-User then. From is the creator (operator, 2026-12-22): it is
	// what the other side can show.
	header := append(slices.Clone(c.service),
		sip.Header{Name: "P-Asserted-Identity", Value: "<" + c.uri + ">"},
		sip.Header{Name: "P-Served-User", Value: "<" + c.creator.who.uri + ">"})
	if c.privacy != "" {
		header = append(header, sip.Header{Name: "Privacy", Value: c.privacy})
	}
	if v := referredBy(r.Msg, c.creator.who); v != "" {
		header = append(header, sip.Header{Name: "Referred-By", Value: v})
	}
	if t.replaces != "" {
		header = append(header, sip.Header{Name: "Replaces", Value: t.replaces}) // step 4a
	}
	c.log.Info("conference: bringing in a party", "party", t.uri, "replaces", t.replaces != "")
	p.ring = c.loop.After(c.s.set.RingTime, func() {
		p.unanswered = true
		p.call.End("no answer")
	})
	p.call = c.s.agent.Call(c.loop, ua.Call{Target: t.uri, From: c.from, To: "<" + t.uri + ">", Route: []string{c.route},
		Header: header, SDP: p.offer()}, c.identity(nil), p)
}

// referredBy is TS 24.605 §4.5.2.2.1 and §4.6.5, for the INVITE that a REFER
// asks for. The user of the REFER is known: it is the creator.
func referredBy(m *sip.Message, who identity) string {
	have := m.Get("Referred-By")
	if have == "" {
		have = m.Get("b") // compact form, RFC 3892 §3
	}
	privacy := privacyOf(m)
	if slices.Contains(privacy, "user") || have == "" && slices.Contains(privacy, "header") {
		return ""
	}
	if n, err := sip.ParseNameAddr(have); have != "" && err == nil && same(n.URI, who.uri) {
		return have
	}
	return "<" + who.uri + ">"
}

// referTo is what a REFER asks for (RFC 3515 §2.1).
type referTo struct {
	uri      string // without the method parameter and header fields
	method   string
	replaces string
}

// parseReferTo reads Refer-To. Of the header fields in its URI only Replaces is
// used (TS 24.147 §5.3.2.5.4 step 4a): RFC 3261 §19.1.5 warns of the others.
func parseReferTo(m *sip.Message) (referTo, error) {
	list, err := m.List("Refer-To")
	if err == nil && len(list) == 0 {
		list, err = m.List("r") // compact form
	}
	if err != nil || len(list) != 1 { // RFC 3515 §2.4.2: exactly one
		return referTo{}, sip.ErrURI
	}
	n, err := sip.ParseNameAddr(list[0])
	if err != nil {
		return referTo{}, err
	}
	u, err := sip.ParseURI(n.URI)
	if err != nil {
		return referTo{}, err
	}
	t := referTo{method: "INVITE"}
	if u.Scheme == "tel" {
		t.uri = u.String()
		return t, nil
	}
	if !u.IsSIP() {
		return referTo{}, sip.ErrURI
	}
	if v, ok := u.Params.Get("method"); ok {
		t.method = strings.ToUpper(v)
		u.Params.Del("method")
	}
	for h := range strings.SplitSeq(u.Headers, "&") {
		name, v, _ := strings.Cut(h, "=")
		if !strings.EqualFold(name, "Replaces") {
			continue
		}
		if v, err = url.PathUnescape(v); err != nil || strings.ContainsAny(v, "\r\n") {
			return referTo{}, sip.ErrURI
		}
		t.replaces = v
	}
	u.Headers = ""
	t.uri = u.String()
	return t, nil
}

// changed tells the subscribers (RFC 4575 §3.6).
func (c *Conference) changed() {
	if c.over {
		return
	}
	for _, w := range slices.Clone(c.subs) {
		w.tell()
	}
}

func (p *party) listen() (err error) {
	p.audio, err = p.c.room.Add(func() {
		p.c.loop.Post(func() {
			if p.call != nil {
				p.call.End("no audio from the party")
			}
		})
	})
	return err
}

// set puts a status in use.
func (p *party) set(status string) {
	if p.status != status {
		p.status = status
		p.c.changed()
	}
}

// Offer implements ua.Handler.
func (p *party) Offer(_ *ua.Session, offer []byte) []byte {
	s, body, err := p.sdp.Answer(offer, p.c.s.set.Media.Address, p.audio.Port(), nil)
	if err == nil {
		err = p.audio.Set(s)
	}
	if err != nil {
		p.c.log.Info("conference: offer refused", "party", p.who.uri, "err", err)
		return nil
	}
	p.held(s)
	return body
}

func (p *party) offer() []byte { return p.sdp.Offer(p.c.s.set.Media.Address, p.audio.Port()) }

// MakeOffer implements ua.Handler.
func (p *party) MakeOffer(*ua.Session) []byte { return p.offer() }

// Answer implements ua.Handler.
func (p *party) Answer(_ *ua.Session, body []byte) bool {
	s, err := mixer.ReadAnswer(body)
	if err == nil {
		err = p.audio.Set(s)
	}
	if err != nil {
		p.c.log.Info("conference: answer not usable", "party", p.who.uri, "err", err)
		return false
	}
	p.held(s)
	return true
}

// held follows hold and resume (TS 24.605 §4.6.1). The other parties go on. A
// party that only listens (recvonly) counts as on hold: it is not mixed in.
func (p *party) held(s mixer.Stream) {
	p.hold = !s.Receive
	if p.status == connected || p.status == onHold {
		p.joined()
	}
}

func (p *party) joined() {
	if p.hold {
		p.set(onHold)
	} else {
		p.set(connected)
	}
}

// Progress implements ua.Handler. TS 24.147 §5.3.2.5.2 step 6.
func (p *party) Progress(_ *ua.Session, r *sip.Message) {
	if p.report != nil {
		p.report.Report(r.StatusCode, r.Reason)
	}
}

// Established implements ua.Handler.
func (p *party) Established(_ *ua.Session, r *sip.Message) {
	p.ring.Stop()
	if p != p.c.creator {
		// TIR: the 200 asks to withhold the identity (TS 24.605 §4.6.3).
		p.who.hidden = restricted(r)
		p.c.s.Counters.Joined.Add(1)
		p.report.Report(200, "OK")
	}
	p.c.log.Info("conference: party joined", "party", p.who.uri)
	p.joined()
}

// Ended implements ua.Handler: every way a party leaves.
func (p *party) Ended(_ *ua.Session, code int, why string) {
	p.ring.Stop()
	if p.audio != nil {
		p.audio.Close()
	}
	c := p.c
	joined := p.status == connected || p.status == onHold
	if !joined && p.report != nil {
		c.s.Counters.NotJoined.Add(1)
		if p.unanswered {
			code = 408
		} else if code == 0 {
			code = 487
		}
		p.report.Report(code, sip.Reason(code))
	}
	c.log.Info("conference: party left", "party", p.who.uri, "why", why, "code", code)
	p.status = disconnected
	// TS 24.147 §5.3.3.3 — whoever has left is no longer notified.
	for _, w := range slices.Clone(c.subs) {
		if w.p == p && w.sub != nil {
			w.sub.End("noresource")
		}
	}
	switch {
	case p == c.creator && (c.s.set.EndWithCreator || !joined):
		c.end("the creator left")
	case c.here() == 0:
		c.end("the last party left")
	default:
		c.changed()
	}
}

// Refer implements ua.Handler.
func (p *party) Refer(r *ua.Referral) { p.c.refer(r, p) }

// Subscribe implements ua.OnSubscribe: IR.92 §2.3.3 also wants the
// subscription inside the INVITE's dialog, for older phones.
func (p *party) Subscribe(_ *ua.Session, m *sip.Message) (ua.SubscriptionOptions, int) {
	if ua.Event(m) != eventPackage {
		return ua.SubscriptionOptions{}, 489
	}
	w := &watcher{c: p.c, p: p}
	p.c.subs = append(p.c.subs, w)
	return w.options(), 0
}
