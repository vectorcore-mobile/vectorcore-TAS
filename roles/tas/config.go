package tas

import (
	"errors"
	"slices"

	"vectorcore-tas/internal/config"
)

// Config is the TAS configuration file. Every field is required.
//
// M0 has only the common sections. The module settings (the TAS's own URIs, the
// "module" URI parameter, local numbering rules) come with M1
// (docs/plans/m0-m1.md).
type Config struct {
	Log             config.Log          `yaml:"log"`
	ShutdownTimeout config.Duration     `yaml:"shutdown_timeout"`
	SIP             config.SIP          `yaml:"sip"`
	Transactions    config.Transactions `yaml:"transactions"`
	API             config.API          `yaml:"api"`
}

// RestartPaths are the settings put in use only at start. In M0 that is all of
// the common ones; log.level and sip.trace apply when the file is re-read.
var RestartPaths = slices.Clone(config.CommonRestart)

// Validate checks every section.
func (c *Config) Validate() error {
	errs := []error{c.Log.Validate(), c.SIP.Validate(), c.Transactions.Validate(), c.API.Validate()}
	if c.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("shutdown_timeout must be positive"))
	}
	return errors.Join(errs...)
}
