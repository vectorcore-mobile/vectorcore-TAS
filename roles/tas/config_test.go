package tas

import (
	"os"
	"strings"
	"testing"

	"vectorcore-tas/internal/config"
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
	if set, err := cfg.Settings(); err != nil || !set.Charging {
		t.Fatal(set.Charging, err)
	}
	all := strings.Replace(on, "listen: 127.0.0.1:5060", "listen: 0.0.0.0:5060", 1)
	if err := config.Parse([]byte(all), &Config{}); err == nil || !strings.Contains(err.Error(), "charging needs sip.listen") {
		t.Error(err)
	}
	// A file from before the module: off.
	old := strings.Replace(string(b), "charging:\n  enabled: false\n", "", 1)
	cfg = Config{}
	if err := config.Parse([]byte(old), &cfg); err != nil || cfg.Charging.Enabled {
		t.Error(err)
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
