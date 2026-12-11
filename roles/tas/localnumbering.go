package tas

import (
	"strings"

	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/sip"
)

// numbering runs the local numbering module as a SIP proxy (TS 24.229 §5.7.4;
// operator decision 2026-12-10). The proxy core has already removed our own
// Route entry (§5.7.4: "remove its own URI from the topmost Route header
// field").
//
// §5.7.4 duties not done: logging on "logme" (Session-ID) and "as-addr"/"as-id"
// in P-Charging-Vector are "by local policy", off. We never fork, so
// Request-Disposition: no-fork is kept by design, and any body is passed on
// unchanged.
func (t *TAS) numbering(req *proxy.Request, set *Settings) proxy.Decision {
	m := req.Msg
	if m.Method == "ACK" || m.Method == "CANCEL" || inDialog(m) {
		// Not an initial request: nothing to translate; passed on.
		return t.forward(m, set)
	}
	served, sescase := servedUser(m)
	switch {
	case sescase != "orig":
		// TS 23.228 §4.2.2 item 2 — local numbers are handled on the
		// originating side (the S-CSCF routes the originating request to the
		// AS). Any other session case is passed on unchanged.
		t.Counters.NotTranslated.Add(1)
		t.log.Info("local numbering: not an originating request; passed on", "sescase", sescase,
			"call_id", m.Get("Call-ID"))
	default:
		res := set.Numbering.Translate(m.RequestURI, served)
		if res.URI == "" {
			t.Counters.NotTranslated.Add(1)
			t.log.Info("local numbering: passed on unchanged", "why", res.Why, "class", res.Class.String(),
				"from", m.RequestURI, "call_id", m.Get("Call-ID"))
			break
		}
		if res.ServiceAccess && !retarget(m, res.URI) { // TS 24.229 §5.7.1.22 item 2
			t.log.Warn("local numbering: received History-Info unreadable; no entry added", "call_id", m.Get("Call-ID"))
		}
		from := m.RequestURI
		m.RequestURI = res.URI
		t.Counters.Translated.Add(1)
		// Numbers are logged (operator, 2026-12-11: "phone numbers are not
		// secrets logging them is fine").
		t.log.Info("local numbering: translated", "rule", res.Rule, "from", from, "to", res.URI,
			"service_access", res.ServiceAccess, "call_id", m.Get("Call-ID"))
	}
	orig, icid := requestIOI(m, set.IOI)
	return responseIOI(t.forward(m, set), orig, icid, set.IOI)
}

// servedUser reads P-Served-User (RFC 5502 §6): the served user's URI and the
// "sescase" parameter, lower case; "" when absent.
func servedUser(m *sip.Message) (uri, sescase string) {
	n, err := sip.ParseNameAddr(m.Get("P-Served-User"))
	if err != nil {
		return "", ""
	}
	s, _ := n.Params.Get("sescase")
	return n.URI, strings.ToLower(s)
}
