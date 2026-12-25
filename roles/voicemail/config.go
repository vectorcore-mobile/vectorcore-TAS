package voicemail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"strings"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/resolve"
	"vectorcore-tas/internal/sh"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/smpp"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/ua"
)

// productName is the Diameter Product-Name.
const productName = "VectorCore Voicemail"

// Config is the voicemail server's configuration file. Every field is required.
type Config struct {
	Log             config.Log          `yaml:"log"`
	ShutdownTimeout config.Duration     `yaml:"shutdown_timeout"`
	SIP             config.SIP          `yaml:"sip"`
	Transactions    config.Transactions `yaml:"transactions"`
	IMS             struct {
		DNSServer  string          `yaml:"dns_server"`
		DNSTimeout config.Duration `yaml:"dns_timeout"`
		IOI        string          `yaml:"ioi"`
		Trusted    []string        `yaml:"trusted"`
	} `yaml:"ims"`
	Voicemail struct {
		Addresses      []string `yaml:"addresses"`
		Directory      string   `yaml:"directory"`
		Prompts        string   `yaml:"prompts"`
		Mailboxes      string   `yaml:"mailboxes" enum:"everybody,made"`
		NationalPrefix string   `yaml:"national_prefix"`
	} `yaml:"voicemail"`
	Messages struct {
		MinLength      config.Duration `yaml:"min_length"`
		MaxLength      config.Duration `yaml:"max_length"`
		MaxPerMailbox  int             `yaml:"max_per_mailbox"`
		KeepDays       int             `yaml:"keep_days"` // 0: for ever
		Silence        config.Duration `yaml:"silence"`
		SilenceLevelDB int             `yaml:"silence_level_db"`
	} `yaml:"messages"`
	Access struct {
		PINOnOwnPhone         bool            `yaml:"pin_on_own_phone"`
		TrustAssertedIdentity bool            `yaml:"trust_asserted_identity"`
		OtherPhones           bool            `yaml:"other_phones"`
		PINMinLength          int             `yaml:"pin_min_length"`
		PINMaxLength          int             `yaml:"pin_max_length"`
		PINTries              int             `yaml:"pin_tries"`
		BlockAfter            int             `yaml:"block_after"`
		BlockTime             config.Duration `yaml:"block_time"`
	} `yaml:"access"`
	Calls struct {
		Max            int             `yaml:"max"`
		MaxTime        config.Duration `yaml:"max_time"`
		KeyTime        config.Duration `yaml:"key_time"`
		SessionExpires config.Duration `yaml:"session_expires"`
	} `yaml:"calls"`
	Media struct {
		Address     string          `yaml:"address"`
		PortMin     uint16          `yaml:"port_min"`
		PortMax     uint16          `yaml:"port_max"`
		JitterDelay config.Duration `yaml:"jitter_delay"`
		JitterMax   config.Duration `yaml:"jitter_max"`
		RTPTimeout  config.Duration `yaml:"rtp_timeout"`
	} `yaml:"media"`
	MessageWaiting struct {
		Enabled    bool            `yaml:"enabled"`
		MaxExpires config.Duration `yaml:"max_expires"`
		SMS        struct {
			Enabled       bool            `yaml:"enabled"`
			When          string          `yaml:"when" enum:"not_subscribed,always"`
			From          string          `yaml:"from"`
			Count         bool            `yaml:"count"`
			Delay         config.Duration `yaml:"delay"`
			RetryInterval config.Duration `yaml:"retry_interval"`
			Tries         int             `yaml:"tries"`
			ServiceType   string          `yaml:"service_type"`
			SMSC          struct {
				Address           string          `yaml:"address"`
				SystemID          string          `yaml:"system_id"`
				PasswordFile      string          `yaml:"password_file"`
				SystemType        string          `yaml:"system_type"`
				ConnectTimeout    config.Duration `yaml:"connect_timeout"`
				AnswerTimeout     config.Duration `yaml:"answer_timeout"`
				EnquireLink       config.Duration `yaml:"enquire_link"`
				ReconnectInterval config.Duration `yaml:"reconnect_interval"`
			} `yaml:"smsc"`
		} `yaml:"sms"`
	} `yaml:"message_waiting"`
	HSS struct {
		Enabled       bool            `yaml:"enabled"`
		AnswerTimeout config.Duration `yaml:"answer_timeout"`
	} `yaml:"hss"`
	Diameter config.Diameter `yaml:"diameter"`
	API      config.API      `yaml:"api"`
	// APIListening lets the API give out what the messages say.
	APIListening bool `yaml:"api_listening"`
}

// RestartPaths: everything but the log level and sip.trace is put in use at start.
var RestartPaths = append([]string{"ims", "voicemail", "messages", "access", "calls", "media", "message_waiting", "hss", "api_listening"},
	config.CommonRestart...)

// Settings returns the typed settings. It reads the prompts.
func (c *Config) Settings() (Settings, error) {
	var errs []error
	v, ms, a, cs, md := c.Voicemail, c.Messages, c.Access, c.Calls, c.Media
	s := Settings{IOI: strings.TrimSpace(c.IMS.IOI), Everybody: v.Mailboxes == "everybody", NationalPrefix: v.NationalPrefix,
		MaxCalls: cs.Max, MaxCall: time.Duration(cs.MaxTime), KeyTime: time.Duration(cs.KeyTime), SessionExpires: time.Duration(cs.SessionExpires),
		MinMessage: time.Duration(ms.MinLength), MaxMessage: time.Duration(ms.MaxLength), MaxMessages: ms.MaxPerMailbox,
		Keep: time.Duration(ms.KeepDays) * 24 * time.Hour, Silence: time.Duration(ms.Silence), SilenceDB: float64(ms.SilenceLevelDB),
		AlwaysPIN: a.PINOnOwnPhone, TrustAsserted: a.TrustAssertedIdentity, OtherPhones: a.OtherPhones, PINMin: a.PINMinLength,
		PINMax: a.PINMaxLength, PINTries: a.PINTries, BlockAfter: a.BlockAfter, BlockTime: time.Duration(a.BlockTime),
		MWI: c.MessageWaiting.Enabled, MWIExpires: time.Duration(c.MessageWaiting.MaxExpires)}
	if v.Mailboxes != "everybody" && v.Mailboxes != "made" {
		errs = append(errs, errors.New("voicemail.mailboxes must be everybody or made"))
	}
	if v.Mailboxes == "everybody" && !c.HSS.Enabled {
		// Any number that a call names would get a mailbox.
		errs = append(errs, errors.New("voicemail.mailboxes everybody needs hss.enabled: the HSS knows who everybody is"))
	}
	if v.Directory == "" {
		errs = append(errs, errors.New("voicemail.directory is required"))
	}
	var err error
	if s.Addr, err = netip.ParseAddrPort(c.SIP.Listen); err != nil {
		errs = append(errs, fmt.Errorf("sip.listen: %w", err))
	}
	for i, t := range v.Addresses {
		u, err := sip.ParseURI(t)
		if err != nil {
			errs = append(errs, fmt.Errorf("voicemail.addresses[%d]: %w", i, err))
			continue
		}
		s.Addresses = append(s.Addresses, u)
	}
	for i, t := range c.IMS.Trusted {
		p, err := config.ParsePrefix(t)
		if err != nil {
			errs = append(errs, fmt.Errorf("ims.trusted[%d]: %w", i, err))
			continue
		}
		s.Trusted = append(s.Trusted, p)
	}
	addr, err := netip.ParseAddr(md.Address)
	if err != nil {
		errs = append(errs, fmt.Errorf("media.address: %w", err))
	}
	s.Media = mixer.Config{Address: addr, PortMin: md.PortMin, PortMax: md.PortMax, JitterDelay: time.Duration(md.JitterDelay),
		JitterMax: time.Duration(md.JitterMax), RTPTimeout: time.Duration(md.RTPTimeout)}
	if c.MessageWaiting.SMS.Enabled {
		sms, err := c.sms()
		if err != nil {
			errs = append(errs, err)
		}
		s.SMS = sms
	}
	if s.Prompts, err = ReadPrompts(v.Prompts); err != nil {
		errs = append(errs, fmt.Errorf("voicemail.prompts: %w", err))
	}
	if errs == nil {
		errs = append(errs, s.Validate())
	}
	return s, errors.Join(errs...)
}

func (c *Config) sms() (*SMSSettings, error) {
	v, sc := c.MessageWaiting.SMS, c.MessageWaiting.SMS.SMSC
	if v.When != "not_subscribed" && v.When != "always" {
		return nil, errors.New("message_waiting.sms.when must be not_subscribed or always")
	}
	// Not in this file: the settings page and the API show it.
	password := ""
	if sc.PasswordFile != "" {
		b, err := os.ReadFile(sc.PasswordFile)
		if err != nil {
			return nil, fmt.Errorf("message_waiting.sms.smsc.password_file: %w", err)
		}
		password = strings.TrimRight(string(b), "\r\n")
	}
	return &SMSSettings{From: v.From, ServiceType: v.ServiceType, Always: v.When == "always", Count: v.Count, Delay: time.Duration(v.Delay),
		Retry: time.Duration(v.RetryInterval), Tries: v.Tries, SMSC: smpp.Config{Address: sc.Address, SystemID: sc.SystemID, Password: password,
			SystemType: sc.SystemType, ConnectTimeout: time.Duration(sc.ConnectTimeout), AnswerTimeout: time.Duration(sc.AnswerTimeout),
			EnquireLink: time.Duration(sc.EnquireLink), Reconnect: time.Duration(sc.ReconnectInterval)}}, nil
}

// Validate implements config.File.
func (c *Config) Validate() error {
	errs := []error{c.Log.Validate(), c.SIP.Validate(), c.Transactions.Validate(), c.API.Validate()}
	if c.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("shutdown_timeout must be positive"))
	}
	if _, err := netip.ParseAddrPort(c.IMS.DNSServer); err != nil {
		errs = append(errs, fmt.Errorf("ims.dns_server: %w", err))
	}
	if c.IMS.DNSTimeout <= 0 {
		errs = append(errs, errors.New("ims.dns_timeout must be positive"))
	}
	if c.HSS.Enabled {
		d := c.Diameter
		if d.LocalFQDN == "" || d.LocalRealm == "" || d.DestinationRealm == "" || len(d.Peers) == 0 {
			errs = append(errs, errors.New("diameter: local_fqdn, local_realm, destination_realm and peers are required when hss is on"))
		}
		if c.HSS.AnswerTimeout <= 0 {
			errs = append(errs, errors.New("hss.answer_timeout must be positive"))
		}
	}
	_, err := c.Settings()
	return errors.Join(append(errs, err)...)
}

// AgentConfig is the SIP side.
func (c *Config) AgentConfig(dns resolve.DNS) ua.Config {
	return ua.Config{Timers: c.Transactions.Timers(), Resolve: func(u sip.URI) (out []transport.Dest, err error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(c.IMS.DNSTimeout))
		defer cancel()
		list, err := resolve.URI(ctx, dns, u)
		for _, a := range list {
			out = append(out, transport.Dest{Network: a.Network, Addr: a.Addr})
		}
		return out, err
	}}
}

// Resolver returns the DNS client.
func (c *Config) Resolver() resolve.DNS {
	return resolve.NewClient(c.IMS.DNSServer, time.Duration(c.IMS.DNSTimeout))
}

// NewUsers returns who knows the subscribers: the HSS, with the connections to
// start, or nobody (pool nil): then each identity is a user of its own.
func (c *Config) NewUsers(log *slog.Logger) (Users, *diameter.Pool, error) {
	if !c.HSS.Enabled {
		return nobody{}, nil, nil
	}
	hss, err := sh.New(sh.Config{Origin: sh.Origin{Host: c.Diameter.LocalFQDN, Realm: c.Diameter.LocalRealm,
		DestinationRealm: c.Diameter.DestinationRealm}, AnswerTimeout: time.Duration(c.HSS.AnswerTimeout)}, log)
	if err != nil {
		return nil, nil, err
	}
	pool, err := c.Diameter.NewPool(productName, []uint32{sh.AppID}, nil,
		diameter.ByApplication(map[uint32]diameter.RequestHandler{sh.AppID: hss.Handle}), log)
	if err != nil {
		return nil, nil, err
	}
	hss.Attach(pool)
	return HSS{hss}, pool, nil
}

type nobody struct{}

func (nobody) Identities(context.Context, string) ([]string, error) { return nil, nil }

// HSS asks the HSS over Sh.
type HSS struct{ Client *sh.Client }

// Identities implements Users.
func (h HSS) Identities(ctx context.Context, identity string) ([]string, error) {
	all, err := h.Client.Identities(ctx, identity)
	if sh.IsResult(err, sh.ErrorUserUnknown) {
		return nil, ErrUnknownUser
	}
	if err == nil && len(all) == 0 {
		return []string{identity}, nil
	}
	return all, err
}
