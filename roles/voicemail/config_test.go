package voicemail

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
)

func TestConfig(t *testing.T) {
	dir := t.TempDir()
	for _, n := range PromptNames() {
		os.WriteFile(filepath.Join(dir, n+".wav"), append(mixer.WAVHeader(1), 1, 0), 0o600)
	}
	b, err := os.ReadFile("../../config/voicemail.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(b), "/etc/vectorcore/voicemail/en", dir, 1)
	var c Config
	if err := config.Parse([]byte(text), &c); err != nil {
		t.Fatal(err)
	}
	if err := config.CheckPaths(&c, RestartPaths); err != nil {
		t.Error(err)
	}
	for _, x := range []struct{ from, to, want string }{
		{dir, dir + "/none", "missing recordings: 0.wav"},
		{"hss:\n  enabled: true", "hss:\n  enabled: false", "needs hss.enabled"},
		{"mailboxes: everybody", "mailboxes: all", "voicemail.mailboxes"},
		{"sip:voicemail@vm", "tel:+1", "SIP URI"},
		{"address: 192.0.2.40", "address: here", "media.address"},
		{"listen: 192.0.2.40:5060", "listen: 0.0.0.0:5060", "one address"},
		{`trusted: ["192.0.2.20", "192.0.2.21"]`, "trusted: []", "the core"},
		{"max_length: 180s", "max_length: 1s", "longest message"},
		{"silence_level_db: -45", "silence_level_db: 45", "silence"},
		{"block_after: 6", "block_after: 2", "PIN tries"},
		{"pin_min_length: 4", "pin_min_length: 3", "4 to 16"},
		{`national_prefix: "+1"`, `national_prefix: "1"`, "national prefix"},
		{"local_fqdn: voicemail.ims.example.net", "local_fqdn: ''", "diameter"},
		{"max_expires: 24h", "max_expires: 1s", "subscription"},
	} {
		bad := strings.Replace(text, x.from, x.to, 1)
		if bad == text {
			t.Fatal(x.from)
		}
		if err := config.Parse([]byte(bad), &Config{}); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", x.to, err)
		}
	}
}

func TestSMSConfig(t *testing.T) {
	dir := t.TempDir()
	for _, n := range PromptNames() {
		os.WriteFile(filepath.Join(dir, n+".wav"), append(mixer.WAVHeader(1), 1, 0), 0o600)
	}
	pass := filepath.Join(dir, "password")
	os.WriteFile(pass, []byte("secret\n"), 0o600)
	b, err := os.ReadFile("../../config/voicemail.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.NewReplacer("/etc/vectorcore/voicemail/en", dir, "/etc/vectorcore/voicemail/smsc.password", pass,
		"  sms:\n    enabled: false", "  sms:\n    enabled: true").Replace(string(b))
	var c Config
	if err := config.Parse([]byte(text), &c); err != nil {
		t.Fatal(err)
	}
	set, err := c.Settings()
	if err != nil || set.SMS == nil || set.SMS.SMSC.Password != "secret" || set.SMS.Always || !set.SMS.Count {
		t.Fatalf("%+v %v", set.SMS, err)
	}
	for _, x := range []struct{ from, to, want string }{
		{"when: not_subscribed", "when: never", "message_waiting.sms.when"},
		{pass, pass + "x", "password_file"},
		{`from: "+15550100"`, `from: ""`, "SMS sender"},
		{"system_id: voicemail", `system_id: ""`, "system_id is required"},
		{"address: 192.0.2.60:2775", "address: 192.0.2.60", "host:port"},
		{"tries: 5 ", "tries: 0 ", "tries at least 1"},
		{`service_type: ""`, `service_type: "TOOLONG"`, "service_type"},
	} {
		bad := strings.Replace(text, x.from, x.to, 1)
		if bad == text {
			t.Fatal(x.from)
		}
		if err := config.Parse([]byte(bad), &Config{}); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", x.to, err)
		}
	}
}

// The manual lists every recording with its text.
func TestPromptTexts(t *testing.T) {
	b, err := os.ReadFile("../../docs/voicemail.md")
	if err != nil {
		t.Fatal(err)
	}
	for n, v := range Texts {
		if !strings.Contains(string(b), "| `"+n+"` | "+v+" |\n") {
			t.Errorf("docs/voicemail.md: | `%s` | %s |", n, v)
		}
	}
}

func FuzzForwarded(f *testing.F) {
	f.Add(address+";target=bob%40example.com;cause=486", "<sip:a@b>;index=1")
	f.Add(address+";cause=302", "<tel:+15550100>;index=1, <sip:v@b;cause=302>;index=1.1;mp=1")
	f.Fuzz(func(t *testing.T, ruri, hist string) {
		m := &sip.Message{Method: "INVITE", RequestURI: ruri}
		m.Set("History-Info", hist)
		id, _, ok := forwardedFrom(m)
		if id == "" {
			return
		}
		if k, valid := sip.UserKey(id); !ok || !valid || k != id {
			t.Fatalf("%q", id)
		}
	})
}

// Forwarded calls as our TAS makes them (roles/tas/mmtel_test.go, roles/tas/cdiv/
// cdiv_test.go), and the example of RFC 4458 §2.
func TestForwardedFrom(t *testing.T) {
	const vm = "sip:voicemail@vm.ims.example.net"
	for _, c := range []struct{ ruri, hist, identity, reason string }{
		{vm + ";cause=486", "<sip:+15550100@ims.example.net;user=phone?Reason=SIP%3Bcause%3D486>;index=1, <" + vm + ";cause=486>;index=1.1;mp=1", "tel:+15550100", "486"},
		{vm + ";cause=302", "<tel:+15550100>;index=1, <" + vm + ";cause=302>;index=1.1;mp=1", "tel:+15550100", "302"},
		{vm + ";cause=302", "<sip:+15550101@ims.example.net;user=phone>;index=1, <sip:alice@ims.example.net;cause=302>;index=1.1;mp=1, <" + vm + ";cause=302>;index=1.1.1;mp=1.1", "sip:alice@ims.example.net", "302"},
		{vm + ";cause=486;target=+15550100", "", "tel:+15550100", "486"},
		{vm + ";cause=486;target=tel:+15550100", "", "tel:+15550100", "486"},
		{vm + ";cause=486;target=sip:alice%40ims.example.net", "", "sip:alice@ims.example.net", "486"},
		{vm + ";cause=486;target=tel:5550100%3Bphone-context%3Dims.example.net", "", "tel:5550100;phone-context=ims.example.net", "486"},
		{"sip:voicemail@example.com;target=bob%40example.com;cause=486", "", "sip:bob@example.com", "486"},
		// A service number the user dialled, through local numbering.
		{vm + ";cause=380", "<tel:*86;phone-context=ims.example.net>;index=1, <" + vm + ";cause=380>;index=1.1;mp=1", "", ""},
		{vm, "", "", ""},
	} {
		m := &sip.Message{Method: "INVITE", RequestURI: c.ruri}
		if c.hist != "" {
			m.Set("History-Info", c.hist)
		}
		if id, reason, ok := forwardedFrom(m); id != c.identity || ok != (c.identity != "") || ok && reason != c.reason {
			t.Errorf("%s: %q %q %v", c.ruri, id, reason, ok)
		}
	}
}
