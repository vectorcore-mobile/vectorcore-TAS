package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"vectorcore-tas/internal/mgmt"
)

func TestTASRoutes(t *testing.T) {
	p := TAS{Version: "test"}
	h, _ := mgmt.New(mgmt.Options{Title: "t", Version: "1", Metrics: p.Metrics, Register: p.Register})
	for _, c := range []struct {
		path string
		code int
		body string
	}{
		{"/api/v1/health", 200, `"ok"`},
		{"/api/v1/status", 200, `"role":"tas"`},
		{"/api/v1/logs", 200, "[]"},
		{"/api/v1/settings", 503, ""},
		{"/metrics", 200, "tas_requests_total 0"},
		{"/metrics", 200, "tas_numbering_translated_total 0"},
		{"/metrics", 200, `tas_build_info{version="test"} 1`},
		{"/", 404, ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", c.path, nil))
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.body) {
			t.Errorf("%s: %d %q", c.path, w.Code, w.Body)
		}
	}
}
