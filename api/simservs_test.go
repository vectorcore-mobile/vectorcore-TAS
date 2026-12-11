package api

import (
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/roles/tas"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/store"
)

const doc = `<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><communication-diversion active="true"/></simservs>`

func TestSimservsRoutes(t *testing.T) {
	set := tas.Settings{MMTel: &tas.MMTelSettings{HomeDomain: "ims.example.net",
		CDIV: cdiv.Settings{MaxDiversions: 5, NoReplyTimer: 20 * time.Second}}}
	core := tas.New(set, nil, slog.New(slog.DiscardHandler))
	st, err := store.Open(filepath.Join(t.TempDir(), "tas.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	core.UseStore(st)
	p := TAS{Version: "test", Core: core}
	h, _ := mgmt.New(mgmt.Options{Title: "t", Version: "1", Metrics: p.Metrics, Register: p.Register})
	do := func(method, path, body string, hdr ...string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	user := "/api/v1/simservs/" + url.PathEscape("sip:+15550100@ims.example.net")
	put := func(d string) string { b, _ := json.Marshal(map[string]string{"document": d}); return string(b) }

	if c, _ := do("GET", user, ""); c != 404 {
		t.Errorf("GET before PUT: %d", c)
	}
	if c, b := do("PUT", user, put("<nope/>")); c != 422 {
		t.Errorf("PUT of a bad document: %d %s", c, b)
	}
	if c, b := do("PUT", "/api/v1/simservs/alice", put(doc)); c != 400 {
		t.Errorf("PUT for a non-URI: %d %s", c, b)
	}
	c, b := do("PUT", user, put(doc))
	var got SimservsDoc
	if err := json.Unmarshal([]byte(b), &got); c != 200 || err != nil || got.User != "tel:+15550100" || got.ETag == "" {
		t.Fatalf("PUT: %d %s", c, b)
	}
	// The tel form of the same number names the same document.
	if c, b := do("GET", "/api/v1/simservs/"+url.PathEscape("tel:+15550100"), ""); c != 200 || !strings.Contains(b, "communication-diversion") {
		t.Errorf("GET: %d %s", c, b)
	}
	if c, b := do("POST", user+"/try", `{"event":"setup"}`); c != 200 || !strings.Contains(b, `"found":true`) || !strings.Contains(b, "no rule applies") {
		t.Errorf("try: %d %s", c, b)
	}
	if c, b := do("POST", user+"/try", `{"event":"later"}`); c != 422 {
		t.Errorf("try with a bad event: %d %s", c, b)
	}
	if c, _ := do("PUT", user, put(doc), "If-Match", "old"); c != 412 {
		t.Errorf("PUT with a wrong If-Match: %d", c)
	}
	if c, b := do("GET", "/api/v1/simservs", ""); c != 200 || !strings.Contains(b, `"tel:+15550100"`) {
		t.Errorf("list: %d %s", c, b)
	}
	if c, _ := do("DELETE", user, "", "If-Match", got.ETag); c != 204 {
		t.Errorf("DELETE: %d", c)
	}
	if c, _ := do("DELETE", user, ""); c != 404 {
		t.Errorf("DELETE again: %d", c)
	}
	if c, b := do("GET", "/metrics", ""); c != 200 || !strings.Contains(b, "tas_cdiv_diverted_total 0") {
		t.Errorf("metrics: %d", c)
	}
}

func TestSimservsNoStore(t *testing.T) {
	p := TAS{Version: "test"}
	h, _ := mgmt.New(mgmt.Options{Title: "t", Version: "1", Metrics: p.Metrics, Register: p.Register})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/simservs", nil))
	if w.Code != 503 {
		t.Errorf("without a store: %d", w.Code)
	}
}
