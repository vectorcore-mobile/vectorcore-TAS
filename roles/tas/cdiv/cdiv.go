// Package cdiv holds the parts of communication diversion (TS 24.604 V17.0.0)
// that need no SIP transaction: settings, the cause values, counting earlier
// diversions, and the diverted-to Request-URI.
package cdiv

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/roles/tas/simservs"
)

// Cause values (RFC 4458 cause-param) for each kind of diversion: TS 24.604
// §4.5.2.6.2.2 a).
const (
	CauseCFB         = "486" // communication forwarding busy
	CauseCFNR        = "408" // communication forwarding no reply
	CauseCFU         = "302" // communication forwarding unconditional
	CauseCDImmediate = "480" // communication deflection (immediate response)
	CauseCFNL        = "404" // communication forwarding not logged in
	CauseCDAlerting  = "487" // communication deflection during alerting
	CauseCFNRc       = "503" // communication forwarding on subscriber not reachable
)

// causes are the values §4.5.2.6.1 counts as diversions ("the entries
// including a cause-param URI parameter with cause values specified in
// subclause 4.5.2.6.2.2").
var causes = map[string]bool{CauseCFB: true, CauseCFNR: true, CauseCFU: true, CauseCDImmediate: true,
	CauseCFNL: true, CauseCDAlerting: true, CauseCFNRc: true}

// Limits for the operator's settings.
const (
	// TS 22.082 V17.0.0 §1.4.6: "The maximum number of tandem forwarding
	// connections should be limited to a value between 1 and 5."
	MinDiversions = 1
	MaxDiversions = 5
)

// Config is the "cdiv" part of the "mmtel" section.
type Config struct {
	// MaxDiversions: TS 24.604 table 4.3.1.2 "Total number of all diversions
	// for each communication ... upper limit is based on operator policy".
	MaxDiversions int `yaml:"max_diversions"`
	// NoReplyTimer is the default no reply timer: TS 24.604 §4.8.1 "timer
	// default duration shall be a service provider option"; a user's
	// NoReplyTimer element replaces it (GSMA IR.92 17.0 §2.3.8 table 2.2).
	NoReplyTimer config.Duration `yaml:"no_reply_timer"`
	// AuthorizedWhenAbsent: a user whose MMTEL data in the HSS has no operator
	// part for CDIV (or no data at all) may use CDIV, and gets the voicemail
	// defaults (docs/plans/m2-sh.md decision 1a). TS 29.364 §7.2.8.2.1 only
	// says how the operator authorizes CDIV, not what an AS does without it.
	AuthorizedWhenAbsent *bool `yaml:"authorized_when_absent"`
}

// Settings are the checked Config.
type Settings struct {
	MaxDiversions        int
	NoReplyTimer         time.Duration
	AuthorizedWhenAbsent bool
}

// Settings checks the values.
func (c Config) Settings() (Settings, error) {
	s := Settings{MaxDiversions: c.MaxDiversions, NoReplyTimer: time.Duration(c.NoReplyTimer)}
	var errs []error
	if s.MaxDiversions < MinDiversions || s.MaxDiversions > MaxDiversions {
		errs = append(errs, fmt.Errorf("mmtel.cdiv.max_diversions must be %d to %d (TS 22.082 §1.4.6)",
			MinDiversions, MaxDiversions))
	}
	lo, hi := simservs.MinNoReplyTimer*time.Second, simservs.MaxNoReplyTimer*time.Second
	if s.NoReplyTimer < lo || s.NoReplyTimer > hi || s.NoReplyTimer%time.Second != 0 {
		errs = append(errs, fmt.Errorf("mmtel.cdiv.no_reply_timer must be whole seconds, %v to %v (TS 24.604 §4.9.2)", lo, hi))
	}
	if c.AuthorizedWhenAbsent == nil {
		errs = append(errs, errors.New("mmtel.cdiv.authorized_when_absent must be true or false"))
	} else {
		s.AuthorizedWhenAbsent = *c.AuthorizedWhenAbsent
	}
	return s, errors.Join(errs...)
}

// VoicemailConfig is the "voicemail" part of the "mmtel" section: the voicemail
// system that calls are forwarded to (docs/plans/m2-voicemail.md). A voicemail
// system is a diversion target (TS 24.604 §4.5.2.6.1: "a non-retargeting
// destination (e.g. Voicemail)"), reached at its own address (RFC 4458 §2).
type VoicemailConfig struct {
	// URI is the voicemail system's address, a SIP or tel URI. "": no
	// voicemail; Defaults and OverLimit are then not used.
	URI string `yaml:"uri"`
	// Defaults are the conditions every user forwards to URI unless their own
	// settings have a rule for that condition (operator decision 2026-12-16).
	// Empty: no default forwarding.
	Defaults []string `yaml:"defaults" enum:"busy,no-answer,not-reachable,not-registered"`
	// OverLimit is what happens when a call to URI would pass max_diversions:
	// TS 24.604 §4.5.2.6.1 "if the diverted-to destination is known to be a
	// non-retargeting destination (e.g. Voicemail), then it is based on
	// operator policy to allow the communication diversion to be executed".
	OverLimit string `yaml:"over_limit" enum:",reject,allow"`
	// Target adds RFC 4458's target parameter (the mailbox, §2.1) to the
	// Request-URI of calls forwarded to URI, for voicemail systems that read
	// the mailbox there rather than from History-Info: none (default), number
	// (the served user's telephone number, e.g. +15550100) or uri (the served
	// user's identity, e.g. tel:+15550100 or sip:alice@ims.example.net).
	Target string `yaml:"target" enum:",none,number,uri"`
	// OwnNumber: a user who calls their own number reaches URI, to listen to
	// their messages. No specification covers it (operator request 2026-12-25).
	OwnNumber bool `yaml:"own_number"`
}

// Voicemail is the checked VoicemailConfig.
type Voicemail struct {
	URI       string // as configured; "" when off
	SIP       string // URI as a SIP URI, to recognise it as a target
	Defaults  []string
	OverLimit bool   // allow a diversion to URI past the limit
	Target    string // "", "number" or "uri": the target parameter to add
	OwnNumber bool   // calls of a user to their own number go to URI
}

// Settings checks the values. home is the home network domain (ToSIP).
func (c VoicemailConfig) Settings(home string) (Voicemail, error) {
	v := Voicemail{URI: strings.TrimSpace(c.URI), OwnNumber: c.OwnNumber}
	var errs []error
	seen := map[string]bool{}
	for _, d := range c.Defaults {
		d = strings.TrimSpace(d)
		if !slices.Contains(simservs.DefaultConditions, d) {
			errs = append(errs, fmt.Errorf("mmtel.voicemail.defaults: %q is not one of %s", d,
				strings.Join(simservs.DefaultConditions, ", ")))
			continue
		}
		if !seen[d] {
			seen[d] = true
			v.Defaults = append(v.Defaults, d)
		}
	}
	switch c.OverLimit {
	case "reject", "":
	case "allow":
		v.OverLimit = true
	default:
		errs = append(errs, errors.New("mmtel.voicemail.over_limit must be reject or allow"))
	}
	switch c.Target {
	case "", "none":
	case "number", "uri":
		v.Target = c.Target
	default:
		errs = append(errs, errors.New("mmtel.voicemail.target must be none, number or uri"))
	}
	if v.URI == "" {
		return Voicemail{}, errors.Join(errs...)
	}
	if c.OverLimit == "" {
		errs = append(errs, errors.New("mmtel.voicemail.over_limit must be reject or allow when uri is set"))
	}
	s, err := ToSIP(v.URI, home)
	if err != nil {
		errs = append(errs, fmt.Errorf("mmtel.voicemail.uri: %w", err))
	}
	v.SIP = s
	return v, errors.Join(errs...)
}

// Is reports whether a diverted-to Request-URI is the voicemail system
// (RFC 3261 §19.1.4 comparison; the cause parameter, absent from the
// configured URI, is not compared).
func (v Voicemail) Is(target string) bool {
	return v.SIP != "" && sip.EqualURIs(v.SIP, target)
}

// WithTarget returns the diverted-to Request-URI with RFC 4458's target
// parameter naming the served user's mailbox (§2.1), when v asks for one and
// the request goes to the voicemail system. served is the served user's
// identity as the settings store keys it (tel:+<number>, or a SIP URI).
// RFC 4458 §5: target-param = "target" EQUAL pvalue (RFC 3261 §25.1), so
// characters outside paramchar, "@" and ";" among them, are escaped.
func (v Voicemail) WithTarget(uri, served string) (string, error) {
	if v.Target == "" || served == "" || !v.Is(uri) {
		return uri, nil
	}
	box := served
	if v.Target == "number" {
		if n, ok := strings.CutPrefix(served, "tel:"); ok {
			box, _, _ = strings.Cut(n, ";")
		}
	}
	u, err := sip.ParseURI(uri)
	if err != nil || !u.IsSIP() {
		return "", fmt.Errorf("cdiv: %q is not a SIP URI", uri)
	}
	u.Params.Set("target", escapeParam(box))
	return u.String(), nil
}

// escapeParam escapes a URI parameter value: RFC 3261 §25.1 paramchar is
// param-unreserved ("[" "]" "/" ":" "&" "+" "$"), unreserved or escaped. A "%"
// is kept: the identities come from parsed URIs, whose escapes are kept as
// received.
func escapeParam(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreserved(c) || strings.IndexByte("[]/:&+$%", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// Count returns the number of diversions recorded in History-Info entries
// (TS 24.604 §4.5.2.6.1, first way: entries whose hi-targeted-to-uri carries
// one of the cause values of §4.5.2.6.2.2). Entries that cannot be read are
// not counted.
func Count(entries []string) int {
	n := 0
	for _, e := range entries {
		na, err := sip.ParseNameAddr(e)
		if err != nil {
			continue
		}
		if c := CauseOf(na.URI); causes[c] {
			n++
		}
	}
	return n
}

// CauseOf returns the "cause" URI parameter of a SIP or tel URI (RFC 4458 §3;
// in a tel URI as a parameter too, RFC 3966 §5.1.6 extension), or "".
func CauseOf(uri string) string {
	u, err := sip.ParseURI(uri)
	if err != nil {
		return ""
	}
	if u.IsSIP() {
		v, _ := u.Params.Get("cause")
		return v
	}
	_, params, _ := strings.Cut(u.Opaque, ";")
	for p := range strings.SplitSeq(params, ";") {
		if n, v, _ := strings.Cut(p, "="); strings.EqualFold(n, "cause") {
			return v
		}
	}
	return ""
}

// ToSIP returns a SIP URI for a forwarding target or a History-Info entry.
// TS 24.604 §4.5.2.6.2.2 a): "if the <target> element contains a tel URI, the
// AS shall convert the tel URI into a SIP URI as specified in RFC 3261 [6], and
// include a user parameter set to "phone"". RFC 3261 §19.1.6: the
// telephone-subscriber (number and its parameters) is the user part, and the
// host is a domain of ours (home, the home network domain).
// A SIP or SIPS URI is returned as it is; other schemes are refused.
func ToSIP(uri, home string) (string, error) {
	u, err := sip.ParseURI(strings.TrimSpace(uri))
	if err != nil {
		return "", fmt.Errorf("cdiv: target %q is not a URI", uri)
	}
	if u.IsSIP() {
		return u.String(), nil
	}
	if u.Scheme != "tel" || u.Opaque == "" || home == "" {
		return "", fmt.Errorf("cdiv: target %q is neither a SIP nor a tel URI", uri)
	}
	// RFC 3261 §25.1: ";" and "=" may stay unescaped in the user part
	// (user-unreserved); other characters are escaped.
	user := escapeUser(u.Opaque)
	return "sip:" + user + "@" + home + ";user=phone", nil
}

func escapeUser(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUserChar(c) {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// isUserChar: RFC 3261 §25.1 unreserved / user-unreserved, plus "%" for escapes
// already present.
// isUnreserved: RFC 3261 §25.1 unreserved = alphanum / mark.
func isUnreserved(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("-_.!~*'()", c) >= 0
}

func isUserChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("-_.!~*'()&=+$,;?/%", c) >= 0
}

// WithCause returns a SIP URI with its "cause" parameter set (RFC 4458 §3,
// TS 24.604 §4.5.2.6.2.2 a): "The AS shall set in the SIP URI the cause-param
// parameter").
func WithCause(uri, cause string) (string, error) {
	u, err := sip.ParseURI(uri)
	if err != nil || !u.IsSIP() {
		return "", fmt.Errorf("cdiv: %q is not a SIP URI", uri)
	}
	u.Params.Set("cause", cause)
	return u.String(), nil
}

// WithHeader returns a SIP URI with an escaped header field added to its
// headers part (RFC 3261 §19.1.1; RFC 7044 §5: Reason and Privacy "in
// escaped form" in hi-targeted-to-uri).
func WithHeader(uri, name, value string) (string, error) {
	u, err := sip.ParseURI(uri)
	if err != nil || !u.IsSIP() {
		return "", fmt.Errorf("cdiv: %q is not a SIP URI", uri)
	}
	h := name + "=" + url.QueryEscape(value)
	h = strings.ReplaceAll(h, "+", "%20") // QueryEscape writes a space as "+"
	if u.Headers == "" {
		u.Headers = h
	} else {
		u.Headers += "&" + h
	}
	return u.String(), nil
}

// HasHeader reports whether a URI's headers part has a header field with this
// value (compared unescaped, case-insensitive).
func HasHeader(uri, name, value string) bool {
	u, err := sip.ParseURI(uri)
	if err != nil || u.Headers == "" {
		return false
	}
	for h := range strings.SplitSeq(u.Headers, "&") {
		n, v, _ := strings.Cut(h, "=")
		if !strings.EqualFold(n, name) {
			continue
		}
		if d, err := url.QueryUnescape(v); err == nil {
			v = d
		}
		if strings.EqualFold(v, value) {
			return true
		}
	}
	return false
}

// WithoutTelParams removes parameters from the number of a tel URI, or from
// the user part of a SIP URI with user=phone (TS 24.604 §4.5.2.6.2.2 b) 1):
// "The "rn" and "npdi" tel URI parameters defined by IETF RFC 4694 [30] should
// be removed").
func WithoutTelParams(uri string, names ...string) string {
	u, err := sip.ParseURI(uri)
	if err != nil {
		return uri
	}
	drop := func(s string) string {
		num, params, ok := strings.Cut(s, ";")
		if !ok {
			return s
		}
		keep := []string{num}
		for p := range strings.SplitSeq(params, ";") {
			n, _, _ := strings.Cut(p, "=")
			found := false
			for _, x := range names {
				if strings.EqualFold(n, x) {
					found = true
				}
			}
			if !found {
				keep = append(keep, p)
			}
		}
		return strings.Join(keep, ";")
	}
	if u.Scheme == "tel" {
		u.Opaque = drop(u.Opaque)
		return u.String()
	}
	if v, _ := u.Params.Get("user"); u.IsSIP() && strings.EqualFold(v, "phone") {
		u.User = drop(u.User)
		return u.String()
	}
	return uri
}
