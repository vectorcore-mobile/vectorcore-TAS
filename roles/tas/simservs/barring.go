package simservs

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Communication barring, TS 24.611 V17.0.0 §4.9: the incoming-communication-
// barring (ICB, with ACR as a case of it) and outgoing-communication-barring
// (OCB) elements of the simservs document.

// Barring is one of the two barring elements (TS 24.611 §4.9.2).
type Barring struct {
	Active bool // TS 24.623 §6.2: an absent "active" means activated
	Rules  []BarringRule
}

// BarringRule is one cp:rule of a barring rule set (TS 24.611 §4.9.1.3).
type BarringRule struct {
	ID    string
	conds []cond
	// Allow is the <allow> action (§4.9.1.5), nil when the rule has none.
	Allow *bool
}

// CB is a user's barring settings; either part is nil when the document has
// no such element.
type CB struct {
	Incoming *Barring
	Outgoing *Barring
}

// BarringCall is what barring conditions are evaluated against
// (TS 24.611 §4.9.1.4). The caller works out the facts that need more than
// the request: what is international, whether the user is roaming.
type BarringCall struct {
	// Method is the SIP method of the request (request-name).
	Method string
	// Media are the media fields of the "m=" lines of the offer (media).
	Media []string
	// Anonymous: §4.5.2.6.2 — the request has P-Asserted-Identity and
	// Privacy "id", "header" or "user" (anonymous; ICB only).
	Anonymous bool
	// Diverted: the call was diverted before, from History-Info
	// (communication-diverted, NOTE 2; ICB).
	Diverted bool
	// Roaming: the served user is registered from another network
	// (roaming).
	Roaming bool
	// International, InternationalExHC: the called number, for OCB
	// (international, international-exHC).
	International, InternationalExHC bool
	// Party is the other party's identities for cp:identity: for ICB the
	// caller (P-Asserted-Identity, or also From or Referred-By), for OCB the
	// called party (Request-URI, or also To) — §4.5.2.6.1, §4.5.2.4.1.
	Party Party
}

// Party answers cp:identity for the other party of a call.
type Party struct {
	// Is reports whether the party has the identity uri (RFC 4745 §7.2: an
	// identity "expressed as a URI"). The caller compares URIs the way the
	// rest of the TAS does (telephone numbers by their digits).
	Is func(uri string) bool
	// Domains are the domains of the party's SIP identities, lower case
	// (RFC 4745 §7.1.3: <many> matches by domain). Empty for one known only
	// by a telephone number.
	Domains []string
	// Known: the party has an identity at all (<many/> "matches any
	// authenticated user", RFC 4745 §7.1.3.1).
	Known bool
}

// barringConds are the simservs conditions TS 24.611 §4.9.1.4 lists, besides
// cp:identity and cp:validity. presence-status is listed too; it needs
// presence, which the TAS does not have, so it stays unknown and false.
//
// OPEN: TS 24.611 §4.9.1.4 — presence-status, ocp:external-list and
// ocp:other-identity (OMA-TS-XDM_Core semantics, not available here) are not
// evaluated and so are false; cp:sphere is "Not applicable".
var barringConds = map[string]bool{"anonymous": true, "communication-diverted": true, "roaming": true,
	"international": true, "international-exHC": true, "request-name": true, "media": true,
	"rule-deactivated": true}

// Outcome is the result of evaluating a barring rule set.
type Outcome struct {
	Barred bool
	// Rule is the id of a matching rule that barred the call ("" when
	// allowed).
	Rule string
	// Anonymous: one of the matching rules had the anonymous condition, so
	// the AS answers as for ACR (§4.5.2.6.1: "where one of the matching rules
	// contained the anonymous condition, the AS shall execute the procedures
	// as specified in clause 4.5.2.6.2").
	Anonymous bool
}

// Evaluate applies the rule set to a call (TS 24.611 §4.9.1.3): every rule
// whose conditions are all true (or which has none) matches; if one matching
// rule says allow=true the call goes on, otherwise it is barred; with no
// matching rule it goes on. RFC 4745 §10.2: a matching rule without an
// <allow> counts as allow=false ("it assumes the lowest possible value").
// An inactive or absent element bars nothing.
func (b *Barring) Evaluate(call BarringCall) Outcome {
	if b == nil || !b.Active {
		return Outcome{}
	}
	var out Outcome
	for i := range b.Rules {
		r := &b.Rules[i]
		if !r.matches(call) {
			continue
		}
		if r.Allow != nil && *r.Allow {
			return Outcome{}
		}
		if !out.Barred {
			out.Barred, out.Rule = true, r.ID
		}
		if r.has("anonymous") {
			out.Anonymous = true
		}
	}
	return out
}

func (r *BarringRule) has(kind string) bool {
	for _, c := range r.conds {
		if c.kind == kind {
			return true
		}
	}
	return false
}

// HasCondition reports whether the rule has a condition element with this
// local name (for example "international").
func (r *BarringRule) HasCondition(kind string) bool { return r.has(kind) }

func (r *BarringRule) matches(call BarringCall) bool {
	for _, c := range r.conds {
		if !c.evalBarring(call) {
			return false
		}
	}
	return true
}

func (c cond) evalBarring(call BarringCall) bool {
	switch c.kind {
	case "rule-deactivated":
		return false // "always evaluates to false"
	case "anonymous":
		return call.Anonymous
	case "communication-diverted":
		return call.Diverted
	case "roaming":
		return call.Roaming
	case "international":
		return call.International
	case "international-exHC":
		return call.InternationalExHC
	case "request-name":
		// TS 24.623 request-name-type: "([A-Z])*"; SIP methods are
		// case-sensitive (RFC 3261 §7.1).
		return c.media == call.Method
	case "media", "validity":
		return c.eval(Call{Media: call.Media})
	case "identity":
		return c.ident.matches(call.Party)
	}
	return false // unknown (RFC 4745 §7)
}

// identity is a cp:identity condition (RFC 4745 §7.1).
type identity struct {
	ones []string
	many []many
	// other: a child element this package does not know, which "evaluates
	// to FALSE" (§7.1.1); it adds nothing to the OR.
}

// many is a <many> element (§7.1.3). Without a domain attribute it matches
// any domain; with one that domainKey cannot convert (domain ""), none.
type many struct {
	hasDomain     bool
	domain        string
	exceptIDs     []string
	exceptDomains []string
}

func readIdentity(n *node) *identity {
	id := &identity{}
	for i := range n.Nodes {
		x := &n.Nodes[i]
		switch {
		case x.is(NSCP, "one"):
			if v, ok := x.attr("id"); ok {
				id.ones = append(id.ones, strings.TrimSpace(v))
			}
		case x.is(NSCP, "many"):
			m := many{}
			if v, ok := x.attr("domain"); ok {
				m.hasDomain, m.domain = true, domainKey(v)
			}
			for j := range x.Nodes {
				y := &x.Nodes[j]
				if !y.is(NSCP, "except") {
					continue
				}
				if v, ok := y.attr("id"); ok {
					m.exceptIDs = append(m.exceptIDs, strings.TrimSpace(v))
				}
				if v, ok := y.attr("domain"); ok {
					m.exceptDomains = append(m.exceptDomains, domainKey(v))
				}
			}
			id.many = append(id.many, m)
		}
	}
	return id
}

// matches: §7.1.1 — true if any child is true (logical OR).
func (id *identity) matches(p Party) bool {
	if id == nil || !p.Known {
		return false
	}
	for _, v := range id.ones {
		if p.Is != nil && p.Is(v) {
			return true
		}
	}
	for _, m := range id.many {
		if m.matches(p) {
			return true
		}
	}
	return false
}

// matches: <many/> any known party (§7.1.3.1); with a domain, a party in it
// (§7.1.3.3); minus each <except> (§7.1.3, combined by OR).
func (m many) matches(p Party) bool {
	if m.hasDomain && !inDomain(p.Domains, m.domain) {
		return false
	}
	for _, v := range m.exceptIDs {
		if p.Is != nil && p.Is(v) {
			return false
		}
	}
	for _, d := range m.exceptDomains {
		if inDomain(p.Domains, d) {
			return false
		}
	}
	return true
}

func inDomain(domains []string, d string) bool {
	if d == "" {
		return false
	}
	for _, v := range domains {
		if domainKey(v) == d {
			return true
		}
	}
	return false
}

// domainKey is a domain for comparison (RFC 4745 §7.1.3): percent-encoding
// translated, then compared as ASCII, case ignored.
//
// OPEN: RFC 4745 §7.1.3 step 2 converts both with ToASCII (RFC 3490), which
// the standard library does not offer. A domain that is not plain ASCII is
// given "" here, which equals nothing ("If the conversion fails in step (2),
// the domains are not equal").
func domainKey(s string) string {
	s = strings.TrimSpace(s)
	if u, err := url.PathUnescape(s); err == nil {
		s = u
	}
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return ""
		}
	}
	return strings.TrimSuffix(strings.ToLower(s), ".")
}

// ParseCB reads the barring settings from a simservs document (TS 24.623
// §6.2), or from one barring element on its own (the form an XCAP node
// selector returns). It returns nil and no error when there are none.
func ParseCB(b []byte) (*CB, error) {
	root, err := parse(b)
	if err != nil {
		return nil, err
	}
	cb := &CB{}
	switch {
	case root.is(NS, "incoming-communication-barring"):
		cb.Incoming, err = readBarring(root)
		return cb, err
	case root.is(NS, "outgoing-communication-barring"):
		cb.Outgoing, err = readBarring(root)
		return cb, err
	case !root.is(NS, "simservs"):
		return nil, errors.New("simservs: the root element is neither simservs nor a barring element")
	}
	return cbOf(root)
}

func cbOf(root *node) (*CB, error) {
	cb := &CB{}
	for i := range root.Nodes {
		n := &root.Nodes[i]
		var dst **Barring
		switch {
		case n.is(NS, "incoming-communication-barring"):
			dst = &cb.Incoming
		case n.is(NS, "outgoing-communication-barring"):
			dst = &cb.Outgoing
		default:
			continue
		}
		if *dst != nil {
			return nil, fmt.Errorf("simservs: more than one %s element", n.XMLName.Local)
		}
		b, err := readBarring(n)
		if err != nil {
			return nil, err
		}
		*dst = b
	}
	if cb.Incoming == nil && cb.Outgoing == nil {
		return nil, nil
	}
	return cb, nil
}

func readBarring(n *node) (*Barring, error) {
	b := &Barring{}
	var err error
	if b.Active, err = active(n); err != nil {
		return nil, err
	}
	// §4.5.0 — "password-required": the TAS offers no password (plan m2.4
	// decision 3), so the attribute is read only to check it.
	if v, ok := n.attr("password-required"); ok {
		if _, err := xsBoolean(v); err != nil {
			return nil, err
		}
	}
	set := n.child(NSCP, "ruleset")
	if set == nil {
		return b, nil
	}
	ids := map[string]bool{}
	for i := range set.Nodes {
		rn := &set.Nodes[i]
		if !rn.is(NSCP, "rule") {
			continue
		}
		id, _ := rn.attr("id")
		r := BarringRule{ID: strings.TrimSpace(id), conds: readConds(rn, barringConds, true)}
		// §4.9.1.3 — "The "id" attribute value of a rule shall uniquely
		// identify the rule within a rule set" (RFC 4745 §13: required).
		if r.ID == "" || ids[r.ID] {
			return nil, fmt.Errorf("simservs: rule id %q missing or repeated", r.ID)
		}
		ids[r.ID] = true
		if as := rn.child(NSCP, "actions"); as != nil {
			if a := as.child(NS, "allow"); a != nil {
				v, err := xsBoolean(a.Text)
				if err != nil {
					return nil, err
				}
				r.Allow = &v
			}
		}
		b.Rules = append(b.Rules, r)
	}
	return b, nil
}
