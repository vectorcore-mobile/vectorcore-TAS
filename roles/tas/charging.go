package tas

import (
	"vectorcore-tas/internal/b2bua"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/roles/tas/conference"
)

// The charging module (docs/plans/m4-ro.md). A call whose user pays goes
// through the TAS as a routeing B2BUA (TS 24.229 §5.7.5), because a proxy
// cannot end a call: §5.7.5.3 — "An AS may initiate a call release ... The AS
// shall simultaneously send the BYE request for both dialogs managed by the
// B2BUA." Which calls these are is decided by the iFC that names the module.
//
// There is no charging yet (step 3 of the plan): the calls only pass.

// charged is the B2BUA of the charging module. It implements b2bua.Handler and
// b2bua.Maker.
type charged struct {
	t      *TAS
	engine *b2bua.Engine
	// side is the one SIP interface: both legs go to an S-CSCF.
	side  *b2bua.Side
	core  txn.Core
	layer b2bua.Layer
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
	set := c.t.cfg()
	own, _, ok := c.ownRoute(m)
	if !ok || !set.Charging || !trusted(set.Trusted, tx.Src.Remote.Addr()) {
		return false // the proxy side refuses it (route)
	}
	module, _ := moduleOf(own)
	return module == moduleCharging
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

// chargedCall is the module's state of one call (b2bua.Call.Data). It is used
// only from the call's goroutine.
type chargedCall struct {
	// ioi holds what the responses to an open request need.
	ioi map[ioiKey]ioiValues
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
	c.t.Counters.ChargedCalls.Add(1)
	served, sescase := servedUser(r.Msg)
	c.t.log.Info("charging: call taken", "served", served, "sescase", sescase, "to", r.Msg.RequestURI, "call_id", r.Msg.Get("Call-ID"))
	return b2bua.Decision{Side: c.side, Targets: []b2bua.Target{target},
		Data: &chargedCall{ioi: map[ioiKey]ioiValues{}}}
}

// Relay implements b2bua.Handler. Everything crosses unchanged but the IOIs.
func (c *charged) Relay(call *b2bua.Call, in, out *sip.Message, toward *b2bua.Leg) int {
	st := call.Data.(*chargedCall)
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
	i := call.Info()
	c.t.log.Info("charging: call over", "why", why, "answered", !i.Answered.IsZero(), "call_id", i.CallID)
}

// Calls returns the calls of the charging module in progress.
func (t *TAS) Calls() []b2bua.Info {
	if t.calls == nil {
		return nil
	}
	var out []b2bua.Info
	for _, x := range t.calls.engine.Calls() {
		out = append(out, x.Info())
	}
	return out
}
