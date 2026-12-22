package tas

import (
	"strings"
	"testing"
	"testing/synctest"

	"vectorcore-tas/roles/tas/store"
)

const cwAlert = "<urn:alert:service:call-waiting>"

// cwData is an MMTelServices document with a CW operator part.
func cwData(operator string) []byte {
	return []byte(`<MMTelServices xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
		`<complete-communication-waiting><communication-waiting active="true"/>` + operator + `</complete-communication-waiting></MMTelServices>`)
}

// TS 24.615 §4.5.5.2.3: the call-waiting Alert-Info of the served user's 180 is
// passed on or removed, by the HSS's option, else mmtel.communication_waiting.
func TestCallWaiting(t *testing.T) {
	const told, notTold = `<operator-communication-waiting authorized="true"><calling-user-receives-notification-his-call-is-waiting>true</calling-user-receives-notification-his-call-is-waiting></operator-communication-waiting>`,
		`<operator-communication-waiting authorized="true"><calling-user-receives-notification-his-call-is-waiting>false</calling-user-receives-notification-his-call-is-waiting></operator-communication-waiting>`
	const none = `<operator-communication-waiting authorized="true" xsi:nil="true"/>`
	for _, c := range []struct {
		name, operator string
		config         bool
		alert, want    string
		waiting        uint64
	}{
		{"default: removed", "", false, cwAlert, "", 1},
		{"config yes", "", true, cwAlert, cwAlert, 1},
		{"HSS yes", told, false, cwAlert, cwAlert, 1},
		{"HSS no over config yes", notTold, true, cwAlert, "", 1},
		{"HSS part without a value: config", none, true, cwAlert, cwAlert, 1},
		{"other values stay", "", false, "<urn:alert:source:external>, " + cwAlert, "<urn:alert:source:external>", 1},
		{"without brackets, upper case", "", false, "URN:alert:service:call-waiting", "", 1},
		{"not a waiting call", "", false, "<urn:alert:service:normal>", "<urn:alert:service:normal>", 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			hss := store.NewMemoryHSS()
			if c.operator != "" {
				hss.Set(servedIdentity, cwData(c.operator))
			}
			r := mmtelRigHSS(t, hss, "")
			set := *r.tas.cfg()
			ms := *set.MMTel
			ms.CWNotifyCaller = c.config
			set.MMTel = &ms
			r.tas.Apply(set)
			_, req := split(r.send(scscf, termInvite(t, "w1", "")))
			if codes(req) != "INVITE" {
				t.Fatalf("%s: %s", c.name, codes(req))
			}
			resp, _ := split(r.answer(req[0], 180, "Alert-Info", c.alert))
			if codes(resp) != "180" {
				t.Fatalf("%s: %s", c.name, codes(resp))
			}
			l, _ := resp[0].List("Alert-Info")
			if got := strings.Join(l, ", "); got != c.want {
				t.Errorf("%s: Alert-Info %q", c.name, got)
			}
			if n := r.tas.Counters.CallsWaiting.Load(); n != c.waiting {
				t.Errorf("%s: counted %d", c.name, n)
			}
		})
	}
}

// §4.6.8: a forwarded call "can invoke the CW service" at the forwarding
// target; that 180 is not the served user's and belongs to the target's own AS.
func TestCallWaitingAtTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("", rule("CFU", "", "tel:+15550111")))
		_, req := split(r.send(scscf, termInvite(t, "w2", "")))
		resp, _ := split(r.answer(req[0], 180, "Alert-Info", cwAlert))
		if codes(resp) != "180" || resp[0].Get("Alert-Info") != cwAlert || r.tas.Counters.CallsWaiting.Load() != 0 {
			t.Errorf("%s %q", codes(resp), resp[0].Get("Alert-Info"))
		}
	})
}
