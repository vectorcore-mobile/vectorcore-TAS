package tas

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/ro"
)

// The example configuration must load as it is.
func TestExampleConfig(t *testing.T) {
	var c Config
	if err := config.Load("../../config/tas.example.yaml", &c); err != nil {
		t.Fatal(err)
	}
}

func TestConfigErrors(t *testing.T) {
	b, err := os.ReadFile("../../config/tas.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ from, to, want string }{
		{"shutdown_timeout: 5s", "shutdown_timeout: 0s", "shutdown_timeout"},
		{"timer_c: 181s", "timer_c: 60s", "transactions.timer_c"},
		{"level: info", "level: loud", "log.level"},
		{"listen: 127.0.0.1:5060", "listen: nowhere", "sip.listen"},
		{"max_diversions: 5", "max_diversions: 6", "mmtel.cdiv.max_diversions"},
		{"no_reply_timer: 20s", "no_reply_timer: 3s", "mmtel.cdiv.no_reply_timer"},
		{"home_domain: ims.example.net", "home_domain: ''", "mmtel.home_domain"},
		{"call_timeout: 2s", "call_timeout: 6s", "mmtel.sh.call_timeout"},
		{"authorized_when_absent: true", "authorized_when_absent: null", "mmtel.cdiv.authorized_when_absent"},
		{"barring:\n    authorized_when_absent: true", "barring:\n    authorized_when_absent: null", "mmtel.barring.authorized_when_absent"},
		{`numbers: ["911", "112"]`, `numbers: []`, "mmtel.barring.emergency"},
		{`numbers: ["911", "112"]`, `numbers: ["nine"]`, "mmtel.barring.emergency.numbers[0]"},
		{`urns: ["urn:service:sos"]`, `urns: []`, "mmtel.barring.emergency"},
		{`urns: ["urn:service:sos"]`, `urns: ["urn:service:counseling"]`, "mmtel.barring.emergency.urns[0]"},
		{`home_country_code: "1"`, `home_country_code: "+1"`, "mmtel.barring.home_country_code"},
		{`home_country_code: "1"`, `home_country_code: ""`, "mmtel.barring.home_country_code"},
		{`international_prefixes: ["011"]`, `international_prefixes: ["+"]`, "mmtel.barring.international_prefixes[0]"},
		{"local_fqdn: tas.ims.example.net", "local_fqdn: ''", "diameter"},
	} {
		text := strings.Replace(string(b), c.from, c.to, 1)
		if text == string(b) {
			t.Fatalf("%q not in the example", c.from)
		}
		var cfg Config
		err := config.Parse([]byte(text), &cfg)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.to, err)
		}
	}
}

func TestConferenceConfig(t *testing.T) {
	b, err := os.ReadFile("../../config/tas.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	on := strings.Replace(string(b), "conference:\n    enabled: false", "conference:\n    enabled: true", 1)
	var cfg Config
	if err := config.Parse([]byte(on), &cfg); err != nil {
		t.Fatal(err)
	}
	set, err := cfg.Settings()
	if err != nil || set.MMTel.Conference == nil || set.MMTel.Conference.Factory.String() != "sip:mmtel@conf-factory.ims.example.net" {
		t.Fatal(set.MMTel.Conference, err)
	}
	for _, c := range []struct{ from, to, want string }{
		{"media_address: 192.0.2.30", "media_address: ''", "media_address"},
		{"port_min: 20000", "port_min: 20001", "mmtel.conference"},
		{"max_parties: 6", "max_parties: 2", "at least 3 parties"},
		{"end_when_creator_leaves: true", "end_when_creator_leaves: null", "end_when_creator_leaves"},
		{"ring_time: 60s", "ring_time: 0s", "ring time"},
		{"session_expires: 1800s", "session_expires: 60s", "at least 90s"},
		{"rtp_timeout: 30s", "rtp_timeout: 0s", "mmtel.conference"},
		{"listen: 127.0.0.1:5060", "listen: 0.0.0.0:5060", "sip.listen"},
	} {
		text := strings.Replace(on, c.from, c.to, 1)
		if text == on {
			t.Fatalf("%q not in the example", c.from)
		}
		var cfg Config
		if err := config.Parse([]byte(text), &cfg); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.to, err)
		}
	}
}

// The charging module names its address in Contact and Record-Route.
func TestChargingConfig(t *testing.T) {
	b, err := os.ReadFile("../../config/tas.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	on := strings.Replace(string(b), "charging:\n  enabled: false", "charging:\n  enabled: true", 1)
	var cfg Config
	if err := config.Parse([]byte(on), &cfg); err != nil {
		t.Fatal(err)
	}
	set, err := cfg.Settings()
	if err != nil || set.Charging == nil {
		t.Fatal(set.Charging, err)
	}
	if r := set.Charging.Ro; r.DestinationRealm != "epc.example.net" || len(r.DestinationHosts) != 0 ||
		r.OriginHost != "tas.ims.example.net" || r.RequestTime != time.Minute || r.FailureHandling != ro.Terminate || set.Charging.Voicemail || set.Charging.RefusalCode != 403 {
		t.Errorf("%+v", set.Charging)
	}
	for _, c := range []struct{ from, to, want string }{
		{"listen: 127.0.0.1:5060", "listen: 0.0.0.0:5060", "charging needs sip.listen"},
		{"hosts: []", "hosts: [\"\"]", "destination host"},
		{"renew_before: 10s", "renew_before: 60s", "renew before"},
		{"failure_handling: terminate", "failure_handling: maybe", "charging.failure_handling"},
		{"refusal_code: 403", "refusal_code: 503", "charging.refusal_code"},
	} {
		text := strings.Replace(on, c.from, c.to, 1)
		if text == on {
			t.Fatalf("%q not in the example", c.from)
		}
		if err := config.Parse([]byte(text), &Config{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.to, err)
		}
	}
	// refusal_code: 603 is taken; without it, 403.
	for line, want := range map[string]int{"refusal_code: 603": 603, "": 403} {
		cfg = Config{}
		if err := config.Parse([]byte(strings.Replace(on, "refusal_code: 403", line, 1)), &cfg); err != nil {
			t.Fatal(err)
		}
		if set, err := cfg.Settings(); err != nil || set.Charging.RefusalCode != want {
			t.Errorf("%q: %+v, %v", line, set.Charging, err)
		}
	}
	// A file from before the module: off.
	k := strings.Index(string(b), "\ncharging:")
	old := string(b)[:k+1] + string(b)[strings.Index(string(b), "\nmmtel:")+1:]
	cfg = Config{}
	if err := config.Parse([]byte(old), &cfg); err != nil || cfg.Charging.Enabled {
		t.Error(err)
	}
}

// One set of Diameter connections serves the HSS and the OCS.
func TestNewDiameter(t *testing.T) {
	b, err := os.ReadFile("../../config/tas.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ mmtel, charging bool }{{true, true}, {false, true}, {true, false}, {false, false}} {
		var cfg Config
		if err := config.Parse(b, &cfg); err != nil {
			t.Fatal(err)
		}
		cfg.MMTel.Enabled, cfg.Charging.Enabled = x.mmtel, x.charging
		set, err := cfg.Settings()
		if err != nil {
			t.Fatal(x, err)
		}
		d, err := cfg.NewDiameter(&set, slog.New(slog.DiscardHandler))
		if err != nil || (d.Store != nil) != x.mmtel || (d.OCS != nil) != x.charging || d.GBA != nil || (d.Pool != nil) != (x.mmtel || x.charging) {
			t.Errorf("%+v: %+v %v", x, d, err)
		}
	}
}

// xcap.authentication gba makes the login; bad settings of it are refused.
func TestXCAPLogin(t *testing.T) {
	b, err := os.ReadFile("../../config/tas.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(b), "\nxcap:")
	head, text := string(b)[:i], string(b)[i:]
	swap := func(a, b string) {
		if !strings.Contains(text, a) {
			t.Fatalf("%q is not in the example", a)
		}
		text = strings.Replace(text, a, b, 1)
	}
	swap("enabled: false", "enabled: true")
	swap("authentication: none", "authentication: gba")
	for _, x := range [][3]string{
		{"", "", ""}, {"users_from: sh", "users_from: guss", ""}, {"algorithm: MD5", "algorithm: SHA-256", ""},
		{"users_from: sh", "users_from: hss", "xcap.gba.users_from"}, {"algorithm: MD5", "algorithm: SHA2-256", "xcap.gba.algorithm"},
		{"answer_timeout: 5s", "answer_timeout: 0s", "xcap.gba: "}, {"gba_probe: false", "gba_probe: true", "xcap.gba_probe"},
		{"authentication: gba", "authentication: digest", "xcap.authentication"},
	} {
		if !strings.Contains(text, x[0]) {
			t.Fatalf("%q is not in the example", x[0])
		}
		var cfg Config
		err := config.Parse([]byte(head+strings.Replace(text, x[0], x[1], 1)), &cfg)
		if x[2] != "" {
			if err == nil || !strings.Contains(err.Error(), x[2]) {
				t.Errorf("%s: %v", x[1], err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", x[1], err)
			continue
		}
		set, err := cfg.Settings()
		if err != nil {
			t.Fatal(err)
		}
		if d, err := cfg.NewDiameter(&set, slog.New(slog.DiscardHandler)); err != nil || d.GBA == nil {
			t.Errorf("%s: %+v %v", x[1], d, err)
		}
	}
}

// A module that is on needs the S-CSCFs listed.
func TestTrustedRequired(t *testing.T) {
	b, err := os.ReadFile("../../config/tas.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(b), `trusted: ["192.0.2.20"]`, "trusted: []", 1)
	var cfg Config
	if err := config.Parse([]byte(text), &cfg); err == nil || !strings.Contains(err.Error(), "ims.trusted") {
		t.Errorf("got %v", err)
	}
	text = strings.Replace(string(b), `trusted: ["192.0.2.20"]`, `trusted: ["nowhere"]`, 1)
	if err := config.Parse([]byte(text), &cfg); err == nil || !strings.Contains(err.Error(), "ims.trusted[0]") {
		t.Errorf("got %v", err)
	}
}

// The announcements section reads its files, and says what is wrong with them.
func TestAnnouncementsConfig(t *testing.T) {
	b, err := os.ReadFile("../../config/tas.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wav := func(rate byte) []byte { // 1 s of silence; rate: the high byte of the sample rate
		h := "RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80" + string([]byte{rate}) + "\x00\x00\x00\x7d\x00\x00\x02\x00\x10\x00data\x00\x7d\x00\x00"
		return append([]byte(h), make([]byte, 32000)...)
	}
	for name, v := range map[string][]byte{"cannot-be-completed.wav": wav(0x3e), "not-available.wav": wav(0x3e), "bad.wav": wav(0x1f)} {
		if err := os.WriteFile(filepath.Join(dir, name), v, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	i, j := strings.Index(string(b), "\nannouncements:"), strings.Index(string(b), "\n# Diameter, for Sh")
	text := strings.Replace(string(b)[i:j], "enabled: false", "enabled: true", 1)
	text = strings.Replace(text, "/etc/vectorcore/announcements", dir, 1)
	for _, x := range [][3]string{
		{"", "", ""}, {"media_address: 192.0.2.30", "media_address: x", "media_address"}, {"port_min: 20000", "port_min: 20001", "ports"},
		{"setup_time: 5s", "setup_time: 0s", "setup_time"}, {"max_time: 30s", "max_time: 3m", "3m"}, {"max_time: 30s", "max_time: 500ms", "over max_time"},
		{"[not-available.wav]", "[missing.wav]", "missing.wav"}, {"[not-available.wav]", "[bad.wav]", "16000 Hz"}, {"[not-available.wav]", "[]", "at least one file"},
		{"times: 2", "times: 0", "one time"}, {"codes: [480]", "codes: [200]", "code 200"}, {"causes: [20]", "causes: [200]", "Q.850"},
		{"name: not-available", "name: cannot-be-completed", "name of its own"},
		{"causes: [20]", "causes: [20]\n      when: no-credit", "must be empty"}, {"codes: [480]\n      causes: [20]", "codes: []\n      causes: []\n      when: x", "when must be"},
	} {
		if !strings.Contains(text, x[0]) {
			t.Fatalf("%q is not in the example", x[0])
		}
		var cfg Config
		err := config.Parse([]byte(string(b)[:i]+strings.Replace(text, x[0], x[1], 1)+string(b)[j:]), &cfg)
		if x[2] != "" {
			if err == nil || !strings.Contains(err.Error(), "announcements") || !strings.Contains(err.Error(), x[2]) {
				t.Errorf("%s: %v", x[1], err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		set, err := cfg.Settings()
		if err != nil || len(set.Announcements.Messages) != 2 || set.Announcements.Messages[1].Clips[0].Duration() != time.Second {
			t.Errorf("%+v %v", set.Announcements, err)
		}
	}
}
