// Package conference is the CONF service (TS 24.605 V17.0.0): the TAS as
// conference focus (TS 24.147 V17.1.0 §5.3.2) and conference notification
// service (§5.3.3), with the options phones use (GSMA IR.92 17.0 §2.3.3): the
// phone calls the conference factory URI, then sends one REFER with Replaces
// for each call it wants in the conference. Plan: docs/plans/m2.6-conference.md.
package conference

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
)

// Settings configure the service. Every field is required.
type Settings struct {
	Factory sip.URI        // the conference factory URI
	Addr    netip.AddrPort // our SIP address: the host of conference URIs
	Media   mixer.Config
	// MaxParties is the size of a conference, its creator included.
	MaxParties int
	// EndWithCreator ends a conference when its creator leaves (TS 24.147
	// §5.3.2.7 rule 3); else it goes on until the last party leaves (rule 2).
	EndWithCreator bool
	SessionExpires time.Duration // RFC 4028
	// RingTime is the longest wait for a party that is brought in.
	RingTime time.Duration
}

// Validate reports every problem at once.
func (s Settings) Validate() error {
	errs := []error{s.Media.Validate()}
	if !s.Factory.IsSIP() || !s.Factory.HasUser {
		errs = append(errs, errors.New("the conference factory must be a SIP URI like sip:mmtel@conf-factory.<home domain> (TS 23.003 §13.10)"))
	}
	if s.MaxParties < 3 {
		errs = append(errs, errors.New("a conference must allow at least 3 parties"))
	}
	if s.SessionExpires < sip.MinSessionExpires*time.Second {
		errs = append(errs, errors.New("the conference session interval must be at least 90s (RFC 4028)"))
	}
	if s.RingTime <= 0 {
		errs = append(errs, errors.New("the ring time must be positive"))
	}
	return errors.Join(errs...)
}

// Network is what the conference needs from the TAS.
type Network interface {
	// Requests returns what completes each request we send in one dialog: the
	// one that a received request starts, or one of our own (nil).
	Requests(in *sip.Message) func(*sip.Message)
	// Response completes our response r to a request.
	Response(req, r *sip.Message)
	// Target returns the address of a party that user named: a number as
	// dialled becomes the international one, anything else stays as it is.
	Target(user, uri string) string
	// Barred reports whether the user's outgoing barring bars an audio call.
	Barred(user, target string) bool
}

// Counters are totals since start.
type Counters struct {
	Created, Refused, Joined, NotJoined atomic.Uint64
}

// Service makes conferences and finds them by their URI.
type Service struct {
	Counters Counters

	set   Settings
	agent *ua.Agent
	mix   *mixer.Mixer
	net   Network
	log   *slog.Logger

	mu     sync.Mutex
	closed bool
	confs  map[string]*Conference // by the user part of the conference URI
	wg     sync.WaitGroup
}

// New creates the service.
func New(set Settings, agent *ua.Agent, network Network, log *slog.Logger) (*Service, error) {
	if err := set.Validate(); err != nil {
		return nil, err
	}
	m, err := mixer.New(set.Media, log)
	if err != nil {
		return nil, err
	}
	return &Service{set: set, agent: agent, mix: m, net: network, log: log, confs: map[string]*Conference{}}, nil
}

// Active returns the number of conferences.
func (s *Service) Active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.confs)
}

// Close ends every conference and waits for that, or for ctx.
func (s *Service) Close(ctx context.Context) {
	s.mu.Lock()
	s.closed = true
	for _, c := range s.confs {
		c.loop.Post(func() { c.end("the TAS stops") })
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// prefix starts the user part of every conference URI.
const prefix = "conf-"

// Mine reports whether a Request-URI is the factory's or a conference's.
func (s *Service) Mine(ruri string) bool {
	u, err := sip.ParseURI(ruri)
	return err == nil && (s.factory(u) || s.conferenceURI(u))
}

func (s *Service) factory(u sip.URI) bool {
	f := s.set.Factory
	return u.IsSIP() && strings.EqualFold(u.Host, f.Host) && u.User == f.User
}

func (s *Service) conferenceURI(u sip.URI) bool {
	a, err := netip.ParseAddr(u.Host)
	return err == nil && u.IsSIP() && strings.HasPrefix(u.User, prefix) && a.Unmap() == s.set.Addr.Addr().Unmap() &&
		(u.Port == int(s.set.Addr.Port()) || u.Port == 0 && s.set.Addr.Port() == 5060)
}

// Request takes an initial request to a URI that is Mine. The caller has
// checked that it comes from the core.
func (s *Service) Request(tx *txn.Server) {
	m := tx.Req
	u, _ := sip.ParseURI(m.RequestURI)
	refuse := func(code int, why string) {
		s.Counters.Refused.Add(1)
		s.log.Info("conference: request refused", "method", m.Method, "code", code, "why", why, "call_id", m.Get("Call-ID"))
		s.reply(tx, code, nil)
	}
	if to, err := sip.ParseNameAddr(m.Get("To")); err != nil || to.Tag() != "" {
		refuse(481, "no such dialog")
		return
	}
	if list := ua.Unsupported(m); len(list) > 0 {
		s.Counters.Refused.Add(1)
		s.reply(tx, 420, func(r *sip.Message) { r.SetList("Unsupported", list) })
		return
	}
	who := caller(m)
	if who.uri == "" {
		refuse(403, "no asserted identity") // TS 24.229 §5.7.1.4, §5.7.1.5
		return
	}
	if s.factory(u) {
		if m.Method != "INVITE" {
			s.reply(tx, 405, func(r *sip.Message) { r.Set("Allow", "INVITE, ACK, CANCEL") })
			return
		}
		s.create(tx, who, refuse)
		return
	}
	s.mu.Lock()
	c := s.confs[u.User]
	s.mu.Unlock()
	if c == nil || !c.loop.Post(func() { c.outside(tx, who, refuse) }) {
		refuse(404, "no such conference") // TS 24.147 §5.3.2.4.1 step 1
	}
}

func (s *Service) reply(tx *txn.Server, code int, change func(*sip.Message)) {
	r := sip.NewResponse(tx.Req, code, tx.Tag)
	s.net.Response(tx.Req, r)
	if change != nil {
		change(r)
	}
	tx.Respond(r)
}

// create is TS 24.147 §5.3.2.3.1.
func (s *Service) create(tx *txn.Server, who identity, refuse func(int, string)) {
	route := servingRoute(tx.Req)
	if route == "" {
		// OPEN: TS 24.229 §5.7.3 note 6 lets an AS learn the S-CSCF by
		// third-party registration or Sh, too. Here it comes from the INVITE's
		// Route, which is there when the INVITE comes by the user's iFC.
		refuse(403, "the INVITE did not come through the caller's S-CSCF")
		return
	}
	c := &Conference{s: s, loop: ua.NewLoop(), id: prefix + strings.ToLower(rand.Text()), route: route,
		from: withoutTag(tx.Req.Get("From")), created: time.Now(), privacy: tx.Req.Get("Privacy")}
	for _, h := range []string{"P-Asserted-Service", "Accept-Contact"} {
		if v := tx.Req.Get(h); v != "" {
			c.service = append(c.service, sip.Header{Name: h, Value: v})
		}
	}
	if who.hidden {
		// TS 24.229 §5.7.3 — with privacy, From is the Anonymous User Identity
		// (TS 23.003 §13.6).
		c.from = `"Anonymous" <sip:anonymous@anonymous.invalid>`
	}
	c.uri = "sip:" + c.id + "@" + s.set.Addr.String()
	c.log = s.log.With("conference", c.id)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		c.loop.Stop()
		refuse(503, "stopping")
		return
	}
	s.confs[c.id] = c
	s.wg.Add(1)
	s.mu.Unlock()
	c.loop.Post(func() { c.start(tx, who, refuse) })
}

// servingRoute is the S-CSCF of the INVITE's own user, from the Route entry
// behind ours, for requests the AS starts for that user (TS 24.229 §5.7.3: the
// topmost Route points to the S-CSCF and has "orig"). The original dialog
// identifier belongs to the INVITE and is left out.
//
// ref: vectorcore-IMS roles/scscf/fromas.go takes a bare "orig" for a request
// that an AS starts.
func servingRoute(m *sip.Message) string {
	routes, _ := m.List("Route")
	for _, v := range routes {
		n, err := sip.ParseNameAddr(v)
		if err != nil {
			return ""
		}
		u, err := sip.ParseURI(n.URI)
		if err != nil || !u.IsSIP() {
			return ""
		}
		if _, ok := u.Params.Get("orig"); ok {
			u.Params.Del("odi")
			return "<" + u.String() + ">"
		}
	}
	return ""
}

// identity is a user as the network asserts it.
type identity struct {
	uri, name string
	hidden    bool // the user restricts it (OIR, TIR)
}

// caller is who sent a request: P-Asserted-Identity (TS 24.229 §5.7.1.4).
func caller(m *sip.Message) identity {
	list, _ := m.List("P-Asserted-Identity")
	id := identity{hidden: restricted(m)}
	for _, v := range list {
		n, err := sip.ParseNameAddr(v)
		if err != nil {
			continue
		}
		if id.uri == "" || strings.HasPrefix(id.uri, "tel:") && strings.HasPrefix(n.URI, "sip:") {
			id.uri, id.name = n.URI, n.Display
		}
	}
	return id
}

// restricted: the Privacy values that ask to withhold the identity: "id" (RFC
// 3325 §9.3), "user" and "header" (RFC 3323 §4.2), as TS 24.607 §4.3 uses them.
func restricted(m *sip.Message) bool {
	for _, v := range privacyOf(m) {
		if v == "id" || v == "user" || v == "header" {
			return true
		}
	}
	return false
}

// privacyOf lists the values of Privacy, which are separated by ";" (RFC 3323 §4.2).
func privacyOf(m *sip.Message) (out []string) {
	for v := range strings.SplitSeq(m.Get("Privacy"), ";") {
		out = append(out, strings.ToLower(strings.TrimSpace(v)))
	}
	return out
}

func withoutTag(v string) string {
	n, err := sip.ParseNameAddr(v)
	if err != nil {
		return v
	}
	n.Params.Del("tag")
	return n.String()
}

// same compares two users: by number when both have one (RFC 3966 §4, RFC 3261
// §19.1.6), else as URIs.
func same(a, b string) bool {
	x, y := number(a), number(b)
	if x != "" || y != "" {
		return x == y
	}
	return sip.EqualURIs(a, b)
}

// number is the global number in a tel or SIP URI, or "".
func number(uri string) string {
	u, err := sip.ParseURI(uri)
	if err != nil {
		return ""
	}
	v := u.User
	if u.Scheme == "tel" {
		v = u.Opaque
	}
	v, _, _ = strings.Cut(v, ";")
	v = strings.Map(func(r rune) rune {
		if strings.ContainsRune("-.()", r) {
			return -1
		}
		return r
	}, v)
	if len(v) < 2 || v[0] != '+' || strings.Trim(v[1:], "0123456789") != "" {
		return ""
	}
	return v
}

// Party describes one party of a conference.
type Party struct {
	URI, Status string
	Creator     bool
	Audio       mixer.Stats
}

// Info describes one conference.
type Info struct {
	ID      string
	Created time.Time
	Parties []Party
}

// Limits returns the settings an operator wants to see next to the conferences.
func (s *Service) Limits() (maxParties int, endWithCreator bool) {
	return s.set.MaxParties, s.set.EndWithCreator
}

// End ends a conference by hand: every party is removed. It returns when that
// is under way, and false when there is no such conference.
func (s *Service) End(id, why string) bool {
	s.mu.Lock()
	c := s.confs[id]
	s.mu.Unlock()
	if c == nil {
		return false
	}
	ended := make(chan bool, 1)
	return c.loop.Post(func() {
		was := c.over
		c.end(why)
		ended <- !was
	}) && <-ended
}

// List returns the conferences, the oldest first.
func (s *Service) List() []Info {
	s.mu.Lock()
	all := make([]*Conference, 0, len(s.confs))
	for _, c := range s.confs {
		all = append(all, c)
	}
	s.mu.Unlock()
	var out []Info
	for _, c := range all {
		got := make(chan Info, 1)
		if c.loop.Post(func() { got <- c.info() }) {
			out = append(out, <-got)
		}
	}
	slices.SortFunc(out, func(a, b Info) int { return a.Created.Compare(b.Created) })
	return out
}
