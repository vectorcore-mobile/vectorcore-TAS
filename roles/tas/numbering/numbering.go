// Package numbering is the local numbering module: it turns a number in
// non-international format in the Request-URI into an international tel URI or
// a globally routable SIP URI (TS 23.228 §4.2.2; TS 24.229 §5.7.1.7; TS 24.229
// §4.6 for local service numbers).
//
// This package only decides; the TAS core (roles/tas) changes the request and
// proxies it (TS 24.229 §5.7.4). Plan and decisions: docs/plans/m0-m1.md.
package numbering

import (
	"net/url"
	"regexp"
	"strings"

	"vectorcore-tas/internal/sip"
)

// Class is how a number in non-international format is read
// (TS 24.229 §5.7.1.7.1).
type Class int

const (
	HomeLocal Class = iota + 1 // a home-local number
	GeoLocal                   // a geo-local number
	Other                      // "any other value" of phone-context (§5.7.1.7.1 item 3)
)

func (c Class) String() string {
	switch c {
	case HomeLocal:
		return "home-local"
	case GeoLocal:
		return "geo-local"
	case Other:
		return "other"
	}
	return "unknown"
}

// Prefix is an operator prefix that tells a geo-local from a home-local
// number (TS 24.229 §5.7.1.7.1, first paragraph).
type Prefix struct {
	Digits string
	Class  Class
}

// Rule translates a matching home-local number.
type Rule struct {
	Name  string
	Match *regexp.Regexp // over the dialled digits
	// URI is the new Request-URI; {number} is replaced by the dialled digits and
	// {caller_area} by the caller's area code (see Settings.CallerArea).
	URI string
	// ServiceAccess marks a service access number (TS 24.229 §5.7.1.22): the
	// new Request-URI gets cause=380 and the core adds a History-Info entry.
	ServiceAccess bool
}

// Settings are the module's validated settings.
type Settings struct {
	HomeDomains []string // phone-context values meaning the home network, lower case
	Prefixes    []Prefix
	// PreferPrefix: when the prefix and the phone-context contradict, the prefix
	// wins; otherwise the phone-context (§5.7.1.7.1: "according to operator policy").
	PreferPrefix bool
	// Default is the class of a number with neither (§5.7.1.7.1: "according to
	// operator policy").
	Default Class
	// CallerArea finds the caller's area code in the caller's number: its first
	// capture group. nil: {caller_area} never matches.
	CallerArea *regexp.Regexp
	Rules      []Rule
}

// Result is the outcome for one request.
type Result struct {
	URI           string // the new Request-URI; "" leaves it unchanged
	Rule          string // the rule used
	ServiceAccess bool
	Class         Class  // 0 when the Request-URI holds no local number
	Why           string // when unchanged: why, for the log
}

// Translate reads ruri and, for a home-local number a rule matches, returns the
// new Request-URI. caller is the served user's URI (from P-Served-User).
//
// TS 24.229 §5.7.1.7.2 — when translation fails, the AS either answers or
// leaves the Request-URI unmodified, "based on local policy". Operator
// decision 2026-12-10: unmodified (Result.URI == ""); the S-CSCF then sends it to
// its default route (TS 24.229 §5.4.3.2 step 10).
func (s *Settings) Translate(ruri, caller string) Result {
	n, ok := parseLocal(ruri)
	if !ok {
		return Result{Why: "not a number in non-international format"}
	}
	class := s.classify(n)
	if class != HomeLocal {
		// OPEN: TS 24.229 §5.7.1.7.2 — geo-local numbers (the visited network's
		// services and addressing plan, "+g.3gpp.home-visited") and numbers of a
		// third network are not translated yet (out of scope for M1: no roaming
		// users). They take the failure path.
		return Result{Class: class, Why: class.String() + " number: not translated"}
	}
	// §5.7.1.7.2 — "determine whether the home-local number is used to access a
	// service or the local addressing plan": the operator's rules say which.
	for _, r := range s.Rules {
		if !r.Match.MatchString(n.digits) {
			continue
		}
		v := strings.ReplaceAll(r.URI, "{number}", n.digits)
		if strings.Contains(v, "{caller_area}") {
			area := s.callerArea(caller)
			if area == "" {
				continue // no area code: the rule does not apply
			}
			v = strings.ReplaceAll(v, "{caller_area}", area)
		}
		u, err := sip.ParseURI(v)
		if err != nil {
			continue
		}
		if r.ServiceAccess {
			// TS 24.229 §5.7.1.22 item 1 — the "cause" SIP URI parameter
			// (RFC 4458) set to 380 (RFC 8119 §3.2).
			u.Params.Set("cause", "380")
		}
		return Result{URI: u.String(), Rule: r.Name, ServiceAccess: r.ServiceAccess, Class: class}
	}
	return Result{Class: class, Why: "no rule matched"}
}

// local is a number in non-international format.
type local struct {
	digits     string // visual separators removed
	context    string // phone-context, lower case; "" when absent
	hasContext bool
}

// parseLocal finds a number in non-international format: a tel URI
// (RFC 3966 §3 local-number) or a SIP URI with user=phone whose user part is
// one (RFC 3261 §19.1.6).
//
// OPEN: TS 24.229 §5.1.2A.1.3 item 3 — dial strings sent as a SIP URI with
// user=dialstring (RFC 4967) are not read: no capture shows our phones using
// them. They are left unchanged.
func parseLocal(ruri string) (local, bool) {
	u, err := sip.ParseURI(ruri)
	if err != nil {
		return local{}, false
	}
	var sub string
	switch {
	case u.Scheme == "tel":
		sub = u.Opaque
	case u.IsSIP() && strings.EqualFold(paramOf(u.Params, "user"), "phone"):
		if sub, err = url.PathUnescape(u.User); err != nil {
			return local{}, false
		}
	default:
		return local{}, false
	}
	number, params, _ := strings.Cut(sub, ";")
	if strings.HasPrefix(number, "+") {
		return local{}, false // a global number (RFC 3966 §5.1.4)
	}
	// RFC 3966 §5.1.1 — visual separators carry no meaning.
	number = strings.Map(func(r rune) rune {
		if strings.ContainsRune("-.()", r) {
			return -1
		}
		return r
	}, number)
	// RFC 3966 §3 — local-number-digits: phonedigit-hex (HEXDIG, "*", "#").
	if number == "" || strings.Trim(number, "0123456789abcdefABCDEF*#") != "" {
		return local{}, false
	}
	n := local{digits: number}
	for p := range strings.SplitSeq(params, ";") {
		name, value, _ := strings.Cut(p, "=")
		if strings.EqualFold(strings.TrimSpace(name), "phone-context") {
			n.context, n.hasContext = strings.ToLower(strings.TrimSpace(value)), true
		}
	}
	return n, true
}

func paramOf(p sip.Params, name string) string {
	v, _ := p.Get(name)
	return v
}

// classify is TS 24.229 §5.7.1.7.1.
func (s *Settings) classify(n local) Class {
	var byContext, byPrefix Class
	if n.hasContext {
		byContext = s.contextClass(n.context)
	}
	for _, p := range s.Prefixes {
		if strings.HasPrefix(n.digits, p.Digits) {
			byPrefix = p.Class
			break
		}
	}
	switch {
	case byContext != 0 && byPrefix != 0 && byContext != byPrefix:
		// "the AS shall ignore either the prefix or the phone-context tel URI
		// parameter according to operator policy".
		if s.PreferPrefix {
			return byPrefix
		}
		return byContext
	case byContext != 0:
		return byContext
	case byPrefix != 0:
		return byPrefix
	}
	return s.Default
}

// contextClass reads a phone-context value (§5.7.1.7.1 items 1–3):
//   - the home network domain name → home-local (item 2);
//   - "geo-local." before it, or access technology information → geo-local
//     (item 1). TS 24.229 §7.2A.10.3 builds every access technology value as
//     domain labels before the home network domain name, so any subdomain of
//     a home domain is read as geo-local;
//   - anything else, a global number prefix included → other (item 3).
func (s *Settings) contextClass(ctx string) Class {
	for _, d := range s.HomeDomains {
		if ctx == d {
			return HomeLocal
		}
		if strings.HasSuffix(ctx, "."+d) {
			return GeoLocal
		}
	}
	return Other
}

// callerArea returns the caller's area code, or "".
func (s *Settings) callerArea(caller string) string {
	if s.CallerArea == nil || caller == "" {
		return ""
	}
	u, err := sip.ParseURI(caller)
	if err != nil {
		return ""
	}
	var number string
	switch {
	case u.Scheme == "tel":
		number = u.Opaque
	case u.IsSIP():
		number = u.User
	default:
		return ""
	}
	number, _, _ = strings.Cut(number, ";")
	if !strings.HasPrefix(number, "+") {
		return "" // only a global number names an area
	}
	m := s.CallerArea.FindStringSubmatch(number)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}
