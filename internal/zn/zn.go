// Package zn is the NAF's side of the Zn reference point (TS 29.109 §5.2): it
// asks the BSF for the key a phone's login gave for this server.
package zn

import (
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
	"time"

	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/diameter/codec"
)

// AppID is Zn, and CmdBootstrappingInfo its command (TS 29.109 §5.2 step 1).
const (
	AppID                uint32 = 16777220
	CmdBootstrappingInfo uint32 = 310
)

// AVP codes, TS 29.109 table 6.1.
const (
	avpGBAUserSecSettings    uint32 = 400
	avpTransactionIdentifier uint32 = 401
	avpNAFID                 uint32 = 402
	avpGAAServiceIdentifier  uint32 = 403
	avpKeyExpiryTime         uint32 = 404
	avpMEKeyMaterial         uint32 = 405
	avpGBAType               uint32 = 410
)

// Experimental results, TS 29.109 §6.2.2.
const (
	errorNotAuthorized                uint32 = 5402
	errorTransactionIdentifierInvalid uint32 = 5403
)

const (
	m   = codec.FlagMandatory
	gpp = codec.Vendor3GPP
)

// Errors of Key.
var (
	// ErrUnknown: the B-TID is unknown to the BSF, or its login is over; the
	// phone must log in there again.
	ErrUnknown = errors.New("zn: the BSF does not know this login (5403)")
	// ErrNotAuthorized: the BSF gives this server no keys for this name.
	ErrNotAuthorized = errors.New("zn: the BSF gives this server no key for this name (5402): check the BSF's list of application servers")
	// ErrNoAnswer: the BSF was not reached.
	ErrNoAnswer = errors.New("zn: no answer from the BSF")
)

// Sender sends a request and waits for its answer; diameter.Pool is one.
type Sender interface {
	Request(ctx context.Context, m *codec.Message) (*codec.Message, error)
}

// Config holds the settings; DestinationHost and Service may be empty.
type Config struct {
	OriginHost, OriginRealm string
	DestinationRealm        string // the BSF's realm
	DestinationHost         string // the BSF; empty lets the realm route
	// Service is the GAA service identifier (GSID) asked for; empty: none.
	Service       string
	AnswerTimeout time.Duration
}

// Key is what the BSF knows of a login, for one server name.
type Key struct {
	KsNAF   []byte    // ME-Key-Material
	Expires time.Time // Key-ExpiryTime
	IMPI    string    // User-Name; empty when the BSF does not send it
	// Users are the public identities (uid) of the user security settings.
	Users []string
}

// Client asks the BSF.
type Client struct {
	cfg  Config
	send Sender
}

// New creates a Client that sends through s.
func New(cfg Config, s Sender) (*Client, error) {
	if cfg.OriginHost == "" || cfg.OriginRealm == "" || cfg.DestinationRealm == "" {
		return nil, errors.New("zn: origin host and realm and the BSF's realm are required")
	}
	if cfg.AnswerTimeout <= 0 {
		return nil, errors.New("zn: answer timeout must be positive")
	}
	return &Client{cfg: cfg, send: s}, nil
}

// uaHTTPDigest is the Ua security protocol identifier of HTTP Digest
// (TS 33.220 Annex H.3: 0x01,0x00,0x00,0x00,0x02).
var uaHTTPDigest = []byte{1, 0, 0, 0, 2}

// Key asks for the key of the login btid for HTTP Digest at the server name
// naf. TS 33.220 §4.5.2: NAF_Id is the FQDN and the Ua identifier.
func (c *Client) Key(ctx context.Context, btid, naf string) (Key, error) {
	b := codec.NewRequest(CmdBootstrappingInfo, AppID).Add(
		codec.NewString(codec.CodeSessionID, 0, m, codec.NewSessionID(c.cfg.OriginHost)),
		diameter.VendorSpecific(AppID),
		codec.NewUint32(codec.CodeAuthSessionState, 0, m, codec.AuthSessionStateNoStateMaintained),
		codec.NewString(codec.CodeOriginHost, 0, m, c.cfg.OriginHost),
		codec.NewString(codec.CodeOriginRealm, 0, m, c.cfg.OriginRealm),
		codec.NewString(codec.CodeDestinationRealm, 0, m, c.cfg.DestinationRealm))
	if c.cfg.DestinationHost != "" {
		b.Add(codec.NewString(codec.CodeDestinationHost, 0, m, c.cfg.DestinationHost))
	}
	if c.cfg.Service != "" {
		b.Add(codec.NewString(avpGAAServiceIdentifier, gpp, m, c.cfg.Service))
	}
	b.Add(codec.NewString(avpTransactionIdentifier, gpp, m, btid),
		codec.NewOctetString(avpNAFID, gpp, m, append([]byte(naf), uaHTTPDigest...)))
	ctx, cancel := context.WithTimeout(ctx, c.cfg.AnswerTimeout)
	defer cancel()
	a, err := c.send.Request(ctx, b.Build())
	if err != nil {
		return Key{}, fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	return readBIA(a)
}

// ntpEpoch: RFC 6733 §4.3.1, a Time counts seconds since 1900-01-01.
const ntpEpoch = 2208988800

// readBIA reads the answer (TS 29.109 §5.2 step 3).
func readBIA(a *codec.Message) (Key, error) {
	switch r := diameter.ResultOf(a); {
	case r.Is(errorTransactionIdentifierInvalid):
		return Key{}, ErrUnknown
	case r.Is(errorNotAuthorized):
		return Key{}, ErrNotAuthorized
	case !r.Success():
		return Key{}, fmt.Errorf("zn: the BSF answered %s", r)
	}
	// TS 29.109 §5.2: "If the NAF does not support the GBA-Type the NAF shall
	// stop processing the message". Absent is 3G GBA (0), §6.3.1.11.
	if t := a.FindAVP(avpGBAType, gpp); t != nil {
		if v, err := t.Uint32(); err != nil || v != 0 {
			return Key{}, fmt.Errorf("zn: the phone logged in with a GBA type not supported here (GBA-Type %d)", v)
		}
	}
	k := a.FindAVP(avpMEKeyMaterial, gpp)
	// TS 33.220 Annex B: Ks_NAF is the output of HMAC-SHA-256.
	if k == nil || len(k.Data) != 32 {
		return Key{}, errors.New("zn: the BSF's answer has no usable ME-Key-Material")
	}
	// TS 33.220 §4.4.6: the BSF tells the NAF the lifetime of the key.
	e := a.FindAVP(avpKeyExpiryTime, gpp)
	if e == nil || len(e.Data) != 4 {
		return Key{}, errors.New("zn: the BSF's answer has no usable Key-ExpiryTime")
	}
	out := Key{KsNAF: k.Data, Expires: ntpTime(binary.BigEndian.Uint32(e.Data))}
	if u := a.FindAVP(codec.CodeUserName, 0); u != nil {
		out.IMPI = string(u.Data)
	}
	if s := a.FindAVP(avpGBAUserSecSettings, gpp); s != nil {
		var err error
		if out.Users, err = users(s.Data); err != nil {
			return Key{}, err
		}
	}
	return out, nil
}

// ntpTime reads 32 bits of seconds. RFC 6733 §4.3.1: from 2036 on they start
// again at 0 (RFC 5905 §6); a value with the high bit clear is of that era.
func ntpTime(v uint32) time.Time {
	s := int64(v)
	if v < 1<<31 {
		s += 1 << 32
	}
	return time.Unix(s-ntpEpoch, 0)
}

// users reads the public identities of a ussList (TS 29.109 Annex A).
func users(doc []byte) ([]string, error) {
	var l struct {
		XMLName xml.Name `xml:"ussList"`
		USS     []struct {
			UIDs      []string `xml:"uids>uid"`
			KeyChoice string   `xml:"Extension>keyChoice"`
		} `xml:"uss"`
	}
	if err := xml.Unmarshal(doc, &l); err != nil {
		return nil, fmt.Errorf("zn: GBA-UserSecSettings: %w", err)
	}
	var out []string
	for _, u := range l.USS {
		// TS 24.109 §5.2.2.1: the NAF "shall use the indicated key type"; the
		// realm here asks for the key in the phone, never the one in the SIM.
		if strings.TrimSpace(u.KeyChoice) == "UICC-based-key" {
			return nil, errors.New("zn: the user security settings ask for a key in the SIM (GBA_U), not supported here")
		}
		for _, id := range u.UIDs {
			if id = strings.TrimSpace(id); id != "" {
				out = append(out, id)
			}
		}
	}
	return out, nil
}
