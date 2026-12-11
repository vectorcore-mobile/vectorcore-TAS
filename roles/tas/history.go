package tas

import (
	"strings"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/store"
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

// divertHistory records a diversion in History-Info: TS 24.604 §4.5.2.6.2.2 b)
// and §4.5.2.6.2.3 b), with RFC 7044 indexing (§10.3) as in retarget.
// m.RequestURI is still the received one, the served user's; ruri is the new
// Request-URI with its cause-param. edit changes the URI of the entry for the
// served user (Reason, Privacy, GRUU); it gets the URI and returns the new one.
//
// It returns false, and changes nothing, when the received History-Info cannot
// be read (see retarget).
func divertHistory(m *sip.Message, servedKey, ruri string, edit func(string) string) bool {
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
		if k, ok := store.Key(last.URI); ok && k == servedKey {
			// §4.5.2.6.2.3 — the last entry is the served user: it may be
			// changed (b) 1)) and one entry is added.
			last.URI = edit(last.URI)
			entries[n-1] = last.String()
			parent = idx
		} else {
			// §4.5.2.6.2.2 — "the last history-info entry contains no
			// hi-targeted-to-uri element for the served user": an entry for
			// the served user, under the RFC 7044 §10.3 gap rule (index 0).
			parent = idx + ".0"
			entries = append(entries, "<"+edit(servedURI(m.RequestURI))+">;index="+parent)
		}
	} else {
		// §4.5.2.6.2.2 — no History-Info: the served user's entry, index 1.
		parent = "1"
		entries = append(entries, "<"+edit(servedURI(m.RequestURI))+">;index="+parent)
	}
	// b) 2) — "The second entry includes the new Request URI ... Add a
	// hi-target-param "mp" set to value of the hi-index in the hi-entry with an
	// hi-targeted-to-uri that reflects the Request-URI that was retargeted".
	entries = append(entries, "<"+ruri+">;index="+parent+".1;mp="+parent)
	m.SetList("History-Info", entries)
	return true
}

// servedURI is the served user's new entry: TS 24.604 §4.5.2.6.2.2 b) 1)
// "The "rn" and "npdi" tel URI parameters defined by IETF RFC 4694 [30] should
// be removed from the hi-targeted-to-uri of the served user".
func servedURI(ruri string) string { return cdiv.WithoutTelParams(ruri, "rn", "npdi") }
