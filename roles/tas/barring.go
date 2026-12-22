package tas

import (
	"strings"

	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

// Communication barring, TS 24.611 V17.0.0 (docs/plans/m2.4-barring.md): ICB
// and ACR for the served user of a terminating INVITE, OCB for the
// originating one (OCB: plan step 4).

// Response codes of TS 24.611.
const (
	// codeBarred: §4.5.2.6.1 ICB and §4.5.2.4.1 OCB, "603 (Decline)".
	codeBarred = 603
	// codeAnonymityDisallowed: §4.5.2.6.2 ACR, "433 (Anonymity Disallowed)"
	// (RFC 5079).
	codeAnonymityDisallowed = 433
)

// barringSettings reads the user's barring from their document: nil for a
// part the user has not set, or that the operator has not authorized
// (TS 29.364 §7.2.11.2.1; without an operator part,
// mmtel.barring.authorized_when_absent, m2.4 decision 7).
func (t *TAS) barringSettings(d store.Doc, user string, log logger) (icb, ocb *simservs.Barring) {
	if d.XML == nil {
		return nil, nil
	}
	cb, err := simservs.ParseCB(d.XML)
	if err != nil {
		log.Warn("barring: settings not readable; no barring", "user", user, "err", err)
		return nil, nil
	}
	if cb == nil {
		return nil, nil
	}
	allowed := func(o simservs.Operator) bool {
		if o.Present {
			return o.Authorized
		}
		return t.store.BarringAuthorizeAbsent()
	}
	if allowed(d.Barring.Incoming) {
		icb = cb.Incoming
	}
	if allowed(d.Barring.Outgoing) {
		ocb = cb.Outgoing
	}
	return icb, ocb
}

// logger is the part of *slog.Logger used here.
type logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
}

// incomingCall is what the ICB conditions are evaluated against for a
// terminating INVITE.
func incomingCall(m *sip.Message) simservs.BarringCall {
	hist, _ := m.List("History-Info")
	return simservs.BarringCall{
		Method:    m.Method,
		Media:     offeredMedia(m),
		Anonymous: anonymousForACR(m),
		// §4.9.1.4 communication-diverted NOTE 2: "Diverted communication can
		// be recognized by the presence of the History-Info header field, as
		// specified in 3GPP TS 24.604": entries with a diversion cause.
		Diverted: cdiv.Count(hist) > 0,
		// OPEN: TS 24.611 §4.9.1.4 roaming NOTE 3 — the served user's
		// registration (P-Visited-Network-ID, P-Access-Network-Info) does not
		// reach the TAS; S8HR roaming is not set up yet (m2.4 decision 6), so
		// roaming is false.
		Roaming: false,
		// §4.5.2.6.1: "the calling party identity taken from the
		// P-Asserted-Identity header field or additionally taken from the
		// From header field or the Referred-By header field".
		Party: partyOf(append(append(list(m, "P-Asserted-Identity"), m.Get("From")), list(m, "Referred-By")...)),
	}
}

func list(m *sip.Message, name string) []string {
	v, _ := m.List(name)
	return v
}

// anonymousForACR: §4.5.2.6.2 — the request "includes the P-Asserted-Identity
// header field AND includes the Privacy header field indicating" "id"
// (RFC 3325), "header" or "user" (RFC 3323). Unlike CDIV's anonymous
// condition, a request without P-Asserted-Identity is not anonymous here
// ("In all other cases the communication proceeds normally").
func anonymousForACR(m *sip.Message) bool {
	if m.Get("P-Asserted-Identity") == "" {
		return false
	}
	for _, v := range list(m, "Privacy") {
		for x := range strings.SplitSeq(v, ";") {
			switch strings.ToLower(strings.TrimSpace(x)) {
			case "id", "header", "user":
				return true
			}
		}
	}
	return false
}

// partyOf makes the cp:identity view of a party from name-addr values: its
// identities compared as store.Key compares them (a telephone number by its
// digits, in tel or SIP form), and the domains of its SIP URIs.
func partyOf(values []string) simservs.Party {
	keys := map[string]bool{}
	var domains []string
	for _, v := range values {
		na, err := sip.ParseNameAddr(v)
		if err != nil {
			continue
		}
		if k, ok := store.Key(na.URI); ok {
			keys[k] = true
		}
		if u, err := sip.ParseURI(na.URI); err == nil && (u.Scheme == "sip" || u.Scheme == "sips") && u.Host != "" {
			domains = append(domains, strings.ToLower(u.Host))
		}
	}
	return simservs.Party{Known: len(keys) > 0, Domains: domains, Is: func(uri string) bool {
		k, ok := store.Key(uri)
		return ok && keys[k]
	}}
}

// barIncoming applies the served user's ICB to a terminating INVITE
// (§4.5.2.6.1) and returns the rejection, or ok false to go on. ICB comes
// before CDIV (§4.6.7: "the ACR or ICB service shall take precedence over the
// Communication Diversion service").
func (c *divCall) barIncoming(m *sip.Message, icb *simservs.Barring) (proxy.Decision, bool) {
	if icb == nil {
		return proxy.Decision{}, false
	}
	if psapCallback(m) {
		// §4.5.2.6.1: "The AS shall based on local policy on how to handle
		// PSAP callbacks suppress ICB when the received initial INVITE request
		// towards the served user is identified as a PSAP callback", here by
		// the RFC 7090 indicator (as for CDIV).
		c.log.Info("barring: PSAP callback; incoming barring not applied", "user", c.served)
		return proxy.Decision{}, false
	}
	o := icb.Evaluate(incomingCall(m))
	if !o.Barred {
		return proxy.Decision{}, false
	}
	code, why := codeBarred, "incoming communication barring"
	if o.Anonymous {
		// §4.5.2.6.1: a matching rule with the anonymous condition: the ACR
		// procedures of §4.5.2.6.2, which answer 433.
		code, why = codeAnonymityDisallowed, "anonymous communication rejection"
		c.t.Counters.ACRRejected.Add(1)
	} else {
		c.t.Counters.ICBRejected.Add(1)
	}
	c.log.Info("barring: incoming call barred", "user", c.served, "rule", o.Rule, "code", code)
	return responseIOI(proxy.Decision{Reject: code, Why: why}, c.origIOI, c.icid, c.set.IOI), true
}
