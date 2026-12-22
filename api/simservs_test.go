package api

import (
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/roles/tas"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/store"
)

// doc starts with an XML declaration, as the web UI's empty form does.
const doc = `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><communication-diversion active="true"/></simservs>`

func TestSimservsRoutes(t *testing.T) {
	set := tas.Settings{MMTel: &tas.MMTelSettings{HomeDomain: "ims.example.net",
		Sh:   tas.ShSettings{AnswerTimeout: 5 * time.Second, CallTimeout: 2 * time.Second},
		CDIV: cdiv.Settings{MaxDiversions: 5, NoReplyTimer: 20 * time.Second, AuthorizedWhenAbsent: true}}}
	core := tas.New(set, nil, slog.New(slog.DiscardHandler))
	hss := store.NewMemoryHSS()
	st := store.New(hss, true, slog.New(slog.DiscardHandler))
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
	if got.ETag != "0" || !got.Operator.Present || !got.Operator.Authorized {
		t.Errorf("PUT: new data has Sequence Number 0 and the TAS's operator part: %s", b)
	}
	// The HSS holds an MMTelServices document under the identity given.
	if r, ok := hss.Data["sip:+15550100@ims.example.net"]; !ok || !strings.Contains(string(r.ServiceData), "MMTelServices") {
		t.Errorf("HSS data: %+v", hss.Data)
	}
	st.Wait()
	// The tel form of the same number names the same held copy.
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
	// No list of users: Sh cannot list them (decision 3).
	if c, _ := do("GET", "/api/v1/simservs", ""); c != 404 && c != 405 {
		t.Errorf("list: %d", c)
	}
	if c, _ := do("DELETE", user, "", "If-Match", got.ETag); c != 204 {
		t.Errorf("DELETE: %d", c)
	}
	if c, _ := do("DELETE", user, ""); c != 404 {
		t.Errorf("DELETE again: %d", c)
	}
	// Communication waiting is kept (m2.2-xcap decision 3); a service the TAS does not store (hold) is refused.
	cw := `<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap"><communication-waiting active="true"/></simservs>`
	c, b = do("PUT", user, put(cw))
	if err := json.Unmarshal([]byte(b), &got); c != 200 || err != nil || !strings.Contains(got.Document, "communication-waiting") {
		t.Errorf("PUT of communication-waiting: %d %s", c, b)
	}
	if got.CWNotifyCaller != nil {
		t.Errorf("no operator option in the HSS, got %v", *got.CWNotifyCaller)
	}
	cb := `<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap"><communication-hold active="true"/></simservs>`
	if c, b := do("PUT", user, put(cb)); c != 422 {
		t.Errorf("PUT of hold: %d %s", c, b)
	}
	if c, b := do("GET", "/metrics", ""); c != 200 || !strings.Contains(b, "tas_cdiv_diverted_total 0") {
		t.Errorf("metrics: %d", c)
	}
}

func TestSimservsNoStore(t *testing.T) {
	p := TAS{Version: "test"}
	h, _ := mgmt.New(mgmt.Options{Title: "t", Version: "1", Metrics: p.Metrics, Register: p.Register})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/simservs/"+url.PathEscape("tel:+15550100"), nil))
	if w.Code != 503 {
		t.Errorf("without a store: %d", w.Code)
	}
}

// Barring: PUT, the operator parts in GET, and the trial.
func TestBarringRoutes(t *testing.T) {
	set := tas.Settings{MMTel: &tas.MMTelSettings{HomeDomain: "ims.example.net",
		Sh:      tas.ShSettings{AnswerTimeout: 5 * time.Second, CallTimeout: 2 * time.Second},
		Barring: tas.BarringSettings{AuthorizedWhenAbsent: true, Home: tas.Home{CountryCode: "1"}}}}
	log := slog.New(slog.DiscardHandler)
	core := tas.New(set, nil, log)
	core.UseStore(store.New(store.NewMemoryHSS(), true, log))
	p := TAS{Version: "test", Core: core}
	h, _ := mgmt.New(mgmt.Options{Title: "t", Version: "1", Metrics: p.Metrics, Register: p.Register})
	do := func(method, path string, body any) (int, string) {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, strings.NewReader(string(b)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	user := "/api/v1/simservs/" + url.PathEscape("tel:+15550100")
	c, b := do("PUT", user, map[string]string{"document": `<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">` +
		`<outgoing-communication-barring active="true"><cp:ruleset><cp:rule id="BOIC"><cp:conditions><international/></cp:conditions>` +
		`<cp:actions><allow>false</allow></cp:actions></cp:rule></cp:ruleset></outgoing-communication-barring></simservs>`})
	var d SimservsDoc
	if err := json.Unmarshal([]byte(b), &d); c != 200 || err != nil || !strings.Contains(d.Document, "BOIC") || !d.Barring.Outgoing.Authorized {
		t.Fatalf("PUT: %d %s", c, b)
	}
	for _, x := range []struct {
		body BarringTry
		code int
		want string
	}{
		{BarringTry{Direction: "outgoing", Party: "+442079460000"}, 200, `"code":603`},
		{BarringTry{Direction: "outgoing", Party: "+15550111"}, 200, `"barred":false`},
		{BarringTry{Direction: "incoming", Party: "tel:+15550111"}, 200, `"barred":false`},
		{BarringTry{Direction: "outgoing"}, 400, ""},
		{BarringTry{Direction: "incoming", Party: "bob"}, 400, ""},
		{BarringTry{Direction: "sideways"}, 422, ""},
	} {
		if c, b := do("POST", user+"/try-barring", x.body); c != x.code || !strings.Contains(b, x.want) {
			t.Errorf("%+v: %d %s", x.body, c, b)
		}
	}
}
