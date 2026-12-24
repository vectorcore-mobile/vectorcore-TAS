package sdp

import (
	"slices"
	"strings"
)

// QoS is the "qos" preconditions of a media stream in an offer, with the
// segmented status type (RFC 3312 §4), seen from the offerer.
type QoS struct {
	have          bool     // the offerer's network has reserved both directions
	current       string   // the offerer's a=curr:qos local
	local, remote []string // the rest of its a=des:qos lines: "<strength> <segment> <direction>" split
}

// ParseQoS reads them. ok is false when there are none of this type; end-to-end
// ones ("e2e") are not supported here.
func ParseQoS(m Media) (q QoS, ok bool) {
	for _, l := range m.Lines {
		f := strings.Fields(strings.ToLower(l))
		switch {
		case len(f) == 3 && f[0] == "a=curr:qos" && f[1] == "local" && direction(f[2]):
			q.current, ok = f[2], true
		case len(f) == 4 && f[0] == "a=des:qos" && slices.Contains([]string{"mandatory", "optional", "none"}, f[1]) && direction(f[3]):
			switch f[2] {
			case "local":
				q.local = append(q.local, f[1], f[3])
			case "remote":
				q.remote = append(q.remote, f[1], f[3])
			}
		}
	}
	q.have = q.current == "sendrecv"
	return q, ok
}

func direction(s string) bool { return s == "none" || s == "send" || s == "recv" || s == "sendrecv" }

// Met reports whether the offerer's network has reserved what it needs.
func (q QoS) Met() bool { return q.have }

// Mandatory reports whether the session must not go on before that.
func (q QoS) Mandatory() bool { return slices.Contains(q.local, "mandatory") }

// Answer makes the lines of an answer from a side that needs no reservation of
// its own (RFC 3312 §5.2; table 4: local and remote, send and recv change
// places). Strengths stay as offered. While the offerer's reservation is not
// done it is asked to say when it is (§7, a=conf).
func (q QoS) Answer() []string {
	flip := map[string]string{"send": "recv", "recv": "send"}
	turn := func(d string) string {
		if v := flip[d]; v != "" {
			return v
		}
		return d
	}
	out := []string{"a=curr:qos local sendrecv", "a=curr:qos remote " + turn(q.current)}
	des := func(segment string, l []string) {
		if len(l) == 0 {
			// §5.1.1 — one or two lines per segment.
			l = []string{"none", "sendrecv"}
		}
		for i := 0; i < len(l); i += 2 {
			out = append(out, "a=des:qos "+l[i]+" "+segment+" "+turn(l[i+1]))
		}
	}
	des("local", q.remote)
	des("remote", q.local)
	if !q.have {
		out = append(out, "a=conf:qos remote sendrecv")
	}
	return out
}
