package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/roles/voicemail"
)

// The program starts with the example's settings, answers SIP and the API, and
// stops when asked to.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	prompts := filepath.Join(dir, "prompts")
	os.Mkdir(prompts, 0o700)
	for _, n := range voicemail.PromptNames() {
		if err := os.WriteFile(filepath.Join(prompts, n+".wav"), append(mixer.WAVHeader(1), 1, 0), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile("../../config/voicemail.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, c := range [][2]string{{"listen: 192.0.2.40:5060", "listen: 127.0.0.1:0"}, {"address: 192.0.2.40 ", "address: 127.0.0.1 "},
		{"/var/lib/vectorcore-voicemail", dir + "/boxes"}, {"/etc/vectorcore/voicemail/en", prompts}, {"127.0.0.1:8086", "127.0.0.1:0"},
		{"mailboxes: everybody", "mailboxes: made"}, {"hss:\n  enabled: true", "hss:\n  enabled: false"},
		{"visual_voicemail:\n  enabled: false", "visual_voicemail:\n  enabled: true"}, {"listen: 192.0.2.40:143", "listen: 127.0.0.1:0"},
		{"address: 192.0.2.60:2775", "address: 127.0.0.1:1"}, {"/etc/vectorcore/voicemail/smsc.password", ""}} {
		if !strings.Contains(text, c[0]) {
			t.Fatal(c[0])
		}
		text = strings.Replace(text, c[0], c[1], 1)
	}
	path := filepath.Join(dir, "voicemail.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := make(chan [2]string, 1), make(chan error, 1)
	go func() { done <- run(ctx, path, true, func(sip, api string) { addrs <- [2]string{sip, api} }) }()
	var a [2]string
	select {
	case a = <-addrs:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(10 * time.Second):
		t.Fatal("not started")
	}
	c, err := net.Dial("udp", a[0])
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "OPTIONS sip:"+a[0]+" SIP/2.0\r\nVia: SIP/2.0/UDP "+c.LocalAddr().String()+";branch=z9hG4bK1\r\nMax-Forwards: 70\r\n"+
		"From: <sip:a@example.net>;tag=1\r\nTo: <sip:"+a[0]+">\r\nCall-ID: 1\r\nCSeq: 1 OPTIONS\r\nContent-Length: 0\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 2000)
	if n, err := c.Read(buf); err != nil || !strings.HasPrefix(string(buf[:n]), "SIP/2.0 200 ") {
		t.Errorf("%q %v", buf[:n], err)
	}
	get := func(method, path, body string) (int, string) {
		t.Helper()
		q, _ := http.NewRequest(method, "http://"+a[1]+path, strings.NewReader(body))
		q.Header.Set("Content-Type", "application/json")
		x, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer x.Body.Close()
		b, _ := io.ReadAll(x.Body)
		return x.StatusCode, string(b)
	}
	if code, body := get("POST", "/api/v1/mailboxes", `{"identity":"tel:+1-555-0100"}`); code != 200 || !strings.Contains(body, `"home":"tel:+15550100"`) {
		t.Error(code, body)
	}
	if code, body := get("GET", "/api/v1/status", ""); code != 200 || !strings.Contains(body, `"mailboxes":1`) {
		t.Error(code, body)
	}
	if _, body := get("GET", "/api/v1/status", ""); !strings.Contains(body, `"visual":{"enabled":true,"connected":false,`) {
		t.Error(body)
	}
	if code, body := get("GET", "/metrics", ""); code != 200 || !strings.Contains(body, "\nvoicemail_mailboxes 1\n") {
		t.Error(code, body)
	}
	if code, _ := get("GET", "/api/v1/settings", ""); code != 200 {
		t.Error(code)
	}
	if code, body := get("GET", "/mailboxes/x", ""); code != 200 || !strings.Contains(body, "<title>VectorCore Voicemail</title>") {
		t.Error(code, body)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("does not stop")
	}
}
