package ut

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"vectorcore-tas/roles/tas/simservs"
)

// meaning is what an element of the simservs document says, for comparing
// what was PUT with what a GET gives back (RFC 4825 §8.3: "might not be
// octet-for-octet equivalent").
func meaning(t *testing.T, el []byte) string {
	t.Helper()
	s := string(el)
	var doc string
	switch {
	case strings.Contains(s, "communication-waiting"), strings.Contains(s, "presentation-restriction"):
		active := "true"
		if strings.Contains(s, `active="false"`) {
			active = "false"
		}
		return "active=" + active
	case strings.Contains(s, "communication-diversion"):
		doc = `<simservs xmlns="` + simservs.NS + `">` + s + `</simservs>`
	default: // a rule
		doc = `<simservs xmlns="` + simservs.NS + `"><communication-diversion><cp:ruleset xmlns:cp="` + simservs.NSCP + `">` + s +
			`</cp:ruleset></communication-diversion></simservs>`
	}
	cd, err := simservs.ParseCDIV([]byte(doc))
	if err != nil || cd == nil {
		t.Fatalf("%v\n%s", err, s)
	}
	out := fmt.Sprintf("active=%v", cd.Active)
	for _, r := range cd.Rules {
		if r.ID == "CFU" {
			out += fmt.Sprintf(" CFU deactivated=%v target=%q", r.HasCondition("rule-deactivated"), r.Forward.Target)
		}
	}
	return out
}

// Every request of the nine iPhone captures (temp/xcap/XCAP-01..09, 99
// requests, anonymised into testdata/pcaps/xcap-iphone-0N.pcap) replayed
// against the XCAP server, the quirk on (CLAUDE.md §7). Each is answered as
// RFC 4825 and TS 24.623 say, and after each capture what the phone last
// PUT reads back with the same meaning.
//
// The captures were taken against a probe, whose answers sometimes
// differed (XCAP-02 frame 86: a rule GET answered with the whole element);
// the phone's next requests followed those answers, so this checks our
// answer to each request, not a conversation.
func TestCaptureReplay(t *testing.T) {
	total, compared := 0, 0
	for n := 1; n <= 9; n++ {
		name := fmt.Sprintf("xcap-iphone-%02d.pcap", n)
		x, _ := server(true)
		// The last PUT of each service, whichever part of it was PUT.
		last := map[string][2]string{}
		for i, r := range capturedRequests(t, name) {
			total++
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			uri := r.RequestURI
			w := do(x, r)
			want := http.StatusOK
			if strings.Contains(uri, "@id=%22%22") {
				// XCAP-02 frames 104, 114: no rule has an empty id (404); one
				// cannot be stored (RFC 4745 §13: id is required) — 409.
				want = map[string]int{"GET": http.StatusNotFound, "PUT": http.StatusConflict}[r.Method]
			}
			if w.Code != want {
				t.Errorf("%s request %d %s %s: %d, want %d\n%s", name, i+1, r.Method, uri, w.Code, want, w.Body)
			}
			if r.Method == http.MethodPut && w.Code == http.StatusOK {
				svc := "communication-diversion"
				for _, v := range []string{"communication-waiting", "presentation-restriction"} {
					if strings.Contains(uri, v) {
						svc = v
					}
				}
				last[svc] = [2]string{uri, string(body)}
			}
		}
		for _, l := range last {
			uri, body := l[0], []byte(l[1])
			compared++
			g := req("GET", uri, "")
			w := do(x, g)
			if w.Code != http.StatusOK {
				t.Errorf("%s GET %s: %d", name, uri, w.Code)
				continue
			}
			if got, want := meaning(t, w.Body.Bytes()), meaning(t, body); got != want {
				t.Errorf("%s %s:\nGET  %s\nPUT  %s", name, uri, got, want)
			}
		}
	}
	if compared < 9 {
		t.Errorf("only %d settings read back", compared)
	}
	if total != 99 {
		t.Errorf("%d requests, want 99", total)
	}
}
