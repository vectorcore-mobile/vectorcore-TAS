package tas

import (
	"strings"

	"vectorcore-tas/internal/sip"
)

// retarget records in History-Info that this AS changed the Request-URI of m
// to target on its own authority (RFC 7044 §7, §9.1, §9.2, §10.3, §10.4), as
// TS 24.229 §5.7.1.22 item 2 asks for a service access number. m.RequestURI
// is still the received one; the caller sets the new one.
//
// OPEN: RFC 7044 §9.1, §9.2 — a tel URI "SHOULD be transformed into a SIP URI"
// (RFC 3261 §19.1.6) in hi-targeted-to-uri; that needs the host to use, which
// no setting gives yet. Tel URIs are written as they are.
// OPEN: RFC 7044 §10.1 — privacy of hi-entries (Privacy: history) is not
// applied yet.
// OPEN: RFC 7044 gives no procedure for a received History-Info that cannot be
// read (bad syntax, last entry without an index). Such a request is left
// without new entries (retarget returns false) rather than given a wrong tree.
func retarget(m *sip.Message, target string) bool {
	entries, err := m.List("History-Info")
	if err != nil {
		return false
	}
	parent := ""
	if n := len(entries); n > 0 {
		last, err := sip.ParseNameAddr(entries[n-1])
		if err != nil {
			return false
		}
		idx, ok := last.Params.Get("index")
		if !ok || !validIndex(idx) {
			return false
		}
		if sameURI(last.URI, m.RequestURI) {
			parent = idx
		} else {
			// §10.3 rule 6 — a gap: an index of 0 stands for the missing entry,
			// which §9.1 adds on behalf of the previous hop.
			parent = idx + ".0"
			m.Add("History-Info", "<"+m.RequestURI+">;index="+parent)
		}
	}
	if parent == "" {
		// §9.1, §10.3 — the first entry, added on behalf of the previous hop,
		// has index 1 and no "rc", "mp" or "np".
		parent = "1"
		m.Add("History-Info", "<"+m.RequestURI+">;index="+parent)
	}
	// §9.2, §10.3 rule 2 — the new target gets one more level; §10.4 — "mp" with
	// the parent's index: a mapping done "on its own authority" (RFC 8119 §3.2
	// shows the same form for a service number translation).
	m.Add("History-Info", "<"+target+">;index="+parent+".1;mp="+parent)
	return true
}

// validIndex checks an hi-index: digits separated by dots (RFC 7044 §5).
func validIndex(v string) bool {
	for p := range strings.SplitSeq(v, ".") {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return false
		}
	}
	return true
}

// sameURI compares two URIs, headers and all (RFC 3261 §19.1.4), and falls
// back to the text for URIs the parser does not read.
func sameURI(a, b string) bool {
	if sip.EqualURIs(a, b) {
		return true
	}
	return strings.EqualFold(a, b)
}
