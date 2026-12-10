package numbering

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const home = "ims.mnc001.mcc001.3gppnetwork.org"

// lab is the rule set of the example configuration, North American numbering.
const lab = `
enabled: true
home_domains: [IMS.mnc001.mcc001.3gppnetwork.org]
prefixes: []
on_conflict: phone_context
default_class: home_local
caller_area: '^\+1([2-9][0-9]{2})'
rules:
  - name: ten-digit
    enabled: true
    match: '^[2-9][0-9]{2}[2-9][0-9]{6}$'
    uri: 'tel:+1{number}'
  - name: eleven-digit
    enabled: true
    match: '^1[2-9][0-9]{2}[2-9][0-9]{6}$'
    uri: 'tel:+{number}'
  - name: seven-digit
    enabled: true
    match: '^[2-9][0-9]{6}$'
    uri: 'tel:+1{caller_area}{number}'
  - name: directory
    enabled: true
    match: '^411$'
    uri: 'sip:directory@services.example.net'
    service_access_number: true
  - name: short-code
    enabled: true
    match: '^\*[0-9]{2}$'
    uri: 'sip:{number}@services.example.net'
  - name: off
    enabled: false
    match: '^611$'
    uri: 'tel:+15550100'
`

func settings(t testing.TB, text string) *Settings {
	t.Helper()
	var c Config
	if err := yaml.Unmarshal([]byte(text), &c); err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const caller = "sip:+12025550100@" + home

func TestTranslate(t *testing.T) {
	s := settings(t, lab)
	for _, c := range []struct {
		ruri, caller, want, rule string
		class                    Class
	}{
		// §5.7.1.7.1 item 2 — what our phones send (pcap: volte-iphone-mo-remote-bye.pcap frame 20).
		{"tel:12025550123;phone-context=" + home, caller, "tel:+12025550123", "eleven-digit", HomeLocal},
		{"tel:2025550123;phone-context=" + home, caller, "tel:+12025550123", "ten-digit", HomeLocal},
		{"tel:202-555-0123;phone-context=" + home, caller, "tel:+12025550123", "ten-digit", HomeLocal}, // RFC 3966 §5.1.1
		{"tel:5550123;phone-context=" + home, caller, "tel:+12025550123", "seven-digit", HomeLocal},
		{"tel:5550123;phone-context=" + home, "tel:+12025550100", "tel:+12025550123", "seven-digit", HomeLocal},
		// No caller area code: the 7-digit rule does not apply.
		{"tel:5550123;phone-context=" + home, "sip:alice@" + home, "", "", HomeLocal},
		// §5.7.1.22 — a service access number gets cause=380.
		{"tel:411;phone-context=" + home, caller, "sip:directory@services.example.net;cause=380", "directory", HomeLocal},
		{"tel:*86;phone-context=" + home, caller, "sip:*86@services.example.net", "short-code", HomeLocal},
		// A switched-off rule is not used.
		{"tel:611;phone-context=" + home, caller, "", "", HomeLocal},
		// SIP URI with user=phone (RFC 3261 §19.1.6).
		{"sip:2025550123;phone-context=" + home + "@" + home + ";user=phone", caller, "tel:+12025550123", "ten-digit", HomeLocal},
		// No phone-context, no prefix: default_class.
		{"tel:2025550123", caller, "tel:+12025550123", "ten-digit", HomeLocal},
		// §5.7.1.7.1 item 1 — geo-local: not translated.
		{"tel:2025550123;phone-context=geo-local." + home, caller, "", "", GeoLocal},
		{"tel:2025550123;phone-context=001.001.eps." + home, caller, "", "", GeoLocal},
		// Item 3 — any other value.
		{"tel:2025550123;phone-context=other.example.org", caller, "", "", Other},
		{"tel:2025550123;phone-context=+1202", caller, "", "", Other},
		// Not local numbers.
		{"tel:+12025550123", caller, "", "", 0},
		{"sip:bob@" + home, caller, "", "", 0},
		{"sip:2025550123@" + home + ";user=dialstring", caller, "", "", 0},
		{"tel:", caller, "", "", 0},
		// No rule matches.
		{"tel:12;phone-context=" + home, caller, "", "", HomeLocal},
	} {
		r := s.Translate(c.ruri, c.caller)
		if r.URI != c.want || r.Rule != c.rule || r.Class != c.class {
			t.Errorf("%s: got %q %q %v (%s), want %q %q %v", c.ruri, r.URI, r.Rule, r.Class, r.Why, c.want, c.rule, c.class)
		}
		if r.ServiceAccess != (c.rule == "directory") {
			t.Errorf("%s: service access %v", c.ruri, r.ServiceAccess)
		}
	}
}

// TS 24.229 §5.7.1.7.1 — operator prefixes and the conflict rule.
func TestPrefixes(t *testing.T) {
	base := `
enabled: true
home_domains: [` + home + `]
prefixes: [{prefix: "9", class: geo_local}, {prefix: "8", class: home_local}]
default_class: geo_local
rules:
  - {name: any, enabled: true, match: '^[0-9]+$', uri: 'tel:+1{number}'}
`
	for _, c := range []struct {
		policy, ruri string
		class        Class
	}{
		{"phone_context", "tel:8123", HomeLocal},                          // prefix only
		{"phone_context", "tel:123", GeoLocal},                            // neither: default
		{"phone_context", "tel:9123;phone-context=" + home, HomeLocal},    // conflict: phone-context wins
		{"prefix", "tel:9123;phone-context=" + home, GeoLocal},            // conflict: prefix wins
		{"prefix", "tel:8123;phone-context=geo-local." + home, HomeLocal}, // conflict: prefix wins
		{"phone_context", "tel:8123;phone-context=" + home, HomeLocal},    // agree
	} {
		s := settings(t, base+"on_conflict: "+c.policy+"\n")
		if r := s.Translate(c.ruri, ""); r.Class != c.class {
			t.Errorf("%s %s: %v, want %v", c.policy, c.ruri, r.Class, c.class)
		}
	}
}

func TestConfigErrors(t *testing.T) {
	for _, c := range []struct{ from, to, want string }{
		{"home_domains: [IMS.mnc001.mcc001.3gppnetwork.org]", "home_domains: []", "home_domains"},
		{"on_conflict: phone_context", "on_conflict: maybe", "on_conflict"},
		{"default_class: home_local", "default_class: x", "default_class"},
		{`caller_area: '^\+1([2-9][0-9]{2})'`, `caller_area: '^\+1'`, "one capture group"},
		{`caller_area: '^\+1([2-9][0-9]{2})'`, `caller_area: ''`, "{caller_area}"},
		{"uri: 'tel:+1{number}'", "uri: 'tel:1{number}'", "international"},
		{"uri: 'tel:+1{number}'", "uri: 'mailto:x@y'", "tel or SIP URI"},
		{"uri: 'sip:directory@services.example.net'", "uri: 'tel:+15550100'", "§5.7.1.22"},
		{"match: '^411$'", "match: '('", "match"},
		{"name: off", "name: ''", "name must be set"},
	} {
		text := strings.Replace(lab, c.from, c.to, 1)
		if text == lab {
			t.Fatalf("%q not in the config", c.from)
		}
		var cfg Config
		if err := yaml.Unmarshal([]byte(text), &cfg); err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.Settings(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.to, err)
		}
	}
	var off Config
	if s, err := off.Settings(); s != nil || err != nil {
		t.Errorf("disabled: %v %v", s, err)
	}
}

func FuzzTranslate(f *testing.F) {
	f.Add("tel:12025550123;phone-context="+home, caller)
	f.Add("sip:2025550123;phone-context="+home+"@"+home+";user=phone", "tel:+12025550100")
	f.Add("tel:*86;phone-context=geo-local."+home, "")
	f.Add("sip:%32%30%32@x;user=phone", "sip:+1@x")
	s := settings(f, lab)
	f.Fuzz(func(t *testing.T, ruri, caller string) {
		r := s.Translate(ruri, caller)
		if r.URI != "" {
			if r.Rule == "" {
				t.Fatalf("%q: URI without rule", ruri)
			}
			if !strings.HasPrefix(r.URI, "tel:+") && !strings.HasPrefix(r.URI, "sip:") {
				t.Fatalf("%q: result %q", ruri, r.URI)
			}
		}
	})
}
