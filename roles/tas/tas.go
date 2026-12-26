// Package tas is the telephony application server: it takes requests from the
// S-CSCF over ISC (TS 23.218; TS 24.229 §5.7).
//
// The S-CSCF sends a request to an AS by putting the AS URI from the iFC
// (ServerName) on top of the Route header field (TS 24.229 §5.4.3.2 step 5 a),
// §5.4.3.3 step 4 b)). Each module has its own ServerName, told apart by the
// "module" URI parameter (operator decision 2026-12-10, docs/plans/m0-m1.md §0).
// A request without one is answered here as by a plain UAS.
package tas

import (
	"context"
	"log/slog"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/resolve"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/roles/tas/announce"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/numbering"
	"vectorcore-tas/roles/tas/store"
	"vectorcore-tas/roles/tas/ussd"
)

// moduleParam is the URI parameter naming the module, and its values
// (operator decision 2026-12-10).
const (
	moduleParam     = "module"
	moduleNumbering = "numbering"
	moduleMMTel     = "mmtel"
	moduleCharging  = "charging"
	moduleAnnounce  = "announcements"
	moduleUSSD      = "ussd"
)

// allow is the Allow header field value for requests answered here: the
// methods the TAS supports as a UAS. RFC 3261 §8.2.1 (in a 405), §11.2 (in a
// 200 to OPTIONS).
const allow = "ACK, CANCEL, OPTIONS"

// known are the methods we recognise but do not support as a UAS: RFC 3261
// (INVITE, BYE, REGISTER), RFC 3262 (PRACK), RFC 3311 (UPDATE), RFC 6665
// (SUBSCRIBE, NOTIFY), RFC 3428 (MESSAGE), RFC 3515 (REFER), RFC 3903
// (PUBLISH), RFC 6086 (INFO). They get 405; any other method gets 501.
var known = map[string]bool{"INVITE": true, "BYE": true, "REGISTER": true, "PRACK": true, "UPDATE": true,
	"SUBSCRIBE": true, "NOTIFY": true, "MESSAGE": true, "REFER": true, "PUBLISH": true, "INFO": true}

// Settings are the TAS's validated settings.
type Settings struct {
	Announcements *announce.Settings // nil: off
	Addr          netip.AddrPort     // the SIP listen address
	Names         []string           // host names that also mean us, lower case
	Trusted       []netip.Prefix     // where module requests may come from: the S-CSCFs
	IOI           string             // our IOI value; "" adds none
	DNSTimeout    time.Duration
	Timers        txn.Timers
	Numbering     *numbering.Settings // nil: the module is off
	MMTel         *MMTelSettings      // nil: the module is off
	USSD          *ussd.Settings      // nil: the module is off
	Charging      *ChargingSettings   // nil: the module is off; read at start only (UseCharging)
}

// Counters are totals since start.
type Counters struct {
	Requests      atomic.Uint64 // requests other than ACK and CANCEL
	Options       atomic.Uint64 // OPTIONS answered with 200
	Rejected      atomic.Uint64 // requests answered here with an error
	Translated    atomic.Uint64 // local numbering: Request-URI changed
	NotTranslated atomic.Uint64 // local numbering: passed on unchanged
	Diverted      atomic.Uint64 // CDIV: initial INVITEs diverted
	DivertRefused atomic.Uint64 // CDIV: refused at the diversion limit
	// HSSUnavailable: CDIV calls handled as having no settings because the
	// HSS could not be asked (docs/plans/m2-sh.md decision 2).
	HSSUnavailable atomic.Uint64
	// Barring (TS 24.611): incoming calls answered 603 (ICB) or 433 (ACR).
	// OCBRejected: outgoing calls, and calls to a barred forwarding target,
	// answered 603 (OCB).
	ICBRejected, ACRRejected, OCBRejected atomic.Uint64
	CallsWaiting                          atomic.Uint64 // CW: 180s saying the call is waiting (TS 24.615)
	// Charging (charging.go): calls let through, calls refused, and calls ended
	// by the OCS or because it did not answer.
	ChargedCalls, ChargingRefused, ChargingStopped atomic.Uint64
}

// TAS is the router under the proxy core (internal/proxy).
type TAS struct {
	Counters Counters

	log   *slog.Logger
	dns   resolve.DNS
	cur   atomic.Pointer[Settings]
	store *store.Store // users' service settings; nil without one
	layer *txn.Layer   // for requests the TAS sends itself (Attach)
	wire  txn.Sender
	calls *charged // the calls of the charging module; nil before StartCalls
	// announce is the announcements module, nil when off (StartAnnouncements).
	announce atomic.Pointer[announce.Service]
	// charging is nil while the module is off.
	charging atomic.Pointer[charging]
}

// New makes a TAS.
func New(set Settings, dns resolve.DNS, log *slog.Logger) *TAS {
	t := &TAS{log: log, dns: dns}
	t.Apply(set)
	return t
}

// UseStore gives the TAS the users' service settings. Call it before requests
// arrive.
func (t *TAS) UseStore(s *store.Store) {
	t.store = s
	if set := t.cfg(); set != nil && set.MMTel != nil {
		s.SetAuthorizeAbsent(set.MMTel.CDIV.AuthorizedWhenAbsent)
		s.SetBarringAuthorizeAbsent(set.MMTel.Barring.AuthorizedWhenAbsent)
	}
}

// Store returns the users' service settings, or nil.
func (t *TAS) Store() *store.Store { return t.store }

// Attach gives the TAS the layers it sends its own requests with (the ACK and
// BYE of a dialog it must end). Call it before requests arrive.
func (t *TAS) Attach(l *txn.Layer, w txn.Sender) { t.layer, t.wire = l, w }

// Apply puts new settings in use, for the requests that arrive after.
func (t *TAS) Apply(set Settings) {
	t.cur.Store(&set)
	if t.store != nil && set.MMTel != nil {
		t.store.SetAuthorizeAbsent(set.MMTel.CDIV.AuthorizedWhenAbsent)
		t.store.SetBarringAuthorizeAbsent(set.MMTel.Barring.AuthorizedWhenAbsent)
	}
}

func (t *TAS) cfg() *Settings { return t.cur.Load() }

// MMTelEnabled reports whether the MMTel module is on.
func (t *TAS) MMTelEnabled() bool { return t.cfg().MMTel != nil && t.store != nil }

// Voicemail returns the voicemail settings when the MMTel module is on and a
// voicemail address is set.
func (t *TAS) Voicemail() (cdiv.Voicemail, bool) {
	ms := t.cfg().MMTel
	if ms == nil || t.store == nil || ms.Voicemail.URI == "" {
		return cdiv.Voicemail{}, false
	}
	return ms.Voicemail, true
}

// NumberingEnabled reports whether the local numbering module is on.
func (t *TAS) NumberingEnabled() bool { return t.cfg().Numbering != nil }

// Local implements proxy.Router: our address or one of our names, on our port
// or none.
func (t *TAS) Local(u sip.URI) bool {
	set := t.cfg()
	if u.Port != 0 && u.Port != int(set.Addr.Port()) {
		return false
	}
	if a, err := netip.ParseAddr(u.Host); err == nil {
		return a.Unmap() == set.Addr.Addr().Unmap()
	}
	for _, n := range set.Names {
		if strings.EqualFold(u.Host, n) {
			return true
		}
	}
	return false
}

// Route implements proxy.Router.
func (t *TAS) Route(req *proxy.Request) proxy.Decision {
	m := req.Msg
	if m.Method != "ACK" && m.Method != "CANCEL" {
		t.Counters.Requests.Add(1)
	}
	d := t.route(req)
	if d.Reject >= 300 && m.Method != "ACK" && m.Method != "CANCEL" {
		t.Counters.Rejected.Add(1)
		t.log.Info("request refused", "code", d.Reject, "why", d.Why, "method", m.Method,
			"remote", req.Src.Remote, "call_id", m.Get("Call-ID"))
	}
	return d
}

func (t *TAS) route(req *proxy.Request) proxy.Decision {
	module, ok := moduleOf(req.OwnRoute)
	if !ok {
		return t.local(req.Msg)
	}
	set := t.cfg()
	if !trusted(set.Trusted, req.Src.Remote.Addr()) {
		// A module request is an ISC request: only the S-CSCF sends them
		// (TS 23.228 §4.2.4). From anywhere else it is refused, so that the TAS
		// cannot be used to reach the core.
		return proxy.Decision{Reject: 403, Why: "module request from an untrusted source"}
	}
	if !t.on(module, set) {
		// A module that is off or unknown is treated as an AS that cannot serve
		// the request: 503 (RFC 3261 §21.5.4) lets the S-CSCF apply the iFC's
		// default handling (TS 24.229 §5.4.3.2 b), §5.4.3.3 b)). See AtOnce.
		return proxy.Decision{Reject: 503, Why: "module " + module + " is off or unknown"}
	}
	switch module {
	case moduleNumbering:
		return t.numbering(req, set)
	case moduleMMTel:
		return t.mmtel(req, set)
	case moduleAnnounce:
		return t.announcements(req, set)
	case moduleUSSD:
		// Front has taken the USSD requests. A call that came here because of its
		// Recv-Info goes on as if it had not.
		orig, icid := requestIOI(req.Msg, set.IOI)
		return responseIOI(t.forward(req.Msg, set), orig, icid, set.IOI)
	default: // moduleCharging
		// Front has taken the calls that are charged; the rest is passed on.
		if req.Msg.Method == "INVITE" && !inDialog(req.Msg) {
			_, why := t.payer(req.Msg)
			t.log.Info("charging: call not charged", "why", why, "to", req.Msg.RequestURI, "call_id", req.Msg.Get("Call-ID"))
		}
		orig, icid := requestIOI(req.Msg, set.IOI)
		return responseIOI(t.forward(req.Msg, set), orig, icid, set.IOI)
	}
}

// on reports whether a module is known and switched on.
func (t *TAS) on(module string, set *Settings) bool {
	switch module {
	case moduleNumbering:
		return set.Numbering != nil
	case moduleMMTel:
		return set.MMTel != nil && t.store != nil
	case moduleAnnounce:
		return t.announce.Load() != nil
	case moduleUSSD:
		return set.USSD != nil
	case moduleCharging:
		return t.charging.Load() != nil
	}
	return false
}

// AtOnce is for txn.Config: an INVITE for a module that is off gets its 503
// without a 100 first. TS 24.229 §5.4.3.2 b), §5.4.3.3 b) — the S-CSCF applies the
// default handling to a 5xx only "without previously receiving a 1xx response".
func (t *TAS) AtOnce(_ transport.Source, m *sip.Message) bool {
	routes, _ := m.List("Route")
	if len(routes) == 0 {
		return false
	}
	n, err := sip.ParseNameAddr(routes[0])
	if err != nil {
		return false
	}
	u, err := sip.ParseURI(n.URI)
	if err != nil || !t.Local(u) {
		return false
	}
	module, ok := moduleOf(n.URI)
	return ok && !t.on(module, t.cfg())
}

// moduleOf returns the "module" parameter of our removed Route entry.
func moduleOf(own string) (string, bool) {
	if own == "" {
		return "", false
	}
	u, err := sip.ParseURI(own)
	if err != nil {
		return "", false
	}
	v, ok := u.Params.Get(moduleParam)
	return strings.ToLower(v), ok
}

func trusted(list []netip.Prefix, a netip.Addr) bool {
	for _, p := range list {
		if p.Contains(a.Unmap()) {
			return true
		}
	}
	return false
}

// local answers a request that names no module, as a plain UAS.
func (t *TAS) local(m *sip.Message) proxy.Decision {
	if m.Method == "ACK" || m.Method == "CANCEL" {
		// An ACK or CANCEL that matches no transaction: not forwarded
		// (RFC 3261 §17.2.1 does not answer ACK; for CANCEL see §9.2: no match, 481).
		return proxy.Decision{Reject: 481, Why: "no transaction"}
	}
	if m.Method == "BYE" {
		// RFC 3261 §15.1.2 — a BYE that matches no dialog: 481. It comes when
		// both sides hang up at once and ours has ended the dialog first.
		return proxy.Decision{Reject: 481, Why: "no dialog"}
	}
	// RFC 3261 §8.2.1 — method inspection comes before header inspection.
	if m.Method != "OPTIONS" {
		code := 405
		if !known[m.Method] {
			code = 501 // RFC 3261 §21.5.2: a method the server does not recognise
		}
		d := proxy.Decision{Reject: code, Why: "method not supported here"}
		if code == 405 {
			// §8.2.1: "MUST also add an Allow header field".
			d.OnResponse = func(r *sip.Message, _ bool) { r.Set("Allow", allow) }
		}
		return d
	}
	// RFC 3261 §8.2.2.3 — we support no extension: any option tag in Require
	// gets 420 with an Unsupported header field listing it.
	if req, _ := m.List("Require"); len(req) > 0 {
		return proxy.Decision{Reject: 420, Why: "unsupported extension",
			OnResponse: func(r *sip.Message, _ bool) { r.Set("Unsupported", strings.Join(req, ", ")) }}
	}
	// RFC 3261 §11.2 — 200 with Allow; Accept, Accept-Encoding, Accept-Language
	// and Supported "SHOULD" be present too.
	// OPEN: RFC 3261 §11.2 — the TAS as a UAS accepts no body and supports no
	// extension, so those header fields are left out; decide whether to send
	// an empty Accept (RFC 3261 §20.1).
	t.Counters.Options.Add(1)
	return proxy.Decision{Reject: 200, OnResponse: func(r *sip.Message, _ bool) { r.Set("Allow", allow) }}
}

// forward sends a request on its topmost Route, or its Request-URI if it has
// none (TS 24.229 §5.7.4: "route the request based on the topmost Route header
// field"; RFC 3261 §16.6 items 6, 7; RFC 3263 §4).
func (t *TAS) forward(m *sip.Message, set *Settings) proxy.Decision {
	hops, code, why := t.nextHops(m, set)
	if code != 0 {
		return proxy.Decision{Reject: code, Why: why}
	}
	// No Record-Route: requests in the dialog need not pass the TAS
	// (RFC 3261 §16.6 item 4 makes it optional; docs/plans/m0-m1.md §2.3).
	return proxy.Decision{Hops: hops}
}

// nextHops finds the addresses for a request's topmost Route, or its
// Request-URI if it has none, or the code to answer with instead.
func (t *TAS) nextHops(m *sip.Message, set *Settings) ([]proxy.Hop, int, string) {
	target := m.RequestURI
	if routes, _ := m.List("Route"); len(routes) > 0 {
		n, err := sip.ParseNameAddr(routes[0])
		if err != nil {
			return nil, 400, "bad Route"
		}
		target = n.URI
	}
	u, err := sip.ParseURI(target)
	if err != nil {
		return nil, 400, "bad next hop URI"
	}
	ctx, cancel := context.WithTimeout(context.Background(), set.DNSTimeout)
	defer cancel()
	list, err := resolve.URI(ctx, t.dns, u)
	if err != nil {
		t.log.Warn("next hop not found", "host", u.Host, "err", err)
	}
	var hops []proxy.Hop
	for _, a := range list {
		h := proxy.Hop{Timers: set.Timers}
		h.Dest.Network, h.Dest.Addr = a.Network, a.Addr
		hops = append(hops, h)
	}
	if len(hops) == 0 {
		// No destination is handled as a transport error: RFC 3261 §16.9 counts
		// it as 503, which §16.7 item 6 turns into 500.
		return nil, 500, "next hop not found"
	}
	return hops, 0, ""
}

// inDialog reports a request inside a dialog: its To has a tag (RFC 3261 §12.2).
func inDialog(m *sip.Message) bool {
	to, err := sip.ParseNameAddr(m.Get("To"))
	if err != nil {
		return false
	}
	_, ok := to.Params.Get("tag")
	return ok
}
