package tas

import (
	"context"
	"crypto/rand"
	"strings"

	"vectorcore-tas/internal/resolve"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
	"vectorcore-tas/roles/tas/announce"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/conference"
	"vectorcore-tas/roles/tas/ussd"
)

// Front gets every request first. It takes those for conferences, where the
// TAS is an end point (CONF, TS 24.605), and the calls of the charging module,
// where it is a B2BUA (charging.go), and USSD codes (ussd.go), and passes the others to the proxy.
type Front struct {
	t     *TAS
	proxy txn.Core
	agent *ua.Agent
	conf  *conference.Service // nil: conferences are off
	calls *charged            // nil before StartCalls
	ussd  *ussd.Service       // nil before StartUSSD
}

// Front makes the core to put above the transaction layer.
func (t *TAS) Front(proxy txn.Core) *Front { return &Front{t: t, proxy: proxy} }

// StartConferences starts the conference service when it is configured. Call it
// before requests arrive.
func (f *Front) StartConferences(l ua.Layer, w txn.Sender) error {
	set := f.t.cfg()
	if set.MMTel == nil || set.MMTel.Conference == nil || f.t.store == nil {
		return nil
	}
	c := *set.MMTel.Conference
	agent, err := ua.New(ua.Config{Timers: set.Timers, SessionExpires: c.SessionExpires, Resolve: f.t.dests}, l, w, f.t.log)
	if err != nil {
		return err
	}
	if f.conf, err = conference.New(c, agent, f.t, f.t.log); err != nil {
		return err
	}
	f.agent = agent
	return nil
}

// Close ends every announcement, every conference and every call of the charging module.
func (f *Front) Close(ctx context.Context) {
	if a := f.t.announce.Load(); a != nil {
		a.Close()
	}
	if f.conf != nil {
		f.conf.Close(ctx)
	}
	if f.calls != nil {
		f.calls.closing.Store(true)
		f.calls.engine.Shutdown(ctx)
	}
}

// StartAnnouncements starts the announcements module when it is configured.
// Call it before requests arrive.
func (f *Front) StartAnnouncements() error {
	set := f.t.cfg()
	if set.Announcements == nil {
		return nil
	}
	s, err := announce.New(*set.Announcements, f.t.log)
	if err != nil {
		return err
	}
	f.t.announce.Store(s)
	return nil
}

// Announcements returns the announcements module, or nil when it is off.
func (f *Front) Announcements() *announce.Service { return f.t.announce.Load() }

// Conferences returns the conference service, or nil when it is off.
func (f *Front) Conferences() *conference.Service { return f.conf }

// Request implements txn.Core.
func (f *Front) Request(tx *txn.Server) {
	if a := f.t.announce.Load(); a != nil && a.Request(tx) {
		f.t.Counters.Requests.Add(1)
		return
	}
	if f.ussdRequest(tx) {
		return
	}
	if f.calls != nil && f.calls.request(tx, f.conf) {
		return
	}
	if f.conf == nil {
		f.proxy.Request(tx)
		return
	}
	if f.agent.Request(tx) {
		if tx.Req.Method != "CANCEL" {
			f.t.Counters.Requests.Add(1)
		}
		return
	}
	if tx.Req.Method == "CANCEL" || !f.conf.Mine(tx.Req.RequestURI) || !forMMTel(tx.Req) {
		f.proxy.Request(tx)
		return
	}
	f.t.Counters.Requests.Add(1)
	if !trusted(f.t.cfg().Trusted, tx.Src.Remote.Addr()) {
		// As for a module request (route): only the core sends these.
		f.t.Counters.Rejected.Add(1)
		f.t.log.Info("request refused", "code", 403, "why", "conference request from an untrusted source", "method", tx.Req.Method,
			"remote", tx.Src.Remote, "call_id", tx.Req.Get("Call-ID"))
		tx.Reply(403)
		return
	}
	if _, method, err := tx.Req.CSeq(); err != nil || method != tx.Req.Method {
		f.t.Counters.Rejected.Add(1)
		tx.Reply(400)
		return
	}
	f.conf.Request(tx)
}

// ACK implements txn.Core.
func (f *Front) ACK(src transport.Source, m *sip.Message) {
	if f.ussd != nil && f.ussd.ACK(m) {
		return
	}
	if f.calls != nil && f.calls.ack(src, m) {
		return
	}
	if f.conf != nil && f.agent.ACK(m) {
		return
	}
	f.proxy.ACK(src, m)
}

// forMMTel: a request on its way through another module (local numbering) is
// not yet for the conference; it comes back with the MMTel module's Route. A
// request to a conference URI has no Route of ours.
func forMMTel(m *sip.Message) bool {
	routes, _ := m.List("Route")
	if len(routes) == 0 {
		return true
	}
	n, err := sip.ParseNameAddr(routes[0])
	if err != nil {
		return false
	}
	module, ok := moduleOf(n.URI)
	return !ok || module == moduleMMTel
}

// dests finds where the TAS's own requests go.
func (t *TAS) dests(u sip.URI) ([]transport.Dest, error) {
	ctx, cancel := context.WithTimeout(context.Background(), t.cfg().DNSTimeout)
	defer cancel()
	list, err := resolve.URI(ctx, t.dns, u)
	var out []transport.Dest
	for _, a := range list {
		out = append(out, transport.Dest{Network: a.Network, Addr: a.Addr})
	}
	return out, err
}

// Response implements conference.Network. TS 24.229 §5.7.2 (AS as terminating
// UA): a response carries the icid-value and orig-ioi received in the request
// and our type 3 term-ioi. TS 24.147 §5.3.2.2.2: also
// P-Charging-Function-Addresses as received.
//
// OPEN: TS 24.147 §5.3.2.2.2 item 2 — values of our own for
// P-Charging-Function-Addresses when none came: there is no charging yet.
func (t *TAS) Response(req, r *sip.Message) {
	pcv := req.Get("P-Charging-Vector")
	icid := pcvParam(pcv, "icid-value")
	if ioi := t.cfg().IOI; ioi != "" && icid != "" {
		v := "icid-value=" + icid
		if orig := pcvParam(pcv, "orig-ioi"); orig != "" {
			v += ";orig-ioi=" + orig
		}
		r.Set("P-Charging-Vector", v+";term-ioi="+ioiType3(ioi))
	}
	if v := req.Get("P-Charging-Function-Addresses"); v != "" {
		r.Set("P-Charging-Function-Addresses", v)
	}
}

// Requests implements conference.Network: every request we send in a dialog
// has the icid-value of the request that started it and our type 3 orig-ioi
// (TS 24.229 §5.7.2, §5.7.3). For a dialog of ours the icid-value is new
// (globally unique, RFC 7315 §4.6).
func (t *TAS) Requests(in *sip.Message) func(*sip.Message) {
	icid := strings.ToLower(rand.Text())
	if in != nil {
		icid = pcvParam(in.Get("P-Charging-Vector"), "icid-value")
	}
	return func(m *sip.Message) {
		if t.calls != nil {
			// A party's Replaces names its call as the creator sees it. When
			// that call passes our B2BUA the other party has other IDs, and
			// this INVITE need not pass there (TS 24.229 §5.7.5.1).
			t.calls.engine.Translate(t.calls.side, m)
		}
		// TS 24.229 table A.23: CANCEL has no P-Charging-Vector.
		if ioi := t.cfg().IOI; ioi != "" && icid != "" && m.Method != "CANCEL" {
			m.Set("P-Charging-Vector", "icid-value="+icid+";orig-ioi="+ioiType3(ioi))
		}
	}
}

// Target implements conference.Network. A phone names a party as the user
// dialled it (iPhone, lab 2026-12-23: Refer-To "sip:<7 digits>@<home>;user=phone",
// no phone-context). The INVITE to it is an originating request for that user
// with a number in non-international format in the Request-URI, which the local
// numbering AS shall translate (TS 24.229 §5.7.1.7.2). We are that AS, and an iFC
// for the number as phones dial it (a tel URI, docs/ifc.md) does not match this
// one, so it is done here, as for a forwarding target (divertTarget). Without a
// phone-context the operator's numbering.default_class applies (§5.7.1.7.1).
//
// OPEN: TS 24.229 §5.7.1.22 item 2 — for a service access number the INVITE
// should also carry a History-Info entry; only the cause parameter is there.
func (t *TAS) Target(user, uri string) string {
	set := t.cfg()
	if set.Numbering == nil || set.MMTel == nil {
		return uri
	}
	res := set.Numbering.Translate(uri, user)
	if res.URI == "" {
		return uri
	}
	to, err := cdiv.ToSIP(res.URI, set.MMTel.HomeDomain)
	if err != nil {
		return uri
	}
	t.log.Info("conference: number translated", "rule", res.Rule, "from", uri, "to", to, "user", user)
	return to
}

// Barred implements conference.Network.
func (t *TAS) Barred(user, target string) bool {
	ms := t.cfg().MMTel
	if ms == nil {
		return false
	}
	u := t.cdivOf(user, ms, t.log)
	_, barred := ms.barredOutgoing(u.ocb, []string{"audio"}, target)
	if barred {
		t.Counters.OCBRejected.Add(1)
	}
	return barred
}
