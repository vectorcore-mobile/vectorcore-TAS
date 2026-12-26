package tas

import (
	"strings"

	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/roles/tas/announce"
)

// The announcements module (docs/plans/m5-announcements.md): a call of one of
// our users that fails gets a message before its error. Its iFC comes before
// those of the other modules (docs/ifc.md), so it sees every failure behind it:
// of the called side, of the core, of barring and of charging.

// announcements handles a request sent to the announcements module.
func (t *TAS) announcements(req *proxy.Request, set *Settings) proxy.Decision {
	m := req.Msg
	why := t.unannounced(m, set)
	var c *announce.Call
	if why == "" {
		c = t.announce.Load().Call(m.Clone()) // before anything is changed
	}
	orig, icid := requestIOI(m, set.IOI)
	d := t.forward(m, set)
	if c != nil {
		var respond announce.Respond
		d.Control = func(ctl proxy.Control) { respond = ctl.Respond }
		d.OnResponse = func(r *sip.Message, local bool) {
			if !local {
				c.Seen(r)
			}
		}
		d.Defer = func(out *sip.Message, pass func()) (func(), bool) {
			return c.Stop, c.Failed(out, respond, pass)
		}
	}
	seen := d.OnResponse
	d.OnResponse = func(r *sip.Message, local bool) {
		if seen != nil {
			seen(r, local)
		}
		announce.Unmark(r, set.warnAgent()) // when no announcement took it out
	}
	return responseIOI(d, orig, icid, set.IOI)
}

// marked is an error response of ours with the reason for the announcements
// module. Nothing is added while that is off.
func (t *TAS) marked(when string) func(*sip.Message) {
	return func(r *sip.Message) {
		if t.announce.Load() != nil && r.StatusCode >= 300 {
			announce.Mark(r, t.cfg().warnAgent(), when)
		}
	}
}

// unannounced says why a request gets no announcement, or "".
func (t *TAS) unannounced(m *sip.Message, set *Settings) string {
	if m.Method != "INVITE" || inDialog(m) {
		return "not a new call"
	}
	// The caller's side plays: it sees every failure, and only one TAS plays
	// (plan, §3). A forwarded call ("orig-cdiv", RFC 8498) is not the user's own.
	n, err := sip.ParseNameAddr(m.Get("P-Served-User"))
	if err != nil {
		return "no P-Served-User"
	}
	sescase, _ := n.Params.Get("sescase")
	if _, cdiv := n.Params.Get("orig-cdiv"); cdiv || !strings.EqualFold(sescase, "orig") {
		return "not the caller's side"
	}
	if t.emergency(m, set) || psapCallback(m) {
		return "emergency call"
	}
	return ""
}

// emergency: a call to an emergency service, or to a number the operator lists
// as one (mmtel.barring.emergency). The P-CSCF sends emergency calls to the
// E-CSCF; this is for any that come here.
func (t *TAS) emergency(m *sip.Message, set *Settings) bool {
	return strings.HasPrefix(strings.ToLower(m.RequestURI), "urn:service:sos") ||
		set.MMTel != nil && set.MMTel.Barring.Emergency.Match(m.RequestURI)
}
