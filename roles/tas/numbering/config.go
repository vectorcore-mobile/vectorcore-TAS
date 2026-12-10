package numbering

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"vectorcore-tas/internal/sip"
)

// Config is the "numbering" section of the TAS configuration file.
type Config struct {
	Enabled bool `yaml:"enabled"`
	// HomeDomains are the phone-context values that mean our network (TS 24.229
	// §7.2A.10.3: the home network domain name the phone registers with).
	HomeDomains []string `yaml:"home_domains"`
	Prefixes    []struct {
		Prefix string `yaml:"prefix"`
		Class  string `yaml:"class" enum:"home_local,geo_local"`
	} `yaml:"prefixes"`
	OnConflict   string `yaml:"on_conflict" enum:"prefix,phone_context"`
	DefaultClass string `yaml:"default_class" enum:"home_local,geo_local"`
	CallerArea   string `yaml:"caller_area"`
	Rules        []struct {
		Name                string `yaml:"name"`
		Enabled             bool   `yaml:"enabled"`
		Match               string `yaml:"match"`
		URI                 string `yaml:"uri"`
		ServiceAccessNumber bool   `yaml:"service_access_number"`
	} `yaml:"rules"`
}

func class(v string) (Class, bool) {
	switch v {
	case "home_local":
		return HomeLocal, true
	case "geo_local":
		return GeoLocal, true
	}
	return 0, false
}

// Settings checks the section and compiles it. It returns nil settings when the
// module is off.
func (c Config) Settings() (*Settings, error) {
	if !c.Enabled {
		return nil, nil
	}
	s := &Settings{}
	var errs []error
	for _, d := range c.HomeDomains {
		if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
			s.HomeDomains = append(s.HomeDomains, d)
		}
	}
	if len(s.HomeDomains) == 0 {
		errs = append(errs, errors.New("numbering.home_domains must list our domains"))
	}
	for i, p := range c.Prefixes {
		cl, ok := class(p.Class)
		if !ok {
			errs = append(errs, fmt.Errorf("numbering.prefixes[%d].class must be home_local or geo_local", i))
		}
		if p.Prefix == "" || strings.Trim(p.Prefix, "0123456789*#") != "" {
			errs = append(errs, fmt.Errorf("numbering.prefixes[%d].prefix must be digits, * or #", i))
		}
		s.Prefixes = append(s.Prefixes, Prefix{p.Prefix, cl})
	}
	switch c.OnConflict {
	case "prefix":
		s.PreferPrefix = true
	case "phone_context":
	default:
		errs = append(errs, errors.New("numbering.on_conflict must be prefix or phone_context"))
	}
	var ok bool
	if s.Default, ok = class(c.DefaultClass); !ok {
		errs = append(errs, errors.New("numbering.default_class must be home_local or geo_local"))
	}
	if c.CallerArea != "" {
		re, err := regexp.CompilePOSIX(c.CallerArea)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("numbering.caller_area: %v", err))
		case re.NumSubexp() != 1:
			errs = append(errs, errors.New("numbering.caller_area must have exactly one capture group"))
		default:
			s.CallerArea = re
		}
	}
	for i, r := range c.Rules {
		at := fmt.Sprintf("numbering.rules[%d]", i)
		if r.Name == "" {
			errs = append(errs, fmt.Errorf("%s.name must be set", at))
		}
		re, err := regexp.CompilePOSIX(r.Match)
		if err != nil || r.Match == "" {
			errs = append(errs, fmt.Errorf("%s.match: %v", at, err))
		}
		if err := checkURI(r.URI, r.ServiceAccessNumber); err != nil {
			errs = append(errs, fmt.Errorf("%s.uri: %v", at, err))
		}
		if strings.Contains(r.URI, "{caller_area}") && c.CallerArea == "" {
			errs = append(errs, fmt.Errorf("%s.uri uses {caller_area}: numbering.caller_area must be set", at))
		}
		if r.Enabled && re != nil {
			s.Rules = append(s.Rules, Rule{r.Name, re, r.URI, r.ServiceAccessNumber})
		}
	}
	return s, errors.Join(errs...)
}

// checkURI checks a rule's result with sample values in place of the fields.
// TS 24.229 §5.7.1.7.2 — "a globally routeable SIP URI or an international tel
// URI"; §5.7.1.22 — a service access number goes to a SIP URI (the "cause"
// parameter is a SIP URI parameter, RFC 4458).
func checkURI(v string, serviceAccess bool) error {
	sample := strings.NewReplacer("{number}", "5551234", "{caller_area}", "555").Replace(v)
	u, err := sip.ParseURI(sample)
	if err != nil || v == "" {
		return errors.New("must be a tel or SIP URI")
	}
	switch {
	case u.Scheme == "tel":
		if serviceAccess {
			return errors.New("a service access number needs a SIP URI (TS 24.229 §5.7.1.22)")
		}
		number, _, _ := strings.Cut(u.Opaque, ";")
		if !strings.HasPrefix(number, "+") || strings.Contains(u.Opaque, "phone-context") {
			return errors.New(`a tel URI must be international: "tel:+..." without phone-context`)
		}
	case u.IsSIP():
		if u.Host == "" {
			return errors.New("a SIP URI needs a host")
		}
	default:
		return errors.New("must be a tel or SIP URI")
	}
	return nil
}
