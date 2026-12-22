package tas

import (
	"strings"

	"vectorcore-tas/internal/sip"
)

// Communication waiting, TS 24.615 V17.0.0, terminal based (GSMA IR.92 17.0
// §2.3.4: "The network-based service is not required"): the phone finds that
// a call is waiting and tells the network in its 180 (Ringing).
//
// Not done (operator, 2026-12-22; docs/plans/m2.5-cw-hold.md §5): the TAS-CW
// timer (§4.5.5.2.1, "network option") and the announcement to the caller
// (§4.5.5.2.3 a) 1, "may").

// alertCallWaiting is the Alert-Info value of a waiting call (§4.4.2;
// RFC 7462).
const alertCallWaiting = "urn:alert:service:call-waiting"

// callWaiting handles a 180 from the served user. §4.5.5.2.3: the CW condition
// is a "180 (Ringing) response with an Alert-Info header field set to
// "<urn:alert:service:call-waiting>"". With the subscription option "calling
// user receives notification that his/her communication is waiting" set to
// "Yes" the 180 is forwarded as it is; set to "No", "the AS shall: 1. remove
// the Alert-Info header field set to "<urn:alert:service:call-waiting>" from
// the received 180 (Ringing) response; and 2. forward the modified 180".
// Other Alert-Info values stay.
func (c *divCall) callWaiting(r *sip.Message) {
	list, err := r.List("Alert-Info")
	if err != nil {
		return
	}
	var rest []string
	for _, v := range list {
		if !isCallWaiting(v) {
			rest = append(rest, v)
		}
	}
	if len(rest) == len(list) {
		return
	}
	c.t.Counters.CallsWaiting.Add(1)
	c.log.Info("cw: call waiting at the user", "user", c.servedKey, "caller_told", c.cwNotify)
	switch {
	case c.cwNotify:
	case len(rest) == 0:
		r.Del("Alert-Info")
	default:
		r.SetList("Alert-Info", rest)
	}
}

// isCallWaiting reads an Alert-Info value: RFC 3261 §25.1 alert-param, a URI
// in "<>" and parameters. TS 24.615 table A.1-2 shows it without "<>", so
// that form is taken too.
func isCallWaiting(v string) bool {
	v = strings.TrimSpace(v)
	if s, ok := strings.CutPrefix(v, "<"); ok {
		v, _, _ = strings.Cut(s, ">")
	} else {
		v, _, _ = strings.Cut(v, ";")
	}
	return strings.EqualFold(strings.TrimSpace(v), alertCallWaiting)
}
