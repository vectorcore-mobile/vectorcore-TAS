package tas

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/resolve"
	"vectorcore-tas/internal/sh"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/numbering"
	"vectorcore-tas/roles/tas/store"
)

// productName is the Diameter Product-Name.
const productName = "VectorCore TAS"

// Config is the TAS configuration file. Every field is required.
type Config struct {
	Log             config.Log          `yaml:"log"`
	ShutdownTimeout config.Duration     `yaml:"shutdown_timeout"`
	SIP             config.SIP          `yaml:"sip"`
	Transactions    config.Transactions `yaml:"transactions"`
	IMS             struct {
		Names      []string        `yaml:"names"`
		DNSServer  string          `yaml:"dns_server"`
		DNSTimeout config.Duration `yaml:"dns_timeout"`
		IOI        string          `yaml:"ioi"`
		Trusted    []string        `yaml:"trusted"`
	} `yaml:"ims"`
	Numbering numbering.Config `yaml:"numbering"`
	MMTel     MMTelConfig      `yaml:"mmtel"`
	// Diameter is the way to the HSS (Sh), used when mmtel is on.
	Diameter config.Diameter `yaml:"diameter"`
	API      config.API      `yaml:"api"`
}

// MMTelConfig is the "mmtel" section: the MMTel supplementary services
// (TS 24.173). Only communication diversion exists yet.
type MMTelConfig struct {
	Enabled bool `yaml:"enabled"`
	// Sh: the users' settings are in the HSS (docs/plans/m2-sh.md).
	Sh ShConfig `yaml:"sh"`
	// HomeDomain is the host part when a tel URI is made a SIP URI
	// (TS 24.604 §4.5.2.6.2.2 a); RFC 3261 §19.1.6): the home network domain.
	HomeDomain string               `yaml:"home_domain"`
	CDIV       cdiv.Config          `yaml:"cdiv"`
	Voicemail  cdiv.VoicemailConfig `yaml:"voicemail"`
}

// ShConfig is the "sh" part of the "mmtel" section.
type ShConfig struct {
	// AnswerTimeout is the longest wait for an HSS answer (writes, background
	// subscriptions).
	AnswerTimeout config.Duration `yaml:"answer_timeout"`
	// CallTimeout is the longest wait for a user's settings while a call
	// waits; past it the call goes on as for a user with no settings
	// (decision 2). Operator's choice, not from a spec.
	CallTimeout config.Duration `yaml:"call_timeout"`
}

// ShSettings are the checked ShConfig.
type ShSettings struct {
	AnswerTimeout, CallTimeout time.Duration
}

// MMTelSettings are the checked MMTelConfig.
type MMTelSettings struct {
	HomeDomain string
	Sh         ShSettings
	CDIV       cdiv.Settings
	Voicemail  cdiv.Voicemail
}

func (c MMTelConfig) settings() (*MMTelSettings, error) {
	if !c.Enabled {
		return nil, nil
	}
	s := &MMTelSettings{HomeDomain: strings.ToLower(strings.TrimSpace(c.HomeDomain))}
	var errs []error
	s.Sh = ShSettings{AnswerTimeout: time.Duration(c.Sh.AnswerTimeout), CallTimeout: time.Duration(c.Sh.CallTimeout)}
	if s.Sh.AnswerTimeout <= 0 {
		errs = append(errs, errors.New("mmtel.sh.answer_timeout must be positive"))
	}
	if s.Sh.CallTimeout <= 0 || s.Sh.CallTimeout > s.Sh.AnswerTimeout {
		errs = append(errs, errors.New("mmtel.sh.call_timeout must be positive and at most answer_timeout"))
	}
	if s.HomeDomain == "" {
		errs = append(errs, errors.New("mmtel.home_domain must be the home network domain"))
	}
	var err error
	if s.CDIV, err = c.CDIV.Settings(); err != nil {
		errs = append(errs, err)
	}
	if s.Voicemail, err = c.Voicemail.Settings(s.HomeDomain); err != nil {
		errs = append(errs, err)
	}
	return s, errors.Join(errs...)
}

// RestartPaths are the settings put in use only at start (the rest apply when
// the file is saved or re-read): the common ones (Diameter among them), the
// DNS server, and whether the MMTel module (with its Sh client) exists.
var RestartPaths = append(slices.Clone(config.CommonRestart), "ims.dns_server", "mmtel.enabled", "mmtel.sh.answer_timeout")

// Settings returns the TAS settings, or an error for a bad value.
func (c *Config) Settings() (Settings, error) {
	var errs []error
	set := Settings{DNSTimeout: time.Duration(c.IMS.DNSTimeout), Timers: c.Transactions.Timers(),
		IOI: strings.TrimSpace(c.IMS.IOI)}
	if a, err := netip.ParseAddrPort(c.SIP.Listen); err == nil {
		set.Addr = a
	}
	for _, n := range c.IMS.Names {
		if n = strings.ToLower(strings.TrimSpace(n)); n != "" {
			set.Names = append(set.Names, n)
		}
	}
	for i, v := range c.IMS.Trusted {
		p, err := config.ParsePrefix(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("ims.trusted[%d]: %w", i, err))
			continue
		}
		set.Trusted = append(set.Trusted, p)
	}
	if set.DNSTimeout <= 0 {
		errs = append(errs, errors.New("ims.dns_timeout must be positive"))
	}
	var err error
	if set.Numbering, err = c.Numbering.Settings(); err != nil {
		errs = append(errs, err)
	}
	if set.MMTel, err = c.MMTel.settings(); err != nil {
		errs = append(errs, err)
	}
	if set.MMTel != nil {
		d := c.Diameter
		if d.LocalFQDN == "" || d.LocalRealm == "" || d.DestinationRealm == "" || len(d.Peers) == 0 {
			errs = append(errs, errors.New("diameter: local_fqdn, local_realm, destination_realm and peers are required when mmtel is on (the users' settings are in the HSS)"))
		}
	}
	if (set.Numbering != nil || set.MMTel != nil) && len(set.Trusted) == 0 {
		errs = append(errs, errors.New("ims.trusted must list the S-CSCFs when a module is on"))
	}
	return set, errors.Join(errs...)
}

// ApplyConfig puts the settings of a re-read file in use.
func (t *TAS) ApplyConfig(c *Config) error {
	set, err := c.Settings()
	if err != nil {
		return err
	}
	t.Apply(set)
	return nil
}

// ProxyConfig returns the proxy settings. No option tags are supported in
// Proxy-Require. Schemes: SIP and tel (TS 24.229 §5.7.1.7 handles tel URIs).
func (c *Config) ProxyConfig() proxy.Config {
	return proxy.Config{TimerC: time.Duration(c.Transactions.TimerC), Schemes: []string{"sip", "tel"}}
}

// Resolver returns the DNS client.
func (c *Config) Resolver() resolve.DNS {
	return resolve.NewClient(c.IMS.DNSServer, time.Duration(c.IMS.DNSTimeout))
}

// Validate checks every section.
func (c *Config) Validate() error {
	errs := []error{c.Log.Validate(), c.SIP.Validate(), c.Transactions.Validate(), c.API.Validate()}
	if c.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("shutdown_timeout must be positive"))
	}
	if _, err := netip.ParseAddrPort(c.IMS.DNSServer); err != nil {
		errs = append(errs, fmt.Errorf("ims.dns_server: %w", err))
	}
	if _, err := c.Settings(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// NewSh returns the store of the users' settings in the HSS, the Sh client
// behind it and its Diameter connections (docs/plans/m2-sh.md). TS 29.329
// §6: Sh, application 16777217. The HSS's Sh-Notif reach the client's Handle
// and update the store. Start the pool to connect.
func (c *Config) NewSh(ms *MMTelSettings, log *slog.Logger) (*store.Store, *diameter.Pool, error) {
	client, err := sh.New(sh.Config{Origin: sh.Origin{Host: c.Diameter.LocalFQDN, Realm: c.Diameter.LocalRealm,
		DestinationRealm: c.Diameter.DestinationRealm}, AnswerTimeout: ms.Sh.AnswerTimeout}, log)
	if err != nil {
		return nil, nil, err
	}
	pool, err := c.Diameter.NewPool(productName, []uint32{sh.AppID}, client.Handle, log)
	if err != nil {
		return nil, nil, err
	}
	client.Attach(pool)
	st := store.New(client, ms.CDIV.AuthorizedWhenAbsent, log)
	client.OnNotify(st.Notify)
	return st, pool, nil
}
