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
