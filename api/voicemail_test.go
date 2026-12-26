package api

import (
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/roles/voicemail"
	"vectorcore-tas/roles/voicemail/mailbox"
)

func TestVoicemailRoutes(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	store, err := mailbox.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	b, err := store.Make("tel:+15550100", nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := store.Record(b.ID)
	r.Write(make([]int16, 16000))
	m, err := r.Keep(mailbox.Message{From: "tel:+15550199", Received: time.Now()}, 0)
	if err != nil {
		t.Fatal(err)
	}
	store.SetPIN(b.ID, "4711")
	if _, err := store.ChangeVisual(b.ID, func(_ mailbox.Box, v *mailbox.Visual) {
		v.Active, v.Number, v.Client, v.Version, v.Password = true, "15550100", "abc", 11, "topsecret"
	}); err != nil {
		t.Fatal(err)
	}
	prompts := voicemail.Prompts{}
	for _, n := range voicemail.PromptNames() {
		prompts[n] = mixer.Clip{0}
	}
	s, err := voicemail.New(voicemail.Settings{Addresses: []sip.URI{{Scheme: "sip", User: "v", HasUser: true, Host: "h"}},
		Addr: netip.MustParseAddrPort("127.0.0.1:5060"), Trusted: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		SCSCF: []voicemail.Element{{Net: netip.MustParsePrefix("127.0.0.1/32")}}, Prompts: prompts,
		Media:    mixer.Config{Address: netip.MustParseAddr("127.0.0.1"), PortMin: 20000, PortMax: 20099, JitterMax: 200 * time.Millisecond, RTPTimeout: time.Second},
		MaxCalls: 1, MaxCall: time.Hour, KeyTime: time.Second, SessionExpires: time.Hour, MaxMessage: time.Minute, MaxMessages: 1,
		Silence: time.Second, SilenceDB: -45, PINMin: 4, PINMax: 8, PINTries: 1, BlockAfter: 1, BlockTime: time.Minute}, store, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	box := "/api/v1/mailboxes/" + b.ID
	for _, c := range []struct {
		on, listening bool
		method, path  string
		code          int
		body          string
	}{
		{false, false, "GET", "/api/v1/status", 200, `"role":"voicemail"`},
		{false, false, "GET", "/api/v1/mailboxes", 503, "not running"},
		{false, false, "DELETE", box, 503, "not running"},
		{true, false, "GET", "/api/v1/status", 200, `"messages":1`},
		{true, false, "GET", "/api/v1/mailboxes", 200, `"new_messages":1`},
		{true, false, "GET", box, 200, `"from":"tel:+15550199"`},
		{true, false, "GET", box, 200, `"pin_set":true`},
		{true, false, "GET", box, 200, `"active":true,"since":"0001-01-01T00:00:00Z","number":"15550100","client":"abc","version":11}`},
		{true, false, "DELETE", box + "/visual", 204, ""},
		{true, false, "GET", box, 200, `"active":false`},
		{true, false, "GET", box + "/messages/" + m.ID + "/audio", 403, "api_listening is off"},
		{true, true, "GET", box + "/messages/" + m.ID + "/audio", 200, "RIFF"},
		{true, true, "GET", box + "/messages/box/audio", 404, "no such"},
		{true, false, "DELETE", box + "/pin", 204, ""},
		{true, false, "GET", box, 200, `"pin_set":false`},
		{true, false, "DELETE", box + "/greeting", 204, ""},
		{true, false, "DELETE", box + "/messages/" + m.ID, 204, ""},
		{true, false, "DELETE", box + "/messages/" + m.ID, 404, "no such"},
		{true, false, "GET", "/metrics", 200, "voicemail_messages 0"},
		{true, false, "GET", "/metrics", 200, "voicemail_visual_users 0"},
		{true, false, "DELETE", box, 204, ""},
		{true, false, "GET", box, 404, "no such"},
	} {
		p := Voicemail{Version: "test", Listening: c.listening}
		if c.on {
			p.Service = s
		}
		h, _ := mgmt.New(mgmt.Options{Title: "t", Version: "1", Metrics: p.Metrics, Register: p.Register})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.body) {
			t.Errorf("%s %s: %d %.200q", c.method, c.path, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "hash") || strings.Contains(w.Body.String(), "topsecret") {
			t.Error("the PIN's hash or the IMAP password is shown")
		}
		if c.body == "RIFF" {
			// 16000 samples and the header; a part of it, as players ask.
			if h := w.Header(); w.Body.Len() != 32044 || h.Get("Content-Type") != "audio/wav" || h.Get("Cache-Control") != "no-store" {
				t.Error(w.Body.Len(), h)
			}
			q := httptest.NewRequest(c.method, c.path, nil)
			q.Header.Set("Range", "bytes=0-1")
			w = httptest.NewRecorder()
			h.ServeHTTP(w, q)
			if w.Code != 206 || w.Body.String() != "RI" || w.Header().Get("Content-Range") != "bytes 0-1/32044" {
				t.Error(w.Code, w.Body.Len(), w.Header())
			}
		}
	}
}

func TestDiameterMetrics(t *testing.T) {
	var b strings.Builder
	diameterMetrics(&b, []DiameterPeer{{Name: "a", State: "OPEN"}, {Name: "b", State: "CLOSED"}})
	if !strings.HasSuffix(b.String(), "{peer=\"a\"} 1\nvoicemail_diameter_open{peer=\"b\"} 0\n") {
		t.Error(b.String())
	}
}
