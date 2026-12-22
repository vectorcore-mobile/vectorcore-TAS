package simservs

import (
	"errors"
	"fmt"
	"strings"
)

// Event is the moment in a call at which rules are selected (TS 24.604
// §4.9.1.1: "not all rules can be matched at the same moment in the call").
type Event int

const (
	// Setup is the initial INVITE: rules without a busy, no-answer or
	// not-reachable condition ("normally rules are evaluated at communication
	// setup time", §4.9.1.1).
	Setup Event = iota
	// Busy: "Receipt of a SIP 486 (Busy Here) response is a busy indication"
	// (§4.9.1.3 busy).
	Busy
	// NoAnswer: "a no-answer timeout is detected or ... a no answer
	// indication is received" (§4.9.1.3 no-answer).
	NoAnswer
	// NotReachable: §4.9.1.3 not-reachable, §4.5.2.6.6.
	NotReachable
)

func (e Event) String() string {
	return [...]string{"setup", "busy", "no-answer", "not-reachable"}[e]
}

// condition is the element that makes a rule wait for an event.
func (e Event) condition() string {
	return [...]string{"", "busy", "no-answer", "not-reachable"}[e]
}

// Reveal is a reveal-URI-options-type value (TS 24.604 §4.9.2).
type Reveal int

const (
	RevealTrue Reveal = iota // the schema default
	RevealFalse
	RevealNotGRUU // "not-reveal-GRUU"
)

// ForwardTo is the forward-to action (TS 24.604 §4.9.1.4), with the schema
// defaults (§4.9.2) for absent elements.
type ForwardTo struct {
	// Target is the forwarded-to address. "" means: "An empty target element
	// indicates that the CDIV service is not registered but is provisioned
	// for the user."
	Target                           string
	NotifyCaller                     bool // default true
	RevealIdentityToCaller           Reveal
	RevealServedUserIdentityToCaller Reveal
	NotifyServedUser                 bool // default false
	NotifyServedUserOnOutboundCall   bool // default false
	RevealIdentityToTarget           Reveal
}

// Rule is one cp:rule (RFC 4745 §6, TS 24.604 §4.9.1.2).
type Rule struct {
	ID    string
	conds []cond
	// Forward is the forward-to action; nil when the actions are empty
	// (§4.9.1.4: the AS "abandons the rest of the rules and continues with
	// the terminating procedures").
	Forward *ForwardTo
	// Default: an operator default rule added by WithDefaults, not one of the
	// user's own.
	Default bool
}

// cond is one condition element.
type cond struct {
	kind  string      // local name, or "" for one this package cannot evaluate
	media string      // media; also request-name's value
	valid [][2]string // validity: from, until
	ident *identity   // cp:identity (barring only)
}

// CDIV is a communication-diversion element (TS 24.604 §4.9.1.1).
type CDIV struct {
	Active       bool
	NoReplyTimer int // seconds; 0 when absent
	Rules        []Rule
}

// Call is what rule conditions are evaluated against.
type Call struct {
	Event Event
	// Unregistered: the served user is not registered (§4.9.1.3
	// not-registered).
	Unregistered bool
	// Media are the media fields of the "m=" lines of the SDP offer in the
	// initial INVITE (§4.9.1.3 media).
	Media []string
	// Anonymous: "the P-Asserted-Identity of the calling user is not provided
	// or privacy restricted" (§4.9.1.3 anonymous).
	Anonymous bool
}

// Select returns the rule that matches at this moment of the call, or nil
// (§4.9.1.1, §4.9.1.2): the rules applicable to the event are tried in
// document order, and the first whose conditions are all true (or which has
// none) is taken; the rest are discarded.
func (c *CDIV) Select(call Call) *Rule {
	if c == nil || !c.Active {
		return nil
	}
	for i := range c.Rules {
		r := &c.Rules[i]
		if r.applies(call.Event) && r.matches(call) {
			return r
		}
	}
	return nil
}

// Waits reports whether an active rule waits for the event, so that the AS
// knows whether it must watch for it (for no-answer: run the no reply timer).
func (c *CDIV) Waits(e Event) bool {
	if c == nil || !c.Active {
		return false
	}
	for i := range c.Rules {
		if c.Rules[i].applies(e) && !c.Rules[i].has("rule-deactivated") {
			return true
		}
	}
	return false
}

// HasCondition reports whether the rule has a condition element with this
// local name (for example "not-registered").
func (r *Rule) HasCondition(kind string) bool { return r.has(kind) }

func (r *Rule) has(kind string) bool {
	for _, c := range r.conds {
		if c.kind == kind {
			return true
		}
	}
	return false
}

// applies: §4.9.1.1 "the set of rules to process contains only the rules
// applicable for that specific network event". A rule with an event condition
// belongs to that event; a rule with none belongs to setup.
func (r *Rule) applies(e Event) bool {
	if e == Setup {
		return !r.has("busy") && !r.has("no-answer") && !r.has("not-reachable")
	}
	return r.has(e.condition())
}

// matches: "conditions are present and they all evaluate to true" (an absent
// or empty <conditions> element matches).
func (r *Rule) matches(call Call) bool {
	for _, c := range r.conds {
		if !c.eval(call) {
			return false
		}
	}
	return true
}

func (c cond) eval(call Call) bool {
	switch c.kind {
	case "busy", "no-answer":
		return call.Event.condition() == c.kind
	case "not-reachable":
		// TS 24.604 §4.9.1.3 not-reachable NOTE 2: "The UE being not reachable
		// does not include being not registered": for an unregistered user only
		// not-registered (CFNL) applies.
		return call.Event.condition() == c.kind && !call.Unregistered
	case "not-registered":
		return call.Unregistered
	case "rule-deactivated":
		return false // "always evaluates to false"
	case "media":
		// "matches the media field in one of the "m=" lines". RFC 4566 §5.14:
		// media is a token; compared as written.
		for _, m := range call.Media {
			if m == c.media {
				return true
			}
		}
		return false
	case "anonymous":
		return call.Anonymous
	case "validity":
		// RFC 4745 §7.4 — true if now is at or after a <from> and before the
		// <until> after it.
		now := timeNow()
		for _, p := range c.valid {
			from, err1 := parseTime(p[0])
			until, err2 := parseTime(p[1])
			if err1 == nil && err2 == nil && !now.Before(from) && now.Before(until) {
				return true
			}
		}
		return false
	}
	// RFC 4745 §7: "a child element of the <conditions> element is in a
	// namespace that is not known or not supported, then this child element
	// evaluates to FALSE".
	// OPEN: TS 24.604 §4.9.1.3 — cp:identity, presence-status,
	// ocp:external-list (OMA-TS-XDM-Core-V1_1 semantics, not available here)
	// are not evaluated and so are false too; cp:sphere and ocp:other-identity
	// are "Not applicable" to CDIV.
	return false
}

// conditions known to this package, in the simservs namespace (TS 24.623
// XCAP.xsd; TS 24.604 §4.9.1.3).
var ssConds = map[string]bool{"busy": true, "no-answer": true, "not-reachable": true, "not-registered": true,
	"rule-deactivated": true, "media": true, "anonymous": true}

// readConds reads the conditions of a cp:rule: the simservs ones in known,
// cp:validity, and cp:identity when identity is set. Any other child gets
// kind "", which evaluates to false (RFC 4745 §7).
func readConds(rule *node, known map[string]bool, identity bool) []cond {
	cs := rule.child(NSCP, "conditions")
	if cs == nil {
		return nil
	}
	var out []cond
	for i := range cs.Nodes {
		x := &cs.Nodes[i]
		c := cond{}
		switch {
		case x.XMLName.Space == NS && known[x.XMLName.Local]:
			c.kind = x.XMLName.Local
			c.media = strings.TrimSpace(x.Text)
		case x.is(NSCP, "validity"):
			c.kind = "validity"
			var from string
			for j := range x.Nodes {
				switch y := &x.Nodes[j]; {
				case y.is(NSCP, "from"):
					from = y.Text
				case y.is(NSCP, "until"):
					c.valid = append(c.valid, [2]string{from, y.Text})
					from = ""
				}
			}
		case identity && x.is(NSCP, "identity"):
			c.kind = "identity"
			c.ident = readIdentity(x)
		}
		out = append(out, c)
	}
	return out
}

// ParseCDIV reads the communication diversion settings from a simservs
// document (TS 24.623 §6.2), or from a communication-diversion element on its
// own (the form an XCAP node selector returns). It returns nil and no error
// when there are none.
func ParseCDIV(b []byte) (*CDIV, error) {
	root, err := parse(b)
	if err != nil {
		return nil, err
	}
	if root.is(NS, "communication-diversion") {
		return readCDIV(root)
	}
	if !root.is(NS, "simservs") {
		return nil, errors.New("simservs: the root element is neither simservs nor communication-diversion")
	}
	return cdivOf(root)
}

func cdivOf(root *node) (*CDIV, error) {
	var found *node
	for i := range root.Nodes {
		if root.Nodes[i].is(NS, "communication-diversion") {
			if found != nil {
				return nil, errors.New("simservs: more than one communication-diversion element")
			}
			found = &root.Nodes[i]
		}
	}
	if found == nil {
		return nil, nil
	}
	return readCDIV(found)
}

func readCDIV(n *node) (*CDIV, error) {
	c := &CDIV{}
	var err error
	if c.Active, err = active(n); err != nil {
		return nil, err
	}
	if t := n.child(NS, "NoReplyTimer"); t != nil {
		v, err := atoi(t.Text)
		if err != nil {
			return nil, err
		}
		if v < MinNoReplyTimer || v > MaxNoReplyTimer {
			return nil, fmt.Errorf("simservs: NoReplyTimer %d is outside %d to %d (TS 24.604 §4.9.2)", v,
				MinNoReplyTimer, MaxNoReplyTimer)
		}
		c.NoReplyTimer = v
	}
	set := n.child(NSCP, "ruleset")
	if set == nil {
		return c, nil
	}
	ids := map[string]bool{}
	for i := range set.Nodes {
		rn := &set.Nodes[i]
		if !rn.is(NSCP, "rule") {
			continue
		}
		r, err := readRule(rn)
		if err != nil {
			return nil, err
		}
		// §4.9.1.2 — "The "id" attribute value of a rule shall uniquely
		// identify the rule within a rule set" (RFC 4745 §13: required).
		if r.ID == "" || ids[r.ID] {
			return nil, fmt.Errorf("simservs: rule id %q missing or repeated", r.ID)
		}
		ids[r.ID] = true
		c.Rules = append(c.Rules, r)
	}
	return c, nil
}

func readRule(n *node) (Rule, error) {
	id, _ := n.attr("id")
	r := Rule{ID: strings.TrimSpace(id), conds: readConds(n, ssConds, false)}
	as := n.child(NSCP, "actions")
	if as == nil {
		return r, nil
	}
	f := as.child(NS, "forward-to")
	if f == nil {
		return r, nil
	}
	fw := &ForwardTo{NotifyCaller: true}
	if t := f.child(NS, "target"); t != nil {
		fw.Target = strings.TrimSpace(t.Text)
	}
	var err error
	for _, b := range []struct {
		name string
		v    *bool
	}{{"notify-caller", &fw.NotifyCaller}, {"notify-served-user", &fw.NotifyServedUser},
		{"notify-served-user-on-outbound-call", &fw.NotifyServedUserOnOutboundCall}} {
		if x := f.child(NS, b.name); x != nil {
			if *b.v, err = xsBoolean(x.Text); err != nil {
				return r, err
			}
		}
	}
	for _, o := range []struct {
		name string
		v    *Reveal
	}{{"reveal-identity-to-caller", &fw.RevealIdentityToCaller},
		{"reveal-served-user-identity-to-caller", &fw.RevealServedUserIdentityToCaller},
		{"reveal-identity-to-target", &fw.RevealIdentityToTarget}} {
		if x := f.child(NS, o.name); x != nil {
			switch strings.TrimSpace(x.Text) {
			case "true":
				*o.v = RevealTrue
			case "false":
				*o.v = RevealFalse
			case "not-reveal-GRUU":
				*o.v = RevealNotGRUU
			default:
				return r, fmt.Errorf("simservs: %s %q is not true, false or not-reveal-GRUU", o.name,
					strings.TrimSpace(x.Text))
			}
		}
	}
	r.Forward = fw
	return r, nil
}

// DefaultConditions are the conditions an operator default rule may have: the
// call-event and registration conditions of TS 24.604 §4.9.1.3 among those
// GSMA IR.92 17.0 §2.3.8 table 2.2 requires (the others there are media and
// rule-deactivated).
var DefaultConditions = []string{"busy", "no-answer", "not-reachable", "not-registered"}

// DefaultRuleID is the id of the operator default rule for a condition.
func DefaultRuleID(condition string) string { return "operator-default-" + condition }

// WithDefaults returns the settings a call is handled with when the operator
// gives every user default forwarding (operator decision 2026-12-16,
// docs/plans/m2-voicemail.md decisions 3 and 6: "users' settings are priority
// but defaults to voicemail"). For each condition in conds that no rule of the
// user has (active or deactivated), a rule forwarding to target with that one
// condition is added after the user's rules, so that the user's rules are
// always tried first (§4.9.1.1: first match in document order). A user who has
// switched the service off (active false) gets none. A user with no settings
// (c nil) gets the defaults alone, active.
//
// The result is a new value; c is not changed and nothing is stored.
func (c *CDIV) WithDefaults(target string, conds []string) *CDIV {
	if target == "" || len(conds) == 0 {
		return c
	}
	out := &CDIV{Active: true}
	if c != nil {
		if !c.Active {
			return c
		}
		out.NoReplyTimer = c.NoReplyTimer
		out.Rules = append(out.Rules, c.Rules...)
	}
	for _, k := range conds {
		if c.anyRuleHas(k) {
			continue
		}
		out.Rules = append(out.Rules, Rule{ID: DefaultRuleID(k), conds: []cond{{kind: k}}, Default: true,
			// §4.9.2 — the schema defaults for the absent forward-to elements.
			Forward: &ForwardTo{Target: target, NotifyCaller: true}})
	}
	return out
}

// anyRuleHas reports whether one of the rules has the condition.
func (c *CDIV) anyRuleHas(kind string) bool {
	if c == nil {
		return false
	}
	for i := range c.Rules {
		if c.Rules[i].has(kind) {
			return true
		}
	}
	return false
}
