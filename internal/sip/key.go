package sip

import "strings"

// UserKey returns one form for all ways to write a public user identity, for
// finding what belongs to it, or false for a value that is not a SIP, SIPS or tel URI.
//
//   - A global telephone number, as a tel URI (RFC 3966) or as a SIP URI whose
//     user part is "+" and digits, gives "tel:+<digits>" (visual separators
//     removed, RFC 3966 §5.1.1).
//   - Any other SIP URI gives "sip:<user>@<host>" (host in lower case, no
//     port, parameters or headers); a local tel URI gives
//     "tel:<number>;phone-context=<context>".
func UserKey(uri string) (string, bool) {
	uri = strings.TrimSpace(uri)
	scheme, rest, ok := strings.Cut(uri, ":")
	if !ok {
		return "", false
	}
	switch strings.ToLower(scheme) {
	case "tel":
		num, params, _ := strings.Cut(rest, ";")
		num = strings.Map(func(r rune) rune {
			if strings.ContainsRune("-.()", r) {
				return -1
			}
			return r
		}, num)
		if num == "" {
			return "", false
		}
		if globalNumber(num) {
			return "tel:" + num, true
		}
		for p := range strings.SplitSeq(params, ";") {
			if n, v, _ := strings.Cut(p, "="); strings.EqualFold(n, "phone-context") {
				return "tel:" + num + ";phone-context=" + strings.ToLower(v), true
			}
		}
		return "", false // RFC 3966 §5.1.5: a local number needs a phone-context
	case "sip", "sips":
		user, host, ok := strings.Cut(rest, "@")
		if !ok || user == "" {
			return "", false
		}
		if u, _, _ := strings.Cut(user, ";"); globalNumber(u) {
			return "tel:" + u, true
		}
		host, _, _ = strings.Cut(host, ";")
		host, _, _ = strings.Cut(host, "?")
		if h, _, ok := strings.Cut(host, ":"); ok && !strings.HasPrefix(host, "[") {
			host = h
		}
		if host == "" {
			return "", false
		}
		return "sip:" + user + "@" + strings.ToLower(host), true
	}
	return "", false
}

// globalNumber: "+" followed by digits only.
func globalNumber(s string) bool {
	return len(s) > 1 && s[0] == '+' && strings.Trim(s[1:], "0123456789") == ""
}
