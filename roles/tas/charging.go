package tas

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/b2bua"
	"vectorcore-tas/internal/ro"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/roles/tas/announce"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/conference"
)

// The charging module (docs/plans/m4-ro.md). A call whose user pays goes
// through the TAS as a routeing B2BUA (TS 24.229 §5.7.5), because a proxy
// cannot end a call: §5.7.5.3 — "An AS may initiate a call release ... The AS
// shall simultaneously send the BYE request for both dialogs managed by the
// B2BUA." Which calls these are is decided by the iFC that names the module.
//
// Each call has one Ro session (internal/ro): asked for before the INVITE goes
// on, told of the answer, and ended with the call, whichever way it ends
// (Ended).

// charging is the Ro client and its settings.
type charging struct {
	ocs *ro.Client
	set *ChargingSettings
}

// UseCharging switches the charging module on. Call it before requests arrive.
func (t *TAS) UseCharging(ocs *ro.Client, set *ChargingSettings) {
	t.charging.Store(&charging{ocs, set})
}

// payer is who pays for an initial INVITE sent to the charging module.
type payer struct {
	uri        string // P-Served-User
	forwarding bool   // for the part of the call that the user forwarded
}

// payer reads who pays. why is set when nobody does: the call then passes the
// proxy, without the OCS.
func (t *TAS) payer(m *sip.Message) (p payer, why string) {
	n, err := sip.ParseNameAddr(m.Get("P-Served-User"))
	if err != nil {
		// OPEN: TS 32.260 §5.1.6 — without P-Served-User the served user is not
		// known for certain. The S-CSCF must send it (docs/ifc.md).
		return p, "no P-Served-User"
	}
	p.uri = n.URI
	sescase, _ := n.Params.Get("sescase")
	// RFC 8498 §6 — "orig-cdiv" stands in place of sescase.
	if _, p.forwarding = n.Params.Get("orig-cdiv"); !p.forwarding && !strings.EqualFold(sescase, "orig") {
		return p, "not an originating or forwarded call"
	}
	// Emergency calls never wait for charging (plan, §6). The P-CSCF sends them
	// to the E-CSCF; this is for any that come here.
	set := t.cfg()
	if t.emergency(m, set) {
		return p, "emergency call"
	}
	// Operator decision 2026-12-23 (plan, decision 11).
	if ch := t.charging.Load(); p.forwarding && ch != nil && !ch.set.Voicemail && set.MMTel != nil && set.MMTel.Voicemail.Is(m.RequestURI) {
		return p, "forwarded to voicemail"
	}
	return p, ""
}

// charged is the B2BUA of the charging module. It implements b2bua.Handler and
// b2bua.Maker.
type charged struct {
	t      *TAS
	engine *b2bua.Engine
	// side is the one SIP interface: both legs go to an S-CSCF.
	side  *b2bua.Side
	core  txn.Core
	layer b2bua.Layer
	// closing: the TAS stops; no new calls.
	closing atomic.Bool
}

// StartCalls starts the B2BUA. Call it before StartConferences and before
// requests arrive. It is there with the module off too: calls taken before
// it was switched off go on.
func (f *Front) StartCalls(l b2bua.Layer, w txn.Sender) {
	set := f.t.cfg()
	own := "sip:" + set.Addr.String()
	c := &charged{t: f.t, layer: l}
	c.side = &b2bua.Side{Name: "isc", Layer: l, Wire: w, Contact: own, RecordRoute: "<" + own + ";lr>", Timers: set.Timers}
	c.engine = b2bua.New(b2bua.Config{
		Resolve: func(_ *b2bua.Side, u sip.URI) []transport.Dest {
			list, err := f.t.dests(u)
			if err != nil {
				f.t.log.Warn("next hop not found", "host", u.Host, "err", err)
			}
			return list
		},
		KeepContact: contactCrosses,
	}, c, f.t.log)
	c.core = c.engine.Core(c.side)
	f.calls, f.t.calls = c, c
}

// contactCrosses is TS 24.229 §5.7.5.1 — "When an AS acts as a routeing B2BUA
// and the received Contact header field contains a media feature tag indicating
// a capability for which the Contact URI can be used by the remote party, the
// AS shall transparently forward the Contact header field"; NOTE 3 names
// isfocus, the address of a conference.
//
// OPEN: §5.7.5.1 — which other feature tags are of this kind is not listed.
func contactCrosses(v string) bool {
	n, err := sip.ParseNameAddr(v)
	if err != nil {
		return false
	}
	_, ok := n.Params.Get("isfocus")
	return ok
}

// request takes a request that belongs to the B2BUA and reports whether it did.
func (c *charged) request(tx *txn.Server, conf *conference.Service) bool {
	m := tx.Req
	switch {
	case m.Method == "CANCEL":
		// The caller's INVITE passes other modules with the same Call-ID and
		// tag, so the INVITE it cancels decides.
		inv := c.layer.FindInvite(m)
		if inv == nil || !c.engine.Owns(c.side, inv) && !c.mine(inv, conf) {
			return false
		}
	case !c.mine(tx, conf):
		return false
	case !inDialog(m):
		c.t.Counters.Requests.Add(1)
		if _, method, err := m.CSeq(); err != nil || method != m.Method {
			c.t.Counters.Rejected.Add(1)
			tx.Reply(400)
			return true
		}
	default:
		c.t.Counters.Requests.Add(1)
	}
	c.core.Request(tx)
	return true
}

// mine: a request inside one of our calls, or an initial INVITE sent to the
// charging module. An INVITE to our own conference factory only passes on: the
// parties are what is paid for (plan, decision 9), and the conference can end
// the call itself.
func (c *charged) mine(tx *txn.Server, conf *conference.Service) bool {
	m := tx.Req
	if inDialog(m) {
		return c.engine.Has(c.side, m)
	}
	if m.Method != "INVITE" || conf != nil && conf.Mine(m.RequestURI) {
		return false
	}
	own, _, ok := c.ownRoute(m)
	if !ok || c.t.charging.Load() == nil || !trusted(c.t.cfg().Trusted, tx.Src.Remote.Addr()) {
		return false // the proxy side refuses it (route)
	}
	if module, _ := moduleOf(own); module != moduleCharging {
		return false
	}
	_, why := c.t.payer(m)
	return why == ""
}

func (c *charged) ack(src transport.Source, m *sip.Message) bool {
	if !c.engine.Has(c.side, m) {
		return false
	}
	c.core.ACK(src, m)
	return true
}

// ownRoute splits the Route list: our own entry on top, and the rest.
func (c *charged) ownRoute(m *sip.Message) (own string, rest []string, ok bool) {
	routes, _ := m.List("Route")
	if len(routes) == 0 {
		return "", nil, false
	}
	n, err := sip.ParseNameAddr(routes[0])
	if err != nil {
		return "", nil, false
	}
	u, err := sip.ParseURI(n.URI)
	if err != nil || !c.t.Local(u) {
		return "", nil, false
	}
	return n.URI, routes[1:], true
}

// chargedCall is the module's state of one call (b2bua.Call.Data). Except for
// the part under mu it is used only from the call's goroutine.
type chargedCall struct {
	// ioi holds what the responses to an open request need.
	ioi map[ioiKey]ioiValues

	ro       *ro.Session
	info     ro.Information // as last sent
	payer    payer
	target   string // Request-URI; to a forwarding target it is that
	answered bool
	bye      bool     // a side hung up
	reasons  []string // Reason of the request that ended the call
	final    int      // the final response to an INVITE that was not answered

	mu      sync.Mutex
	call    *b2bua.Call // known from the first Relay on
	stopped *ro.Stop    // the OCS ended the service
}

// stop is ro's onStop: the granted service must end. TS 24.229 §5.7.5.3.
func (st *chargedCall) stop(why *ro.Stop) {
	st.mu.Lock()
	st.stopped = why
	call := st.call
	st.mu.Unlock()
	if call != nil {
		call.Release(why.Reason.String())
	}
}

// started notes the call; it reports false when the service was stopped before.
func (st *chargedCall) started(call *b2bua.Call) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.call = call
	return st.stopped == nil
}

// ioiKey names a request by the leg it came on and its CSeq.
type ioiKey struct {
	fromA bool
	cseq  string
}

type ioiValues struct{ orig, icid string }

// Route implements b2bua.Handler: TS 24.229 §5.7.5.2.1.
func (c *charged) Route(r *b2bua.Incoming) b2bua.Decision {
	set := c.t.cfg()
	refuse := func(code int, why string) b2bua.Decision {
		c.t.Counters.Rejected.Add(1)
		c.t.log.Info("request refused", "code", code, "why", why, "method", r.Msg.Method,
			"remote", r.Src.Remote, "call_id", r.Msg.Get("Call-ID"))
		return b2bua.Decision{Reject: code, Why: why}
	}
	_, rest, ok := c.ownRoute(r.Msg) // step 1
	if !ok {
		return refuse(400, "bad Route")
	}
	// Steps 4 and 6 — the remaining Route unchanged; its first entry, the
	// S-CSCF with the original dialog identifier, is the next hop.
	m := r.Msg.Clone()
	m.SetList("Route", rest)
	hops, code, why := c.t.nextHops(m, set)
	if code != 0 {
		return refuse(code, why)
	}
	target := b2bua.Target{Route: rest}
	for _, h := range hops {
		target.Dests = append(target.Dests, h.Dest)
	}
	if c.closing.Load() {
		return refuse(503, "the TAS stops")
	}
	st, why, err := c.ask(r.Msg)
	if err == nil && c.closing.Load() {
		err, why = errors.New("closing"), "the TAS stops"
		st.ro.End(ro.CauseAdministrative, st.info.AVP())
	}
	if err != nil {
		c.t.Counters.ChargingRefused.Add(1)
		d := refuse(c.refusalCode(st.payer), "charging: "+why)
		var stop *ro.Stop
		if errors.As(err, &stop) && stop.Reason == ro.StopCredit && !st.payer.forwarding {
			// Not for a forwarded call: "only the charged party should know"
			// (refusalCode).
			d.Edit = c.t.marked(announce.NoCredit)
		}
		return d
	}
	c.t.Counters.ChargedCalls.Add(1)
	return b2bua.Decision{Side: c.side, Targets: []b2bua.Target{target}, Data: st}
}

// ask opens the Ro session of a call and waits for the OCS: TS 32.260 §5.3.2.2
// — the INVITE goes on only when units were reserved. The caller has 100 Trying
// meanwhile. With an error the session is over.
func (c *charged) ask(m *sip.Message) (st *chargedCall, why string, err error) {
	ch := c.t.charging.Load()
	st = &chargedCall{ioi: map[ioiKey]ioiValues{}}
	if ch == nil {
		return st, "the module is off", errors.New("off")
	}
	st.payer, _ = c.t.payer(m)
	st.info, st.target = information(m, st.payer), m.RequestURI
	sv := ro.Service{ContextID: contextIMS, Subscriptions: subscriptions(st.payer.uri), RatingGroup: ch.set.RatingGroup, ServiceID: ch.set.ServiceID}
	if st.payer.forwarding {
		sv.ContextID = contextMMTel
	}
	log := c.t.log.With("served", st.payer.uri, "forwarding", st.payer.forwarding, "to", m.RequestURI, "call_id", m.Get("Call-ID"))
	if st.ro, err = ch.ocs.Start(sv, st.info.AVP(), st.stop); err != nil {
		log.Error("charging: no session", "err", err)
		return st, "no session with the OCS", err
	}
	// Granted ends by itself: Tx for each OCS.
	if err = st.ro.Granted(context.Background()); err != nil {
		why = err.Error()
		var stop *ro.Stop
		if errors.As(err, &stop) {
			why = stop.Reason.String()
		}
		log.Info("charging: call refused", "why", why, "ro_session", st.ro.ID())
		st.info.Cause = new(int32(c.refusalCode(st.payer)))
		st.ro.End(ro.CauseAdministrative, st.info.AVP())
		return st, why, err
	}
	log.Info("charging: call taken", "ro_session", st.ro.ID())
	return st, "", nil
}

// Service-Context-Id for Rel-17: TS 32.260 for the caller's call; TS 32.275
// (MMTel) for the part a user forwarded (plan, §3.1).
const (
	contextIMS   = "17.32260@3gpp.org"
	contextMMTel = "17.32275@3gpp.org"
)

const codeForbidden = 403

// refusalCode is the answer to the caller when the OCS lets no call through.
//
// TS 32.260 §5.3.2.3.2 A) — "the Response Code of the SIP response shall
// indicate the server understood the request but is refusing to fulfil it and
// that this request should not be repeated": 403 (RFC 3261 §21.4.4), also when
// the OCS did not answer. A 5xx would make the S-CSCF go on without us
// (DefaultHandling), and the call would not be charged.
//
// An operator without 2G/3G can choose 603 (charging.refusal_code), the code of
// a barred outgoing call (TS 24.611 §4.5.2.4.1). In the lab (2026-12-23) an
// iPhone answered with 403 tried the call again by CS fallback each time, was
// rejected by the MME (EMM cause #18) and left LTE for up to half a minute;
// after a 603 it stayed. TS 24.229 §L.5 describes that retry only for a 500 with
// a FAILURE_CAUSE Reason.
//
// "only the charged party should know that the IMS service is being rejected ...
// because of OCS interaction": a caller whose call was forwarded gets 480, as
// for a user who cannot be reached.
// The clause names no code for this case; 480 is the operator's decision
// (2026-12-23, docs/plans/m4-ro.md §1, decision 12).
func (c *charged) refusalCode(p payer) int {
	if p.forwarding {
		return 480
	}
	if ch := c.t.charging.Load(); ch != nil {
		return ch.set.RefusalCode
	}
	return codeForbidden
}

// subscriptions is Subscription-Id: the served user (TS 32.260 §5.1.6), by
// number when it has one (END_USER_E164: digits only) and by SIP URI.
func subscriptions(uri string) (out []ro.Subscription) {
	u, err := sip.ParseURI(uri)
	if err != nil {
		return nil // Start refuses a service without one
	}
	if n, _, ok := numberOf(u); ok && len(n) > 1 && n[0] == '+' && strings.Trim(n[1:], "0123456789") == "" {
		out = append(out, ro.Subscription{Type: ro.SubscriptionE164, Data: n[1:]})
	}
	if u.IsSIP() {
		out = append(out, ro.Subscription{Type: ro.SubscriptionSIPURI, Data: uri})
	}
	return out
}

// information is Service-Information for the INVITE m (plan, §3.4).
func information(m *sip.Message, p payer) ro.Information {
	pcv := m.Get("P-Charging-Vector")
	i := ro.Information{Method: m.Method, Role: ro.RoleOriginating, UserSessionID: m.Get("Call-ID"),
		Calling: uris(m, "P-Asserted-Identity"), Called: m.RequestURI, RequestAt: time.Now(),
		ICID: pcvParam(pcv, "icid-value"), OriginatingIOI: strings.Trim(pcvParam(pcv, "orig-ioi"), `"`), From: m.Get("From")}
	i.AccessNetwork, _ = m.List("P-Access-Network-Info")
	if p.forwarding {
		i.Role = ro.RoleForwarding
		hist, _ := m.List("History-Info")
		if mode, ok := serviceMode(m.RequestURI, hist); ok {
			i.Diversion = &ro.Diversion{Mode: mode, Count: uint32(max(1, cdiv.Count(hist))), Forwarder: p.uri}
		}
	}
	return i
}

// serviceMode is Service-Mode (TS 32.299 §7.2.193) of the last diversion: from
// the cause parameter of the Request-URI (TS 24.604 §4.5.2.6.2.2) or, without
// one, of the last History-Info entry that has one.
func serviceMode(ruri string, hist []string) (uint32, bool) {
	cause := cdiv.CauseOf(ruri)
	for i := len(hist) - 1; i >= 0 && cause == ""; i-- {
		if n, err := sip.ParseNameAddr(hist[i]); err == nil {
			cause = cdiv.CauseOf(n.URI)
		}
	}
	mode, ok := map[string]uint32{cdiv.CauseCFU: 0, cdiv.CauseCFB: 1, cdiv.CauseCFNR: 2, cdiv.CauseCFNL: 3,
		cdiv.CauseCDImmediate: 4, cdiv.CauseCDAlerting: 4, cdiv.CauseCFNRc: 5}[cause]
	return mode, ok
}

// uris are the URIs of a header field of name-addrs.
func uris(m *sip.Message, name string) (out []string) {
	list, _ := m.List(name)
	for _, v := range list {
		if n, err := sip.ParseNameAddr(v); err == nil {
			out = append(out, n.URI)
		}
	}
	return out
}

// note takes from a message that crosses the call, or that the engine answers
// with, what the OCS is told of it.
func (st *chargedCall) note(in, out *sip.Message, toward *b2bua.Leg) {
	if out.IsRequest() {
		switch {
		case out.Method == "INVITE" && st.info.OutgoingSessionID == "":
			st.info.OutgoingSessionID = out.Get("Call-ID")
		case out.Method == "BYE" && in != nil && !st.bye:
			st.bye = true
			st.reasons, _ = in.List("Reason")
		case out.Method == "CANCEL" && in != nil:
			st.reasons, _ = in.List("Reason")
		}
		return
	}
	_, method, _ := out.CSeq()
	if method != "INVITE" || !toward.IsA() || st.answered || out.StatusCode < 200 {
		return
	}
	if out.StatusCode >= 300 {
		st.final = out.StatusCode
		return
	}
	// TS 32.260 table 5.3.1.1 — 200 OK to the INVITE: UPDATE_REQUEST. The time
	// counts from here (RFC 4006 §5.3).
	st.answered = true
	st.info.ResponseAt = time.Now()
	st.info.CalledAsserted = uris(in, "P-Asserted-Identity")
	st.info.TerminatingIOI = strings.Trim(pcvParam(in.Get("P-Charging-Vector"), "term-ioi"), `"`)
	st.ro.Answered(st.info.AVP())
}

// end closes the Ro session (TS 32.260 table 5.3.1.1: BYE, CANCEL, a failed or
// aborted setup: TERMINATION_REQUEST).
func (st *chargedCall) end(why string, administrative bool) {
	cause := ro.CauseServiceNotProvided // it never became active
	code := int32(0)                    // TS 32.299 §7.2.35 — "Normal end of session"
	switch {
	case st.bye:
		cause = ro.CauseLogout
		st.info.Method = "BYE"
	case st.answered:
		// We hung up: for the OCS, because the TAS stops, or because one side
		// was lost.
		cause = ro.CauseLinkBroken
		if administrative {
			cause = ro.CauseAdministrative
		}
		if why == b2bua.WhyNoACK {
			code = 2 // "SIP ACK is not received"
		}
		st.info.Method = "BYE"
	case st.final != 0:
		code = int32(st.final) // "the SIP error code is also used as the cause code"
	default:
		code = 2 // "Unsuccessful session setup"
	}
	st.info.Cause, st.info.Reasons = &code, st.reasons
	if st.info.Method == "BYE" {
		st.info.RequestAt, st.info.ResponseAt = time.Now(), time.Time{}
	}
	st.ro.End(cause, st.info.AVP())
}

// Relay implements b2bua.Handler. Everything crosses unchanged but the IOIs.
func (c *charged) Relay(call *b2bua.Call, in, out *sip.Message, toward *b2bua.Leg) int {
	st := call.Data.(*chargedCall)
	if out.Method == "INVITE" && st.info.OutgoingSessionID == "" && !st.started(call) {
		return c.refusalCode(st.payer) // stopped between the grant and here
	}
	st.note(in, out, toward)
	if out.IsRequest() {
		// TS 24.229 §5.7.5.1 — "store the value of the "orig-ioi" ... and
		// remove the "orig-ioi" header field parameter from the forwarded
		// request". Unlike §5.7.4 for a proxy, it names none to insert.
		orig, icid := requestIOI(out, "")
		if out.Method != "ACK" {
			st.ioi[ioiKey{!toward.IsA(), in.Get("CSeq")}] = ioiValues{orig, icid}
		}
		return 0
	}
	c.response(st, out, toward)
	return 0
}

// Made implements b2bua.Maker: the messages the engine sends itself.
func (c *charged) Made(call *b2bua.Call, in, out *sip.Message, toward *b2bua.Leg) {
	st := call.Data.(*chargedCall)
	st.note(in, out, toward)
	if out.IsRequest() {
		requestIOI(out, "")
		return
	}
	k := ioiKey{toward.IsA(), out.Get("CSeq")}
	if _, ok := st.ioi[k]; !ok && in != nil && in.Get("CSeq") == k.cseq {
		pcv := in.Get("P-Charging-Vector")
		st.ioi[k] = ioiValues{pcvParam(pcv, "orig-ioi"), pcvParam(pcv, "icid-value")}
	}
	c.response(st, out, toward)
}

// response is TS 24.229 §5.7.5.1 — "When the AS acting as a routeing B2BUA
// generates a response to a request, the AS shall insert a P-Charging-Vector"
// with the orig-ioi and icid-value of the request and our type 3 term-ioi.
func (c *charged) response(st *chargedCall, out *sip.Message, toward *b2bua.Leg) {
	k := ioiKey{toward.IsA(), out.Get("CSeq")}
	v := st.ioi[k]
	if ours := c.t.cfg().IOI; ours != "" {
		setResponseIOI(out, v.orig, v.icid, ours)
	}
	if out.StatusCode >= 200 {
		delete(st.ioi, k)
	}
}

// Ended implements b2bua.Handler: the one end path of a call.
func (c *charged) Ended(call *b2bua.Call, why string) {
	st := call.Data.(*chargedCall)
	st.mu.Lock()
	stopped := st.stopped
	st.mu.Unlock()
	st.end(why, stopped != nil || c.closing.Load())
	i := call.Info()
	seconds := 0
	if !i.Answered.IsZero() {
		seconds = int(time.Since(i.Answered) / time.Second)
	}
	if stopped != nil {
		c.t.Counters.ChargingStopped.Add(1)
	}
	c.t.log.Info("charging: call over", "why", why, "answered", st.answered, "seconds", seconds,
		"ro_session", st.ro.ID(), "call_id", i.CallID)
}

// ChargedCall is one call of the charging module.
type ChargedCall struct {
	b2bua.Info
	Payer      string // who pays (P-Served-User)
	Forwarding bool   // for the part of the call the payer forwarded
	Target     string // the address called; for a forwarded part, forwarded to
	Session    string // Session-Id on Ro
	Allowance  ro.Allowance
	Controlled bool // false: no time granted yet, or no credit control
}

// Calls returns the calls of the charging module in progress, the oldest first.
func (t *TAS) Calls() []ChargedCall {
	if t.calls == nil {
		return nil
	}
	var out []ChargedCall
	for _, x := range t.calls.engine.Calls() {
		// payer, target and ro do not change after Route.
		st := x.Data.(*chargedCall)
		c := ChargedCall{Info: x.Info(), Payer: st.payer.uri, Forwarding: st.payer.forwarding, Target: st.target, Session: st.ro.ID()}
		c.Allowance, c.Controlled = st.ro.Allowance()
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b ChargedCall) int { return a.Started.Compare(b.Started) })
	return out
}

// OCS returns what is known of the OCS; ok is false when the module is off.
func (t *TAS) OCS() (h ro.Health, ok bool) {
	ch := t.charging.Load()
	if ch == nil {
		return h, false
	}
	return ch.ocs.Health(), true
}
