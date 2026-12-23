package api

import (
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/roles/tas/conference"
)

func TestConferenceRoutes(t *testing.T) {
	factory, err := sip.ParseURI("sip:mmtel@conf-factory.ims.example.net")
	if err != nil {
		t.Fatal(err)
	}
	on, err := conference.New(conference.Settings{Factory: factory, Addr: netip.MustParseAddrPort("127.0.0.1:5060"),
		Media: mixer.Config{Address: netip.MustParseAddr("127.0.0.1"), PortMin: 20000, PortMax: 20099,
			JitterDelay: 60 * time.Millisecond, JitterMax: 200 * time.Millisecond, RTPTimeout: time.Second},
		MaxParties: 6, EndWithCreator: true, SessionExpires: 30 * time.Minute, RingTime: time.Minute}, nil, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		service      *conference.Service
		method, path string
		code         int
		body         string
	}{
		{nil, "GET", "/api/v1/conferences", 200, `"conferences":[]`},
		{nil, "GET", "/api/v1/conferences", 200, `"enabled":false`},
		{nil, "DELETE", "/api/v1/conferences/conf-x", 503, "conferences are off"},
		{on, "GET", "/api/v1/conferences", 200, `"max_parties":6`},
		{on, "GET", "/api/v1/status", 200, `"conference":{"enabled":true,"active":0`},
		{on, "DELETE", "/api/v1/conferences/conf-x", 404, "no such conference"},
		{on, "GET", "/metrics", 200, "tas_conferences 0"},
		{on, "GET", "/metrics", 200, "tas_conference_parties_joined_total 0"},
	} {
		p := TAS{Version: "test", Conferences: c.service}
		h, _ := mgmt.New(mgmt.Options{Title: "t", Version: "1", Metrics: p.Metrics, Register: p.Register})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.body) {
			t.Errorf("%s %s: %d %q", c.method, c.path, w.Code, w.Body)
		}
	}
}

func TestConferenceInfo(t *testing.T) {
	at := time.Unix(1, 0)
	got := conferenceInfo(conference.Info{ID: "conf-a", Created: at, Parties: []conference.Party{
		{URI: "sip:a@example.net", Status: "connected", Creator: true, Audio: mixer.Stats{Codec: "G722", Received: 1, Sent: 2,
			Refused: 3, Late: 4, Lost: 5, Jitter: 6 * time.Millisecond}}, {URI: "tel:+15550100", Status: "dialing-out"}}})
	want := ConferenceInfo{ID: "conf-a", Created: at, Parties: []ConferenceParty{
		{URI: "sip:a@example.net", Status: "connected", Creator: true, Audio: ConferenceAudio{Codec: "G722", Received: 1, Sent: 2,
			Refused: 3, Late: 4, Lost: 5, JitterMS: 6}}, {URI: "tel:+15550100", Status: "dialing-out"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}
