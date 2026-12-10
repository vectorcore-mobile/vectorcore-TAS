package tas

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/resolve"
	"vectorcore-tas/roles/tas/numbering"
)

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
	API       config.API       `yaml:"api"`
}

// RestartPaths are the settings put in use only at start (the rest apply when
// the file is saved or re-read): the common ones and the DNS server.
var RestartPaths = append(slices.Clone(config.CommonRestart), "ims.dns_server")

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
	if set.Numbering != nil && len(set.Trusted) == 0 {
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
