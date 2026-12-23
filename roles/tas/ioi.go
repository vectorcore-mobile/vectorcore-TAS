package tas

import (
	"slices"
	"strings"

	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/sip"
)

// Inter operator identifiers (TS 24.229 §4.5.4) of an AS acting as a SIP proxy
// (TS 24.229 §5.7.4). Our value is ims.ioi (operator decision 2026-12-10: the
// home domain); with none, none is added.
//
// ref: vectorcore-IMS roles/scscf/ioi.go (the same value format and helpers).

// ioiType3 writes a type 3 IOI (TS 24.229 §7.2A.5.2.1): the "Type 3" prefix
// followed by the value, as a quoted string.
//
// OPEN: §7.2A.5.2.1 says the prefix (table 7.2A.5A, exactly "Type 3") is
// "followed by the IOI value" and shows no separator, so none is written (as
// in vectorcore-IMS). Not yet checked against another network's messages.
func ioiType3(v string) string { return `"Type 3` + v + `"` }

// requestIOI is §5.7.4 for a request: "store the value of the orig-ioi ...
// remove the orig-ioi header field parameter from the forwarded request and
// insert a type 3 orig-ioi ... shall not include the type 3 term-ioi". It
// returns the stored "orig-ioi" and "icid-value". A request without a
// P-Charging-Vector gets none: it would have no "icid-value" (RFC 7315 §5.6).
func requestIOI(m *sip.Message, ours string) (orig, icid string) {
	pcv := m.Get("P-Charging-Vector")
	if pcv == "" {
		return "", ""
	}
	orig, icid = pcvParam(pcv, "orig-ioi"), pcvParam(pcv, "icid-value")
	v := withoutParams(pcv, "orig-ioi", "term-ioi")
	if ours != "" && v != "" {
		v += ";orig-ioi=" + ioiType3(ours)
	}
	setPCV(m, v)
	return orig, icid
}

// responseIOI is §5.7.4 for the responses: "remove any received orig-ioi and
// term-ioi header field parameters, and insert a P-Charging-Vector header field
// containing the previously stored orig-ioi ... and a type 3 term-ioi".
func responseIOI(d proxy.Decision, orig, icid, ours string) proxy.Decision {
	if ours == "" {
		return d
	}
	then := d.OnResponse
	d.OnResponse = func(r *sip.Message, local bool) {
		if then != nil {
			then(r, local)
		}
		setResponseIOI(r, orig, icid, ours)
	}
	return d
}

// setResponseIOI is the change responseIOI makes, for one response.
func setResponseIOI(r *sip.Message, orig, icid, ours string) {
	pcv := r.Get("P-Charging-Vector")
	switch {
	case pcv == "" && icid == "":
		return // RFC 7315 §5.6: no icid-value to send
	case pcv == "":
		pcv = "icid-value=" + icid
	}
	v := withoutParams(pcv, "orig-ioi", "term-ioi")
	if v == "" {
		return
	}
	if orig != "" {
		v += ";orig-ioi=" + orig
	}
	r.Set("P-Charging-Vector", v+";term-ioi="+ioiType3(ours))
}

// setPCV sets a P-Charging-Vector, or removes it when nothing is left.
func setPCV(m *sip.Message, v string) {
	if v == "" {
		m.Del("P-Charging-Vector")
		return
	}
	m.Set("P-Charging-Vector", v)
}

// pcvParam returns a parameter of a P-Charging-Vector value, or "".
func pcvParam(v, name string) string {
	for p := range strings.SplitSeq(v, ";") {
		n, val, _ := strings.Cut(strings.TrimSpace(p), "=")
		if strings.EqualFold(strings.TrimSpace(n), name) {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

// withoutParams removes parameters from a header field value.
func withoutParams(v string, names ...string) string {
	if v == "" {
		return ""
	}
	var keep []string
	for p := range strings.SplitSeq(v, ";") {
		n, _, _ := strings.Cut(strings.TrimSpace(p), "=")
		if !slices.ContainsFunc(names, func(x string) bool { return strings.EqualFold(x, strings.TrimSpace(n)) }) {
			keep = append(keep, strings.TrimSpace(p))
		}
	}
	return strings.Join(keep, ";")
}
