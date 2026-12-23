package ut

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/xcap"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

// capturedRequests reads the HTTP requests of a capture written by
// tools/anonymize_pcap.py with "http" (raw IPv4, one message per packet).
func capturedRequests(t *testing.T, name string) (out []*http.Request) {
	t.Helper()
	b, err := os.ReadFile("../../../testdata/pcaps/" + name)
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	for b = b[24:]; len(b) >= 16; {
		n := int(le.Uint32(b[8:]))
		ip := b[16 : 16+n]
		b = b[16+n:]
		if ip[9] != 6 {
			continue
		}
		data := ip[20+20:]
		if bytes.HasPrefix(data, []byte("HTTP/")) {
			continue // an answer
		}
		r, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(data)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		src, _ := netip.AddrFromSlice(ip[12:16])
		r.RemoteAddr = netip.AddrPortFrom(src, binary.BigEndian.Uint16(ip[20:22])).String()
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		out = append(out, r)
	}
	return out
}

func server(quirk bool) (*Server, *store.MemoryHSS) {
	f := store.NewMemoryHSS()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ops := &Ops{Store: store.New(f, true, log)}
	return NewServer(ops, Settings{Root: "/", Allowed: []netip.Prefix{netip.MustParsePrefix("198.18.8.0/24")},
		MaxBody: 1 << 16, DocumentTypeForElements: quirk, NameInXUI: quirk, AnswerTimeout: time.Second}, log), f
}

func do(x *Server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	if r.RequestURI != "" {
		r.URL.Path, r.URL.RawPath = "", ""
		u, _ := r.URL.Parse(r.RequestURI)
		r.URL = u
	}
	x.ServeHTTP(w, r)
	return w
}

// Quirk xcap.quirks.document_type_for_elements (roles/tas/quirks): the
// iPhone's element PUTs carry the document's type
// (testdata/pcaps/xcap-iphone-03.pcap). On: every request of the capture
// succeeds, and the forward it set is stored. Off: its PUTs get 415
// (RFC 4825 §8.2.2).
func TestCaptureDocumentTypeForElements(t *testing.T) {
	const user = "sip:+00004039862@ims.mnc001.mcc001.3gppnetwork.org"
	for _, quirk := range []bool{true, false} {
		x, f := server(quirk)
		puts := 0
		for i, r := range capturedRequests(t, "xcap-iphone-03.pcap") {
			w := do(x, r)
			want := http.StatusOK
			if r.Method == http.MethodPut {
				puts++
				if !quirk {
					want = http.StatusUnsupportedMediaType
				}
			}
			if w.Code != want {
				t.Errorf("quirk %v, request %d %s %s: %d %s", quirk, i+1, r.Method, r.RequestURI, w.Code, w.Body)
			}
			if w.Code == http.StatusOK && w.Header().Get("ETag") == "" {
				t.Errorf("request %d: no ETag (RFC 4825 §8.5)", i+1)
			}
		}
		if puts != 6 {
			t.Errorf("%d PUTs in the capture", puts)
		}
		f.Mu.Lock()
		stored := string(f.Data[user].ServiceData)
		f.Mu.Unlock()
		if quirk && (!strings.Contains(stored, "<ss:target") || !strings.Contains(stored, "phone-context")) {
			t.Errorf("stored:\n%s", stored)
		}
		if !quirk && stored != "" {
			t.Errorf("stored without the quirk:\n%s", stored)
		}
	}
}

// Quirk xcap.quirks.name_in_xui (roles/tas/quirks): the iPhone's request with
// the user's name in the XUI (testdata/pcaps/xcap-iphone-10.pcap). On: it is
// answered; an X-3GPP-Intended-Identity of another user is refused. Off: 404.
func TestCaptureNameInXUI(t *testing.T) {
	for _, quirk := range []bool{true, false} {
		x, _ := server(quirk)
		rs := capturedRequests(t, "xcap-iphone-10.pcap")
		if len(rs) != 1 || !strings.Contains(rs[0].RequestURI, "%20%3Csip:") || !strings.Contains(rs[0].Header.Get(IntendedIdentity), `" <sip:`) {
			t.Fatalf("%d requests in the capture", len(rs))
		}
		want := http.StatusOK
		if !quirk {
			want = http.StatusNotFound
		}
		if w := do(x, rs[0]); w.Code != want {
			t.Errorf("quirk %v: %d %s", quirk, w.Code, w.Body)
		}
		if !quirk {
			continue
		}
		other := capturedRequests(t, "xcap-iphone-10.pcap")[0]
		other.Header.Set(IntendedIdentity, `""Test Phone" <sip:+15550100999@ims.mnc001.mcc001.3gppnetwork.org>"`)
		if w := do(x, other); w.Code != http.StatusConflict {
			t.Errorf("another user's identity: %d", w.Code)
		}
	}
}

func req(method, uri, body string) *http.Request {
	r := httptest.NewRequest(method, uri, strings.NewReader(body))
	r.RemoteAddr = "198.18.8.16:49155"
	return r
}

const base = "/simservs.ngn.etsi.org/users/" + impu + "/simservs.xml"

func TestHTTPAnswers(t *testing.T) {
	x, _ := server(false)
	cwURI := base + "/~~/simservs/ss:communication-waiting?" + query
	ruleURI := base + "/~~/simservs/ss:communication-diversion/cp:ruleset/cp:rule%5B@id=%22CFU%22%5D?" + query

	w := do(x, req("GET", base, ""))
	if w.Code != 200 || w.Header().Get("Content-Type") != simservs.MIMEType || w.Header().Get("ETag") != `"none"` {
		t.Errorf("document: %d %v", w.Code, w.Header())
	}
	r := req("GET", base, "")
	r.Header.Set("If-None-Match", `"none"`)
	if w := do(x, r); w.Code != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", w.Code)
	}
	if w := do(x, req("GET", ruleURI, "")); w.Code != 200 || w.Header().Get("Content-Type") != TypeElement {
		t.Errorf("rule: %d %v", w.Code, w.Header())
	}

	put := func(uri, body, ctype, ifMatch string) *httptest.ResponseRecorder {
		r := req("PUT", uri, body)
		r.Header.Set("Content-Type", ctype)
		if ifMatch != "" {
			r.Header.Set("If-Match", ifMatch)
		}
		return do(x, r)
	}
	if w := put(cwURI, cwOff, simservs.MIMEType, ""); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("document type without the quirk: %d", w.Code)
	}
	if w := put(cwURI, cwOff, TypeElement, `"7", "none"`); w.Code != 200 || w.Header().Get("ETag") != `"0"` {
		t.Errorf("CW: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := put(cwURI, cwOff, TypeElement, `"none"`); w.Code != http.StatusPreconditionFailed {
		t.Errorf("stale If-Match: %d", w.Code)
	}
	if w := put(cwURI, cwOff, TypeElement+"; charset=utf-8", `W/"0"`); w.Code != http.StatusPreconditionFailed {
		t.Errorf("weak If-Match: %d", w.Code)
	}
	w = put(ruleURI, `<cp:rule xmlns:cp="urn:ietf:params:xml:ns:common-policy" id="X"/>`, TypeElement, "")
	if w.Code != http.StatusConflict || w.Header().Get("Content-Type") != xcap.ErrorType || !strings.Contains(w.Body.String(), "<cannot-insert") {
		t.Errorf("cannot-insert: %d %s", w.Code, w.Body)
	}
	if w := do(x, req("DELETE", cwURI, "")); w.Code != http.StatusConflict {
		t.Errorf("DELETE of a service (TS 24.623 §6.2): %d", w.Code)
	}
	if w := do(x, req("DELETE", base, "")); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET" {
		t.Errorf("DELETE document: %d %v", w.Code, w.Header())
	}
	if w := put(base+"/~~/simservs/namespace::*", "", TypeElement, ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("namespace PUT: %d", w.Code)
	}
	if w := put(base+"/~~/simservs/x[", "<x/>", TypeElement, ""); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "<no-parent") {
		t.Errorf("bad selector PUT (RFC 4825 §8.2.1): %d %s", w.Code, w.Body)
	}
	if w := put(cwURI, strings.Repeat(" ", 1<<17), TypeElement, ""); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("large body: %d", w.Code)
	}
	for uri, want := range map[string]int{
		base + "/~~/simservs/x[":                              404, // RFC 4825 §8.3: invalid
		base + "/~~/simservs/ss:x?" + query:                   404,
		"/other.auid/users/" + impu + "/simservs.xml":         404,
		"/simservs.ngn.etsi.org/users/" + impu + "/other.xml": 404,
		"/simservs.ngn.etsi.org/global/index":                 404,
		"/simservs.ngn.etsi.org/users/bob/simservs.xml":       404,
		"/": 404,
	} {
		if w := do(x, req("GET", uri, "")); w.Code != want {
			t.Errorf("GET %s: %d, want %d", uri, w.Code, want)
		}
	}
	if w := do(x, req("POST", base, "")); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") == "" {
		t.Errorf("POST: %d", w.Code)
	}

	// Decision 4: other sources 403. TS 24.623 §6.2: another user's identity 409.
	r = req("GET", base, "")
	r.RemoteAddr = "192.0.2.1:5000"
	if w := do(x, r); w.Code != http.StatusForbidden {
		t.Errorf("source: %d", w.Code)
	}
	r = req("GET", base, "")
	r.Header.Set(IntendedIdentity, `"sip:+15550999@ims.example.net"`)
	if w := do(x, r); w.Code != http.StatusConflict {
		t.Errorf("another identity: %d", w.Code)
	}
	r = req("GET", base, "")
	r.Header.Set(IntendedIdentity, `"tel:+15550100"`) // the same user, tel form
	if w := do(x, r); w.Code != 200 {
		t.Errorf("same identity: %d", w.Code)
	}

	c := &x.Counters
	if c.Requests.Load() == 0 || c.Forbidden.Load() != 1 || c.Changes.Load() != 1 || c.Precondition.Load() != 2 ||
		c.NotFound.Load() != 7 || c.Unsupported.Load() < 4 || c.Conflicts.Load() != 4 {
		t.Errorf("counters: req %d forb %d chg %d pre %d nf %d unsup %d conf %d", c.Requests.Load(), c.Forbidden.Load(),
			c.Changes.Load(), c.Precondition.Load(), c.NotFound.Load(), c.Unsupported.Load(), c.Conflicts.Load())
	}
}

func TestHSSDown(t *testing.T) {
	x, f := server(false)
	f.Mu.Lock()
	f.Down = true
	f.Mu.Unlock()
	if w := do(x, req("GET", base, "")); w.Code != http.StatusServiceUnavailable {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
