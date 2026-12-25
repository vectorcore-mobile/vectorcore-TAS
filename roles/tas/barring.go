package tas

import (
	"errors"
	"net/url"
	"slices"
	"strings"

	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/roles/tas/announce"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

// Communication barring, TS 24.611 V17.0.0 (docs/plans/m2.4-barring.md): ICB
// and ACR for the served user of a terminating INVITE, OCB for the
// originating one and for the target of the served user's own diversion.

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

// Emergency is the operator's allow list of emergency destinations for OCB
// (mmtel.barring.emergency; m2.4 decision 8). TS 24.611 §4.5.2.4.1:
// "Outgoing communications towards emergency services are always allowed
// irrespective of what barring settings the user has defined. To allow
// emergency calls to go through, the operator creates an allow list ...
// including emergency numbers in any useful format including emergency service
// URNs specified in RFC 5031".
type Emergency struct {
	Numbers []string // as dialled: digits, "*", "#", and a leading "+"
	URNs    []string // lower case
}

// urnSOS is the emergency service of RFC 5031 §4.2; its sub-services are
// "urn:service:sos.<name>".
const urnSOS = "urn:service:sos"

// Match reports whether a Request-URI is an emergency destination: a listed
// URN or a sub-service of one (RFC 5031 §3), or a listed number.
//
// OPEN: TS 24.611 §4.5.2.4.1 "in any useful format" does not say how to read
// a number. It is read as the vectorcore-IMS P-CSCF does: the number of a tel
// URI or the user part of a SIP URI, without parameters (phone-context) and
// visual separators (RFC 3966 §3); a "+" counts, so +112 is not 112.
func (e Emergency) Match(ruri string) bool {
	u, err := sip.ParseURI(ruri)
	if err != nil {
		return false
	}
	if u.Scheme == "urn" {
		v := strings.ToLower(ruri) // RFC 5031 §3: labels are case-insensitive
		return slices.ContainsFunc(e.URNs, func(l string) bool { return v == l || strings.HasPrefix(v, l+".") })
	}
	n, _, ok := numberOf(u)
	return ok && slices.Contains(e.Numbers, n)
}

// numberOf is the telephone-subscriber part of a tel or SIP URI: the number
// without visual separators (RFC 3966 §5.1.1) and its parameters.
func numberOf(u sip.URI) (number, params string, ok bool) {
	var sub string
	switch {
	case u.Scheme == "tel":
		sub = u.Opaque
	case u.IsSIP():
		var err error
		if sub, err = url.PathUnescape(u.User); err != nil {
			return "", "", false
		}
	default:
		return "", "", false
	}
	number, params, _ = strings.Cut(sub, ";")
	number = strings.Map(func(r rune) rune {
		if strings.ContainsRune("-.()", r) {
			return -1
		}
		return r
	}, number)
	return number, params, number != ""
}

// Home is what the operator says about home numbers, for the international
// conditions (mmtel.barring; m2.4 decision 5: the whole country code, so all
// of +1, is home).
type Home struct {
	CountryCode string // without "+"
	// InternationalPrefixes are dialled before a country code ("011").
	InternationalPrefixes []string
}

// International is the "international" condition of TS 24.611 §4.9.1.4 for a
// Request-URI: it "corresponds to a telephone number, i.e. a SIP URI with a
// "user" URI parameter set to "phone" or a tel URI" and "does not point to a
// destination served by a network within the country where the originating
// user is located when initiating the communication".
//
// A number in local format counts as national, unless its phone-context is a
// global number prefix (RFC 3966 §5.1.5), or it starts with an international
// prefix of the operator (not a spec rule: such a number was not translated
// by the numbering module, and is international all the same).
//
// OPEN: TS 24.611 §4.9.1.4 roaming NOTE 3 — the country the user is in does
// not reach the TAS (S8HR roaming is not set up, m2.4 decision 6): it is taken
// as the home country. "international-exHC" (also not "a destination served
// within the served users home network") then has the same value.
func (h Home) International(ruri string) bool {
	u, err := sip.ParseURI(ruri)
	if err != nil {
		return false
	}
	if u.IsSIP() {
		if v, _ := u.Params.Get("user"); !strings.EqualFold(v, "phone") {
			return false
		}
	}
	number, params, ok := numberOf(u)
	if !ok {
		return false
	}
	global, isGlobal := strings.CutPrefix(number, "+")
	if !isGlobal {
		for p := range strings.SplitSeq(params, ";") {
			name, v, _ := strings.Cut(p, "=")
			if ctx, plus := strings.CutPrefix(strings.TrimSpace(v), "+"); plus && strings.EqualFold(strings.TrimSpace(name), "phone-context") {
				global, isGlobal = strings.NewReplacer("-", "", ".", "", "(", "", ")", "").Replace(ctx)+number, true
			}
		}
	}
	if !isGlobal {
		for _, p := range h.InternationalPrefixes {
			if rest, has := strings.CutPrefix(number, p); has {
				global, isGlobal = rest, true
				break
			}
		}
	}
	return isGlobal && !strings.HasPrefix(global, h.CountryCode)
}

// outgoingCall is what the OCB conditions are evaluated against for a call
// to target (a Request-URI) by an INVITE offering media.
func (h Home) outgoingCall(media []string, target string) simservs.BarringCall {
	international := h.International(target)
	return simservs.BarringCall{
		Method: "INVITE",
		Media:  media,
		// OPEN: TS 24.611 §4.9.1.4 roaming NOTE 3 — as for ICB (incomingCall).
		Roaming:       false,
		International: international, InternationalExHC: international,
		// §4.5.2.4.1: "the called party identity taken from Request-URI or
		// additionally taken from the To header field". Only the Request-URI is
		// used: it says where the call goes, while To is whatever the caller
		// wrote, and an allow rule matching it would let a barred call through.
		// anonymous and communication-diverted are about the incoming call
		// (§4.9.1.4) and stay false.
		Party: partyOf([]string{"<" + target + ">"}),
	}
}

// barredOutgoing evaluates a user's OCB for a call to target (§4.5.2.4.1).
// It returns the rule that bars it.
func (ms *MMTelSettings) barredOutgoing(ocb *simservs.Barring, media []string, target string) (rule string, barred bool) {
	if ocb == nil || ms.Barring.Emergency.Match(target) {
		return "", false
	}
	o := ocb.Evaluate(ms.Barring.Home.outgoingCall(media, target))
	return o.Rule, o.Barred
}

// targetBarred evaluates the served user's OCB for the target of their own
// diversion. TS 24.611 §4.6.7: "If the served user activated the OCB service
// then, the OCB service shall take precedence on the outgoing communication
// towards the targeted-to user": the call is rejected as a barred outgoing
// one, not diverted.
//
// The operator's voicemail address (mmtel.voicemail.uri) is always allowed
// here, so that barring all outgoing calls does not cut callers off from
// voicemail: an operator provided allow list (§4.9.1.3 "allow list of
// identities towards which outgoing communications are always allowed").
func (ms *MMTelSettings) targetBarred(ocb *simservs.Barring, media []string, target string) (string, bool) {
	if ms.Voicemail.Is(target) {
		return "", false
	}
	return ms.barredOutgoing(ocb, media, target)
}

// outgoing handles the originating INVITE of a served user: OCB
// (§4.5.2.4.1), and calls to their own number, which go to voicemail.
func (t *TAS) outgoing(m *sip.Message, set *Settings, served, orig, icid string) proxy.Decision {
	log := t.log.With("call_id", m.Get("Call-ID"))
	if set.MMTel.Barring.Emergency.Match(m.RequestURI) {
		// Before anything is asked of the HSS: an emergency call never waits.
		log.Info("barring: emergency destination; outgoing barring not applied", "user", served, "to", m.RequestURI)
		return responseIOI(t.forward(m, set), orig, icid, set.IOI)
	}
	u := t.cdivOf(served, set.MMTel, log)
	if rule, barred := set.MMTel.barredOutgoing(u.ocb, offeredMedia(m), m.RequestURI); barred {
		t.Counters.OCBRejected.Add(1)
		log.Info("barring: outgoing call barred", "user", served, "rule", rule, "to", m.RequestURI, "code", codeBarred)
		mark := t.marked(announce.OutgoingBarred)
		return responseIOI(proxy.Decision{Reject: codeBarred, Why: "outgoing communication barring",
			OnResponse: func(r *sip.Message, _ bool) { mark(r) }}, orig, icid, set.IOI)
	}
	if v := set.MMTel.Voicemail; v.OwnNumber && v.SIP != "" && ownNumber(m, served) {
		// Only the Request-URI changes: without a History-Info entry this is not a
		// diversion, which would leave a message. The S-CSCF goes on with the
		// filters after ours (TS 24.229 §5.4.3.2 step 3), so the iFC for
		// listening sees the new address (docs/ifc.md).
		log.Info("voicemail: the user calls their own number", "user", served, "from", m.RequestURI, "to", v.SIP)
		m.RequestURI = v.SIP
	}
	return responseIOI(t.forward(m, set), orig, icid, set.IOI)
}

// ownNumber reports whether a user's call is to one of the identities the
// request names them by: P-Served-User, or P-Asserted-Identity, which can hold a
// SIP URI and a tel URI (RFC 3325 §9.1). Local numbering comes before (docs/ifc.md),
// so a number dialled in local format is international here.
func ownNumber(m *sip.Message, served string) bool {
	to, ok := store.Key(m.RequestURI)
	if !ok {
		return false
	}
	if k, ok := store.Key(served); ok && k == to {
		return true
	}
	return partyOf(list(m, "P-Asserted-Identity")).Is(m.RequestURI)
}

// BarringTry is a call to try a user's barring with (TryBarring).
type BarringTry struct {
	Outgoing bool
	// Party is the other party: for an outgoing call what is dialled, a URI or
	// a number as dialled; for an incoming one the caller's URI, "" when the
	// network asserts none.
	Party     string
	Anonymous bool // incoming: the caller withholds the identity (Privacy "id")
	Diverted  bool // incoming: the call was forwarded to the user
	Media     []string
}

// BarringTrial is what TryBarring found.
type BarringTrial struct {
	Barred     bool
	Code       int    // the answer to the caller; 0 when not barred
	Rule       string // a rule that bars the call
	RequestURI string // outgoing: the called party after local numbering
	Note       string
}

// TryBarring says what barring would do with a call of the user at this
// moment, without a call: the same evaluation as a real one.
func (t *TAS) TryBarring(user string, call BarringTry) (BarringTrial, error) {
	set := t.cfg()
	if set.MMTel == nil || t.store == nil {
		return BarringTrial{}, errors.New("the mmtel module is off")
	}
	if _, ok := store.Key(user); !ok {
		return BarringTrial{}, errors.New("not a SIP, SIPS or tel URI")
	}
	u := t.cdivOf(user, set.MMTel, t.log)
	none := func(b *simservs.Barring) string {
		switch {
		case b == nil:
			return "no barring settings in use for this user (none stored, not authorized by the operator, or the HSS could not be asked)"
		case !b.Active:
			return "barring is switched off (active=false)"
		}
		return "no rule bars this call"
	}
	if !call.Outgoing {
		var ids []string
		if call.Party != "" {
			ids = []string{"<" + call.Party + ">"}
		}
		o := u.icb.Evaluate(simservs.BarringCall{Method: "INVITE", Media: call.Media, Diverted: call.Diverted,
			// §4.5.2.6.2: only with P-Asserted-Identity (anonymousForACR).
			Anonymous: call.Anonymous && call.Party != "", Party: partyOf(ids)})
		switch {
		case !o.Barred:
			tr := BarringTrial{Note: none(u.icb)}
			if call.Anonymous && call.Party == "" {
				tr.Note += "; without an asserted identity the anonymous condition does not apply (TS 24.611 4.5.2.6.2)"
			}
			return tr, nil
		case o.Anonymous:
			return BarringTrial{Barred: true, Code: codeAnonymityDisallowed, Rule: o.Rule}, nil
		}
		return BarringTrial{Barred: true, Code: codeBarred, Rule: o.Rule}, nil
	}
	target := strings.TrimSpace(call.Party)
	if target != "" && strings.Trim(target, "+0123456789*#-.() ") == "" {
		// A number as dialled, as our phones send it: a tel URI, with the home
		// domain as phone-context when not international (testdata/pcaps).
		target = "tel:" + strings.ReplaceAll(target, " ", "")
		if !strings.HasPrefix(target, "tel:+") {
			target += ";phone-context=" + set.MMTel.HomeDomain
		}
	}
	if _, err := sip.ParseURI(target); err != nil {
		return BarringTrial{}, errors.New("the called party is not a number or a URI")
	}
	if n := set.Numbering; n != nil {
		if res := n.Translate(target, user); res.URI != "" {
			target = res.URI // the numbering module runs first (docs/ifc.md)
		}
	}
	tr := BarringTrial{RequestURI: target}
	if set.MMTel.Barring.Emergency.Match(target) {
		tr.Note = "an emergency destination (mmtel.barring.emergency): never barred"
		return tr, nil
	}
	if rule, barred := set.MMTel.barredOutgoing(u.ocb, call.Media, target); barred {
		tr.Barred, tr.Code, tr.Rule = true, codeBarred, rule
		return tr, nil
	}
	tr.Note = none(u.ocb)
	return tr, nil
}
