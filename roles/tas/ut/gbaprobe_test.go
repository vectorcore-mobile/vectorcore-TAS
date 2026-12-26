package ut

import (
	"bytes"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var challengeRE = regexp.MustCompile(`^Digest realm="3GPP-bootstrapping@([^"]+)", nonce="([0-9a-f]{32})", algorithm=MD5, qop="auth,auth-int", opaque="[0-9a-f]{32}"$`)

func probeServer() (*Server, *bytes.Buffer) {
	x, _ := server(true)
	s := *x.set.Load()
	s.GBAProbe = true
	x.Apply(s)
	var log bytes.Buffer
	x.log = slog.New(slog.NewTextHandler(&log, nil))
	return x, &log
}

// xcap.gba_probe (TS 24.109 §5.2.4): the iPhone's captured requests, changes
// among them, get the challenge with the name they called, and change nothing.
func TestGBAProbeCapture(t *testing.T) {
	x, log := probeServer()
	nonces := map[string]bool{}
	rs := capturedRequests(t, "xcap-iphone-03.pcap")
	if len(rs) == 0 {
		t.Fatal("no requests in the capture")
	}
	for _, r := range rs {
		w := do(x, r)
		m := challengeRE.FindStringSubmatch(strings.Join(w.Header()["WWW-Authenticate"], "|"))
		if w.Code != http.StatusUnauthorized || m == nil || m[1] != r.Host || w.Body.Len() != 0 {
			t.Fatalf("%s: %d %v", r.Method, w.Code, w.Header())
		}
		nonces[m[2]] = true
	}
	if len(nonces) != len(rs) {
		t.Errorf("%d nonces for %d requests", len(nonces), len(rs))
	}
	if n := x.Counters.Changes.Load(); n != 0 {
		t.Errorf("%d changes", n)
	}
	if !strings.Contains(log.String(), "gba probe: challenge") || !strings.Contains(log.String(), "user_agent=3gpp-gba") {
		t.Errorf("log: %s", log.String())
	}
}

func TestGBAProbeOther(t *testing.T) {
	x, log := probeServer()

	// The BSF names of TS 23.003 §16.2, also from an address outside the ranges.
	for _, host := range []string{"bsf.mnc001.mcc001.pub.3gppnetwork.org", "BSF.ims.mnc001.mcc001.pub.3gppnetwork.org:80"} {
		log.Reset()
		r := req("GET", "/", "")
		r.Host, r.RemoteAddr = host, "203.0.113.9:4000"
		r.Header.Set("Authorization", `Digest username="001010000000001@ims.mnc001.mcc001.3gppnetwork.org"`)
		w := do(x, r)
		if w.Code != http.StatusNotFound || w.Header()["WWW-Authenticate"] != nil {
			t.Errorf("%s: %d %v", host, w.Code, w.Header())
		}
		if l := log.String(); !strings.Contains(l, "the phone asks the BSF") || !strings.Contains(l, "001010000000001@ims") {
			t.Errorf("%s: log %s", host, l)
		}
	}

	r := req("GET", base, "")
	r.RemoteAddr = "203.0.113.9:4000"
	if w := do(x, r); w.Code != http.StatusForbidden {
		t.Errorf("source outside the ranges: %d", w.Code)
	}
	for _, host := range []string{"", "192.0.2.1", "192.0.2.1:80", "[2001:db8::1]:80", `a"b`} {
		r := req("GET", base, "")
		r.Host = host
		if w := do(x, r); w.Code != http.StatusBadRequest || w.Header()["WWW-Authenticate"] != nil {
			t.Errorf("host %q: %d", host, w.Code)
		}
	}
	// Off again: served as before.
	s := *x.set.Load()
	s.GBAProbe = false
	x.Apply(s)
	if w := do(x, req("GET", base, "")); w.Code != http.StatusOK {
		t.Errorf("off: %d", w.Code)
	}
}
