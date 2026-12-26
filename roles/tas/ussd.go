package tas

import (
	"context"
	"strings"
	"time"

	"vectorcore-tas/internal/ro"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
	"vectorcore-tas/roles/tas/ussd"
)

// The USSD module (TS 24.390): a user's code is answered here, with a text.

// StartUSSD starts the module. Call it before requests arrive. It is there with
// the module off too, so that it can be switched on without a restart.
func (f *Front) StartUSSD(l ua.Layer, w txn.Sender) error {
	agent, err := ua.New(ua.Config{Timers: f.t.cfg().Timers, Resolve: f.t.dests,
		// A dialog is over as soon as its ACK has come; the shortest interval
		// RFC 4028 allows (§4).
		SessionExpires: sip.MinSessionExpires * time.Second}, l, w, f.t.log)
	if err != nil {
		return err
	}
	f.ussd = ussd.New(agent, f.t.Requests, f.t.Response, f.t.log)
	return nil
}

// USSD returns the USSD module; settings say whether it is on (USSDEnabled).
func (f *Front) USSD() *ussd.Service { return f.ussd }

// USSDEnabled reports whether the USSD module is on.
func (t *TAS) USSDEnabled() bool { return t.cfg().USSD != nil }

// ussdRequest takes an INVITE sent to the module, and all that belongs to a
// dialog there. The rest is for the proxy side (route): it passes on calls that
// are no USSD requests, and refuses what is not from the S-CSCF.
func (f *Front) ussdRequest(tx *txn.Server) bool {
	if f.ussd == nil {
		return false
	}
	if f.ussd.Request(tx) {
		if tx.Req.Method != "CANCEL" {
			f.t.Counters.Requests.Add(1)
		}
		return true
	}
	m, set := tx.Req, f.t.cfg()
	if m.Method != "INVITE" || inDialog(m) || set.USSD == nil || !trusted(set.Trusted, tx.Src.Remote.Addr()) {
		return false
	}
	own, _, ok := f.t.ownRoute(m)
	if module, _ := moduleOf(own); !ok || module != moduleUSSD || !ussd.Is(m) {
		return false
	}
	f.t.Counters.Requests.Add(1)
	if _, method, err := m.CSeq(); err != nil || method != m.Method {
		f.t.Counters.Rejected.Add(1)
		tx.Reply(400)
		return true
	}
	f.ussd.Invite(tx, set.USSD, numberServed(m), f.t.enquiry(m))
	return true
}

// enquiry asks the OCS for the balance of the user a request comes from: the
// account that pays for their calls (payer). nil: charging is off.
func (t *TAS) enquiry(m *sip.Message) ussd.Enquiry {
	ch := t.charging.Load()
	if ch == nil {
		return nil
	}
	sv := ro.Service{ContextID: contextIMS}
	if list := append(uris(m, "P-Served-User"), uris(m, "P-Asserted-Identity")...); len(list) > 0 {
		sv.Subscriptions = subscriptions(list[0])
	}
	return func(ctx context.Context) (ro.Money, error) { return ch.ocs.Balance(ctx, sv) }
}

// numberServed is the number of the user a request comes from, as in the identity:
// TS 24.229 §5.7.1.3A.2 — the served user is in P-Served-User, or without one
// in P-Asserted-Identity. A user may be served under an identity without a
// number (sip:alice@...); P-Asserted-Identity may then have it as a tel URI.
func numberServed(m *sip.Message) string {
	list := append(uris(m, "P-Served-User"), uris(m, "P-Asserted-Identity")...)
	for _, v := range list {
		u, err := sip.ParseURI(v)
		if err != nil {
			continue
		}
		n, _, ok := numberOf(u)
		if d := strings.TrimPrefix(n, "+"); ok && d != "" && strings.Trim(d, "0123456789") == "" {
			return n
		}
	}
	return ""
}
