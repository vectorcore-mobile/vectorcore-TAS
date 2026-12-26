package tas

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/digest"
	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/resolve"
	"vectorcore-tas/internal/ro"
	"vectorcore-tas/internal/sh"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/zn"
	"vectorcore-tas/roles/tas/announce"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/conference"
	"vectorcore-tas/roles/tas/numbering"
	"vectorcore-tas/roles/tas/store"
	"vectorcore-tas/roles/tas/ussd"
	"vectorcore-tas/roles/tas/ut"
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
	// Charging is online charging over Ro (docs/plans/m4-ro.md).
	Charging ChargingConfig `yaml:"charging"`
	// Announcements tell a caller why a call failed
	// (docs/plans/m5-announcements.md).
	Announcements AnnouncementsConfig `yaml:"announcements"`
	// USSD answers codes such as *135# with a text (TS 24.390).
	USSD USSDConfig `yaml:"ussd"`
	// Diameter is the way to the HSS (Sh, mmtel) and the OCS (Ro, charging).
	Diameter config.Diameter `yaml:"diameter"`
	// XCAP is the Ut interface (TS 24.623): phones read and change their
	// settings. Needs mmtel (the settings are in the HSS).
	XCAP XCAPConfig `yaml:"xcap"`
	API  config.API `yaml:"api"`
}

// USSDConfig is the "ussd" section.
type USSDConfig struct {
	Enabled bool `yaml:"enabled"`
	// Language of the answers, told to the phone: ussd.Settings.Language.
	Language string           `yaml:"language"`
	Codes    []USSDCodeConfig `yaml:"codes"`
	// Balance is for the texts with {balance}: ussd.Balance.
	Balance struct {
		Currency    uint32 `yaml:"currency"`
		Decimals    int    `yaml:"decimals"`
		Unavailable string `yaml:"unavailable"`
	} `yaml:"balance"`
}

// USSDCodeConfig is one code. In Text "{number}" is the user's own number and
// "{balance}" what is left on their account at the OCS.
type USSDCodeConfig struct {
	// Enabled is on when it is left out: files from before it was there.
	Enabled *bool  `yaml:"enabled"`
	Code    string `yaml:"code"`
	Text    string `yaml:"text"`
}

// settings returns nil when the module is off.
func (c USSDConfig) settings(addr netip.AddrPort) (*ussd.Settings, error) {
	if !c.Enabled {
		return nil, nil
	}
	s := &ussd.Settings{Addr: addr, Language: strings.TrimSpace(c.Language),
		Balance: ussd.Balance{Decimals: c.Balance.Decimals, Currency: c.Balance.Currency, Unavailable: c.Balance.Unavailable}}
	for _, v := range c.Codes {
		s.Codes = append(s.Codes, ussd.Code{Code: strings.TrimSpace(v.Code), Text: v.Text, Enabled: v.Enabled == nil || *v.Enabled})
	}
	if err := s.Validate(); err != nil {
		return nil, fmt.Errorf("ussd: %w", err)
	}
	return s, nil
}

// AnnouncementsConfig is the "announcements" section.
type AnnouncementsConfig struct {
	Enabled bool `yaml:"enabled"`
	// MediaAddress is where the TAS sends audio from, on the ports PortMin (even)
	// to PortMax (odd), two for each announcement. The range of the conferences
	// may be the same.
	MediaAddress string          `yaml:"media_address"`
	PortMin      uint16          `yaml:"port_min"`
	PortMax      uint16          `yaml:"port_max"`
	SetupTime    config.Duration `yaml:"setup_time"`
	MaxTime      config.Duration `yaml:"max_time"`
	// Directory holds the files.
	Directory string               `yaml:"directory"`
	Messages  []AnnouncementConfig `yaml:"messages"`
}

// AnnouncementConfig is one message; the first that matches a failure is played.
type AnnouncementConfig struct {
	Name          string   `yaml:"name"`
	Enabled       bool     `yaml:"enabled"`
	Codes         []int    `yaml:"codes"`
	Causes        []int    `yaml:"causes"`
	When          string   `yaml:"when,omitempty"`
	OnlyIfNotRung bool     `yaml:"only_if_not_rung"`
	Files         []string `yaml:"files"`
	Times         int      `yaml:"times"`
}

// settings returns nil when announcements are off. It reads the files.
func (c AnnouncementsConfig) settings(addr netip.AddrPort, agent string, timers txn.Timers) (*announce.Settings, error) {
	if !c.Enabled {
		return nil, nil
	}
	var errs []error
	media, err := netip.ParseAddr(c.MediaAddress)
	if err != nil {
		errs = append(errs, fmt.Errorf("media_address: %w", err))
	}
	if addr.Addr().IsUnspecified() {
		errs = append(errs, errors.New("sip.listen must be one address, not all")) // Contact names it
	}
	s := &announce.Settings{Contact: "sip:" + addr.String(), Agent: agent, Timers: timers, SetupTime: time.Duration(c.SetupTime), MaxTime: time.Duration(c.MaxTime),
		// Nothing is received, so the last three are never used; the mixer asks
		// for valid ones.
		Media: mixer.Config{Address: media, PortMin: c.PortMin, PortMax: c.PortMax, JitterMax: time.Second, RTPTimeout: time.Minute}}
	for i, m := range c.Messages {
		if !m.Enabled {
			continue
		}
		v := announce.Message{Name: m.Name, Codes: m.Codes, Causes: m.Causes, When: m.When, NotAfterRinging: m.OnlyIfNotRung, Times: m.Times}
		for _, name := range m.Files {
			b, err := os.ReadFile(filepath.Join(c.Directory, name))
			if err != nil {
				errs = append(errs, fmt.Errorf("messages[%d] %q: %w", i, m.Name, err))
				continue
			}
			clip, err := mixer.ParseWAV(b)
			if err != nil {
				errs = append(errs, fmt.Errorf("messages[%d] %q: %s: %w", i, m.Name, name, err))
				continue
			}
			v.Clips = append(v.Clips, clip)
		}
		s.Messages = append(s.Messages, v)
	}
	if errs == nil {
		errs = append(errs, s.Validate())
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("announcements: %w", err)
	}
	return s, nil
}

// ChargingConfig is the "charging" section.
type ChargingConfig struct {
	Enabled bool `yaml:"enabled"`
	OCS     struct {
		Realm string   `yaml:"realm"` // empty: diameter.destination_realm
		Hosts []string `yaml:"hosts"`
	} `yaml:"ocs"`
	RequestTime       config.Duration `yaml:"request_time"`
	RenewBefore       config.Duration `yaml:"renew_before"`
	AnswerTimeout     config.Duration `yaml:"answer_timeout"`
	LateAnswerTimeout config.Duration `yaml:"late_answer_timeout"`
	FailureHandling   string          `yaml:"failure_handling" enum:"terminate,continue,retry_and_terminate"`
	RefusalCode       int             `yaml:"refusal_code"` // 0: 403
	RatingGroup       *uint32         `yaml:"rating_group"`
	ServiceIdentifier *uint32         `yaml:"service_identifier"`
	ChargeVoicemail   bool            `yaml:"charge_voicemail"`
}

// ChargingSettings are the typed settings of the charging module.
type ChargingSettings struct {
	Ro                     ro.Config
	RatingGroup, ServiceID *uint32
	// RefusalCode answers a caller who pays and whom the OCS refuses: 403 or 603.
	RefusalCode int
	// Voicemail: calls forwarded to voicemail are charged too.
	Voicemail bool
}

// settings returns nil when the module is off.
func (c ChargingConfig) settings(d config.Diameter) (*ChargingSettings, error) {
	if !c.Enabled {
		return nil, nil
	}
	fh, ok := map[string]ro.FailureHandling{"terminate": ro.Terminate, "continue": ro.Continue,
		"retry_and_terminate": ro.RetryAndTerminate}[c.FailureHandling]
	if !ok {
		return nil, errors.New("charging.failure_handling must be terminate, continue or retry_and_terminate")
	}
	code := c.RefusalCode
	switch code {
	case 0:
		code = codeForbidden
	case codeForbidden, codeBarred:
	default:
		return nil, errors.New("charging.refusal_code must be 403 or 603")
	}
	realm := c.OCS.Realm
	if realm == "" {
		realm = d.DestinationRealm
	}
	s := &ChargingSettings{RatingGroup: c.RatingGroup, ServiceID: c.ServiceIdentifier, Voicemail: c.ChargeVoicemail, RefusalCode: code,
		Ro: ro.Config{OriginHost: d.LocalFQDN, OriginRealm: d.LocalRealm, DestinationRealm: realm, DestinationHosts: c.OCS.Hosts,
			RequestTime: time.Duration(c.RequestTime), RenewBefore: time.Duration(c.RenewBefore),
			Tx: time.Duration(c.AnswerTimeout), RequestTimeout: time.Duration(c.LateAnswerTimeout), FailureHandling: fh}}
	if err := s.Ro.Validate(); err != nil {
		return nil, fmt.Errorf("charging: %w", err)
	}
	return s, nil
}

// XCAPConfig is the "xcap" section (docs/plans/m2.2-xcap.md).
type XCAPConfig struct {
	Enabled bool   `yaml:"enabled"`
	Listen  string `yaml:"listen"`
	// Root is the path of the XCAP root URI (RFC 4825 §6.1).
	Root        string          `yaml:"root"`
	ReadTimeout config.Duration `yaml:"read_timeout"`
	IdleTimeout config.Duration `yaml:"idle_timeout"`
	// MaxBodyBytes is the largest request body taken (larger: 413).
	MaxBodyBytes int64 `yaml:"max_body_bytes"`
	// AllowedSources are the address ranges requests may come from; others
	// get 403 (decision 4), with a login too.
	AllowedSources []string `yaml:"allowed_sources"`
	// Authentication is how phones prove who they are; read at start only.
	Authentication string        `yaml:"authentication" enum:"none,gba"`
	GBA            XCAPGBAConfig `yaml:"gba"`
	// GBAProbe is a lab switch: ut.Settings.GBAProbe.
	GBAProbe bool `yaml:"gba_probe"`
	Quirks   struct {
		// DocumentTypeForElements: roles/tas/quirks ElementPutType (iPhone).
		DocumentTypeForElements bool `yaml:"document_type_for_elements"`
		// NameInXUI: roles/tas/quirks XUI (iPhone).
		NameInXUI bool `yaml:"name_in_xui"`
	} `yaml:"quirks"`
}

// XCAPGBAConfig is the "gba" part of the "xcap" section: the phones' login with
// their SIM (docs/plans/xcap-auth.md step 4). It is read at start only.
type XCAPGBAConfig struct {
	// BSFRealm and BSFHost are where Zn requests go; empty: the realm of the
	// diameter section, and the realm's routing.
	BSFRealm      string          `yaml:"bsf_realm"`
	BSFHost       string          `yaml:"bsf_host"`
	AnswerTimeout config.Duration `yaml:"answer_timeout"`
	// UsersFrom tells whose settings a phone may use: ut.GBAConfig.Owners.
	UsersFrom string `yaml:"users_from" enum:"guss,sh"`
	// Service is the GAA service identifier asked for (TS 29.109 §6.3.1.4).
	Service   string `yaml:"service"`
	Algorithm string `yaml:"algorithm" enum:"MD5,SHA-256"`
	// AllowQopAuth is ut.GBAConfig.AllowAuth.
	AllowQopAuth bool `yaml:"allow_qop_auth"`
}

// gbaLogin reports whether phones log in with GBA.
func (c *Config) gbaLogin() bool { return c.XCAP.Enabled && c.XCAP.Authentication == "gba" }

// login makes the phones' login, or nil when xcap or its login is off.
func (c *Config) login(send zn.Sender, hss *sh.Client) (*ut.GBA, error) {
	if !c.gbaLogin() {
		return nil, nil
	}
	x := c.XCAP
	var errs []error
	if x.GBAProbe {
		errs = append(errs, errors.New("xcap.gba_probe and xcap.authentication gba exclude each other"))
	}
	g := ut.GBAConfig{Algorithm: digest.Algorithm(x.GBA.Algorithm), AllowAuth: x.GBA.AllowQopAuth}
	if g.Algorithm != digest.MD5 && g.Algorithm != digest.SHA256 {
		errs = append(errs, fmt.Errorf("xcap.gba.algorithm %q must be MD5 or SHA-256", x.GBA.Algorithm))
	}
	switch {
	case x.GBA.UsersFrom == "sh" && hss != nil:
		g.Owners = hss
	case x.GBA.UsersFrom != "guss" && x.GBA.UsersFrom != "sh":
		errs = append(errs, fmt.Errorf("xcap.gba.users_from %q must be guss or sh", x.GBA.UsersFrom))
	}
	realm := x.GBA.BSFRealm
	if realm == "" {
		realm = c.Diameter.DestinationRealm
	}
	keys, err := zn.New(zn.Config{OriginHost: c.Diameter.LocalFQDN, OriginRealm: c.Diameter.LocalRealm, DestinationRealm: realm,
		DestinationHost: x.GBA.BSFHost, Service: x.GBA.Service, AnswerTimeout: time.Duration(x.GBA.AnswerTimeout)}, send)
	if err != nil {
		errs = append(errs, fmt.Errorf("xcap.gba: %w", err))
	}
	g.Keys = keys
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return ut.NewGBA(g), nil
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
	Barring    BarringConfig        `yaml:"barring"`
	CW         CWConfig             `yaml:"communication_waiting"`
	Conference ConferenceConfig     `yaml:"conference"`
}

// ConferenceConfig is the "conference" part of the "mmtel" section (CONF,
// TS 24.605; docs/plans/m2.6-conference.md). It is read at start only.
type ConferenceConfig struct {
	Enabled bool `yaml:"enabled"`
	// MediaAddress is where the TAS sends and receives audio, on the ports
	// PortMin (even) to PortMax (odd), two for each party.
	MediaAddress string `yaml:"media_address"`
	PortMin      uint16 `yaml:"port_min"`
	PortMax      uint16 `yaml:"port_max"`
	// MaxParties counts the creator too.
	MaxParties int `yaml:"max_parties"`
	// EndWithCreator: TS 24.147 §5.3.2.7 rule 3 (true), or go on until the last
	// party leaves.
	EndWithCreator *bool           `yaml:"end_when_creator_leaves"`
	RingTime       config.Duration `yaml:"ring_time"`
	SessionExpires config.Duration `yaml:"session_expires"`
	JitterDelay    config.Duration `yaml:"jitter_delay"`
	JitterMax      config.Duration `yaml:"jitter_max"`
	RTPTimeout     config.Duration `yaml:"rtp_timeout"`
}

// settings returns nil when conferences are off. addr is our SIP address.
func (c ConferenceConfig) settings(addr netip.AddrPort, home string) (*conference.Settings, error) {
	if !c.Enabled {
		return nil, nil
	}
	var errs []error
	media, err := netip.ParseAddr(c.MediaAddress)
	if err != nil {
		errs = append(errs, fmt.Errorf("media_address: %w", err))
	}
	if c.EndWithCreator == nil {
		errs = append(errs, errors.New("end_when_creator_leaves must be true or false"))
	}
	if addr.Addr().IsUnspecified() {
		// Conference URIs name it.
		errs = append(errs, errors.New("sip.listen must be one address, not all"))
	}
	if errs == nil {
		s := &conference.Settings{
			// TS 23.003 §13.10 — "sip:mmtel@conf-factory.<home network domain>".
			Factory: sip.URI{Scheme: "sip", User: "mmtel", HasUser: true, Host: "conf-factory." + home},
			Addr:    addr,
			Media: mixer.Config{Address: media, PortMin: c.PortMin, PortMax: c.PortMax, JitterDelay: time.Duration(c.JitterDelay),
				JitterMax: time.Duration(c.JitterMax), RTPTimeout: time.Duration(c.RTPTimeout)},
			MaxParties: c.MaxParties, EndWithCreator: *c.EndWithCreator, SessionExpires: time.Duration(c.SessionExpires),
			RingTime: time.Duration(c.RingTime)}
		if err := s.Validate(); err != nil {
			errs = append(errs, err)
		} else {
			return s, nil
		}
	}
	return nil, fmt.Errorf("mmtel.conference: %w", errors.Join(errs...))
}

// CWConfig is the "communication_waiting" part of the "mmtel" section
// (TS 24.615; docs/plans/m2.5-cw-hold.md).
type CWConfig struct {
	// NotifyCaller: callers are told that their call is waiting, for users
	// whose operator part in the HSS does not say (TS 24.615 table 4.3.1.1;
	// left out: no, its default).
	NotifyCaller bool `yaml:"notify_caller"`
}

// BarringConfig is the "barring" part of the "mmtel" section: communication
// barring (TS 24.611; docs/plans/m2.4-barring.md).
type BarringConfig struct {
	// AuthorizedWhenAbsent: a user whose MMTEL data has no operator part for
	// incoming or outgoing barring may have it set (m2.4 decision 7, as
	// mmtel.cdiv.authorized_when_absent). TS 29.364 §7.2.11.2.1 only says how
	// the operator authorizes barring.
	AuthorizedWhenAbsent *bool `yaml:"authorized_when_absent"`
	// Emergency: destinations outgoing barring never bars (Emergency; m2.4
	// decision 8). Neither list may be empty.
	Emergency struct {
		Numbers []string `yaml:"numbers"`
		URNs    []string `yaml:"urns"`
	} `yaml:"emergency"`
	// HomeCountryCode is the home network's country code, without "+", and
	// InternationalPrefixes what is dialled before a country code when a
	// number arrives untranslated (Home; m2.4 decision 5).
	HomeCountryCode       string   `yaml:"home_country_code"`
	InternationalPrefixes []string `yaml:"international_prefixes"`
}

// BarringSettings are the checked BarringConfig.
type BarringSettings struct {
	AuthorizedWhenAbsent bool
	Emergency            Emergency
	Home                 Home
}

func (c BarringConfig) settings() (BarringSettings, error) {
	var s BarringSettings
	var errs []error
	if c.AuthorizedWhenAbsent == nil {
		errs = append(errs, errors.New("mmtel.barring.authorized_when_absent must be true or false"))
	} else {
		s.AuthorizedWhenAbsent = *c.AuthorizedWhenAbsent
	}
	digits := func(v string) bool { return v != "" && strings.Trim(v, "0123456789") == "" }
	// ITU-T E.164: a country code has one to three digits, the first not 0.
	if s.Home.CountryCode = strings.TrimSpace(c.HomeCountryCode); !digits(s.Home.CountryCode) ||
		len(s.Home.CountryCode) > 3 || s.Home.CountryCode[0] == '0' {
		errs = append(errs, errors.New(`mmtel.barring.home_country_code must be a country code without "+", in quotes`))
	}
	for i, v := range c.InternationalPrefixes {
		if v = strings.TrimSpace(v); !digits(v) {
			errs = append(errs, fmt.Errorf("mmtel.barring.international_prefixes[%d] must be digits, in quotes", i))
			continue
		}
		s.Home.InternationalPrefixes = append(s.Home.InternationalPrefixes, v)
	}
	for i, n := range c.Emergency.Numbers {
		n = strings.TrimSpace(n)
		if d := strings.TrimPrefix(n, "+"); d == "" || strings.Trim(d, "0123456789*#") != "" {
			errs = append(errs, fmt.Errorf("mmtel.barring.emergency.numbers[%d] must be digits, * or #", i))
			continue
		}
		s.Emergency.Numbers = append(s.Emergency.Numbers, n)
	}
	for i, u := range c.Emergency.URNs {
		u = strings.ToLower(strings.TrimSpace(u))
		if u != urnSOS && !strings.HasPrefix(u, urnSOS+".") {
			errs = append(errs, fmt.Errorf("mmtel.barring.emergency.urns[%d] must be urn:service:sos or a sub-service of it (RFC 5031)", i))
			continue
		}
		s.Emergency.URNs = append(s.Emergency.URNs, u)
	}
	if len(c.Emergency.Numbers) == 0 || len(c.Emergency.URNs) == 0 {
		// TS 24.611 §4.5.2.4.1: emergency calls are always allowed.
		errs = append(errs, errors.New("mmtel.barring.emergency.numbers and urns must list the emergency destinations: outgoing barring must never bar them"))
	}
	return s, errors.Join(errs...)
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
	Barring    BarringSettings
	// CWNotifyCaller is mmtel.communication_waiting.notify_caller.
	CWNotifyCaller bool
	// Conference is nil when conferences are off.
	Conference *conference.Settings
}

func (c MMTelConfig) settings(addr netip.AddrPort) (*MMTelSettings, error) {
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
	s.CWNotifyCaller = c.CW.NotifyCaller
	if s.Barring, err = c.Barring.settings(); err != nil {
		errs = append(errs, err)
	}
	if s.Conference, err = c.Conference.settings(addr, s.HomeDomain); err != nil {
		errs = append(errs, err)
	}
	return s, errors.Join(errs...)
}

// XCAPSettings returns the checked settings of the XCAP server; ok is false
// when it is off.
func (c *Config) XCAPSettings() (s ut.Settings, ok bool, err error) {
	x := c.XCAP
	if !x.Enabled {
		return ut.Settings{}, false, nil
	}
	var errs []error
	if !c.MMTel.Enabled {
		errs = append(errs, errors.New("xcap needs mmtel on: the settings are in the HSS"))
	}
	if _, err := netip.ParseAddrPort(x.Listen); err != nil {
		errs = append(errs, fmt.Errorf("xcap.listen: %w", err))
	}
	if !strings.HasPrefix(x.Root, "/") {
		errs = append(errs, errors.New("xcap.root must be a path starting with /"))
	}
	switch x.Authentication {
	case "", "none", "gba": // "": files from before the setting
	default:
		errs = append(errs, fmt.Errorf("xcap.authentication %q must be none or gba", x.Authentication))
	}
	if x.ReadTimeout <= 0 || x.IdleTimeout <= 0 {
		errs = append(errs, errors.New("xcap.read_timeout and xcap.idle_timeout must be positive"))
	}
	if x.MaxBodyBytes <= 0 {
		errs = append(errs, errors.New("xcap.max_body_bytes must be positive"))
	}
	s = ut.Settings{Root: x.Root, MaxBody: x.MaxBodyBytes, DocumentTypeForElements: x.Quirks.DocumentTypeForElements, NameInXUI: x.Quirks.NameInXUI, GBAProbe: x.GBAProbe,
		AnswerTimeout: time.Duration(c.MMTel.Sh.AnswerTimeout)}
	for i, v := range x.AllowedSources {
		p, err := config.ParsePrefix(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("xcap.allowed_sources[%d]: %w", i, err))
			continue
		}
		s.Allowed = append(s.Allowed, p)
	}
	if len(s.Allowed) == 0 {
		// Decision 4: no request without a range, with a login too.
		errs = append(errs, errors.New("xcap.allowed_sources must list the phones' address ranges"))
	}
	return s, true, errors.Join(errs...)
}

// RestartPaths are the settings put in use only at start (the rest apply when
// the file is saved or re-read): the common ones (Diameter among them), the
// DNS server, and whether the MMTel module (with its Sh client) exists.
var RestartPaths = append(slices.Clone(config.CommonRestart), "ims.dns_server", "mmtel.enabled", "mmtel.sh.answer_timeout", "mmtel.conference", "charging", "announcements",
	"xcap.enabled", "xcap.listen", "xcap.read_timeout", "xcap.idle_timeout", "xcap.authentication", "xcap.gba")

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
	if set.MMTel, err = c.MMTel.settings(set.Addr); err != nil {
		errs = append(errs, err)
	}
	if set.Announcements, err = c.Announcements.settings(set.Addr, set.warnAgent(), set.Timers); err != nil {
		errs = append(errs, err)
	}
	if set.USSD, err = c.USSD.settings(set.Addr); err != nil {
		errs = append(errs, err)
	}
	if set.USSD != nil && !c.Charging.Enabled && slices.ContainsFunc(set.USSD.Codes, func(v ussd.Code) bool { return v.Enabled && v.NeedsBalance() }) {
		errs = append(errs, errors.New("ussd: a code with {balance} asks the OCS: it needs charging.enabled: true"))
	}
	if set.Charging, err = c.Charging.settings(c.Diameter); err != nil {
		errs = append(errs, err)
	}
	if c.Charging.Enabled && len(c.Diameter.Peers) == 0 {
		errs = append(errs, errors.New("diameter.peers is required when charging is on"))
	}
	if set.MMTel != nil {
		d := c.Diameter
		if d.LocalFQDN == "" || d.LocalRealm == "" || d.DestinationRealm == "" || len(d.Peers) == 0 {
			errs = append(errs, errors.New("diameter: local_fqdn, local_realm, destination_realm and peers are required when mmtel is on (the users' settings are in the HSS)"))
		}
	}
	if c.Charging.Enabled && set.Addr.Addr().IsUnspecified() {
		// Contact and Record-Route name it.
		errs = append(errs, errors.New("charging needs sip.listen to be one address, not all"))
	}
	if (set.Numbering != nil || set.MMTel != nil || c.Charging.Enabled || c.Announcements.Enabled || c.USSD.Enabled) && len(set.Trusted) == 0 {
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
// Proxy-Require.
func (c *Config) ProxyConfig() proxy.Config {
	return proxy.Config{TimerC: time.Duration(c.Transactions.TimerC), Schemes: schemes}
}

// schemes are the Request-URI schemes taken (others get 416, RFC 3261 §16.3
// step 2): SIP, tel (TS 24.229 §5.7.1.7 handles tel URIs), and urn, for
// emergency service URNs (RFC 5031), which must pass (TS 24.611 §4.5.2.4.1).
var schemes = []string{"sip", "tel", "urn"}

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
	if _, _, err := c.XCAPSettings(); err != nil {
		errs = append(errs, err)
	}
	if _, err := c.login(nil, nil); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Diameter is what uses Diameter, each nil when off, and the connections all
// share (nil when nothing needs them). Start the pool to connect.
type Diameter struct {
	// Store holds the users' settings, with the Sh client behind it
	// (docs/plans/m2-sh.md; TS 29.329 §6: application 16777217): mmtel.
	Store *store.Store
	// OCS is the Ro client (RFC 4006: application 4): charging.
	OCS *ro.Client
	// GBA is the phones' login for XCAP, with the Zn client behind it
	// (TS 29.109 §5.2: application 16777220): xcap.authentication gba.
	GBA  *ut.GBA
	Pool *diameter.Pool
}

// NewDiameter creates it. The HSS's Sh-Notif reach the store, the OCS's
// requests the Ro client.
func (c *Config) NewDiameter(set *Settings, log *slog.Logger) (d Diameter, err error) {
	handle := map[uint32]diameter.RequestHandler{}
	var apps, base []uint32
	var hss *sh.Client
	if ms := set.MMTel; ms != nil {
		if hss, err = sh.New(sh.Config{Origin: sh.Origin{Host: c.Diameter.LocalFQDN, Realm: c.Diameter.LocalRealm,
			DestinationRealm: c.Diameter.DestinationRealm}, AnswerTimeout: ms.Sh.AnswerTimeout}, log); err != nil {
			return Diameter{}, err
		}
		apps, handle[sh.AppID] = append(apps, sh.AppID), hss.Handle
	}
	if set.Charging != nil {
		if d.OCS, err = ro.New(set.Charging.Ro, log); err != nil {
			return Diameter{}, err
		}
		base, handle[ro.AppID] = append(base, ro.AppID), d.OCS.Handle
	}
	if c.gbaLogin() {
		apps = append(apps, zn.AppID) // the BSF sends no requests
	}
	if len(apps)+len(base) == 0 {
		return Diameter{}, nil
	}
	if d.Pool, err = c.Diameter.NewPool(productName, apps, base, diameter.ByApplication(handle), log); err != nil {
		return Diameter{}, err
	}
	if hss != nil {
		hss.Attach(d.Pool)
		d.Store = store.New(hss, set.MMTel.CDIV.AuthorizedWhenAbsent, log)
		hss.OnNotify(d.Store.Notify)
	}
	if d.OCS != nil {
		d.OCS.Attach(d.Pool)
	}
	if d.GBA, err = c.login(d.Pool, hss); err != nil {
		return Diameter{}, err
	}
	return d, nil
}
