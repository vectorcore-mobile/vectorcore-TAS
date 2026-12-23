package api

import (
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/b2bua"
	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/internal/ro"
	"vectorcore-tas/roles/tas"
)

func TestChargingRoutes(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	set := tas.Settings{Addr: netip.MustParseAddrPort("127.0.0.1:5060")}
	off, on := tas.New(set, nil, log), tas.New(set, nil, log)
	c, err := ro.New(ro.Config{OriginHost: "tas.example.net", OriginRealm: "example.net", DestinationRealm: "example.net",
		RequestTime: time.Minute, RenewBefore: 10 * time.Second, Tx: time.Second, RequestTimeout: time.Second}, log)
	if err != nil {
		t.Fatal(err)
	}
	on.UseCharging(c, &tas.ChargingSettings{})
	for _, c := range []struct {
		core       *tas.TAS
		path, body string
		absent     string
	}{
		{nil, "/api/v1/charging", `"calls":[]`, `"enabled":true`},
		{off, "/api/v1/charging", `"enabled":false`, ""},
		{on, "/api/v1/charging", `"enabled":true`, ""},
		{off, "/api/v1/status", `"charging":{"enabled":false`, ""},
		{on, "/api/v1/status", `"charging":{"enabled":true,"active":0`, "last_answer"},
		{off, "/metrics", "tas_requests_total", "tas_charging"},
		{on, "/metrics", "tas_charging_calls_total 0", "last_answer"},
	} {
		p := TAS{Version: "test", Core: c.core}
		h, _ := mgmt.New(mgmt.Options{Title: "t", Version: "1", Metrics: p.Metrics, Register: p.Register})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", c.path, nil))
		if b := w.Body.String(); w.Code != 200 || !strings.Contains(b, c.body) || c.absent != "" && strings.Contains(b, c.absent) {
			t.Errorf("%s: %d %q", c.path, w.Code, w.Body)
		}
	}
}

func TestChargedCall(t *testing.T) {
	at := time.Unix(1, 0)
	got := chargedCall(tas.ChargedCall{Info: b2bua.Info{ID: "a", Started: at, CallID: "x"}, Payer: "sip:+15550100001@example.net",
		Forwarding: true, Target: "tel:+15550100002", Session: "s;1", Allowance: ro.Allowance{Seconds: 60, Final: true}, Controlled: true})
	want := ChargedCall{ID: "a", Payer: "sip:+15550100001@example.net", Forwarding: true, To: "tel:+15550100002", Started: at,
		Controlled: true, Granted: 60, Final: true, Session: "s;1", CallID: "x"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}
