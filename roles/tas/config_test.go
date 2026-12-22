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
