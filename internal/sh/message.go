// Package sh is the application server side of the Sh interface for
// repository data (transparent data): TS 29.328 V17.5.0 (procedures, Sh-Data)
// and TS 29.329 V17.0.0 (the Diameter application).
//
// This file builds and reads the messages. Only what an AS needs for
// repository data is here: User-Data-Request, Profile-Update-Request and
// Subscribe-Notifications-Request with Data-Reference RepositoryData (0), a
// User-Data-Request for a user's public identities, and
// the answer to Push-Notification-Request. Supported-Features are never sent:
// TS 29.229 §7.2 — a feature not indicated "shall not be used", so one
// Service-Indication and one Data-Reference go in each request.
package sh

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

// AppID is the Sh application (TS 29.329 §6).
const AppID uint32 = 16777217

// gpp is the vendor of the Sh AVPs (TS 29.329 §6).
const gpp = codec.Vendor3GPP

// Command codes, TS 29.329 table 6.1.1.
const (
	CmdUserData               uint32 = 306 // UDR/UDA
	CmdProfileUpdate          uint32 = 307 // PUR/PUA
	CmdSubscribeNotifications uint32 = 308 // SNR/SNA
	CmdPushNotification       uint32 = 309 // PNR/PNA
)

// AVP codes, TS 29.329 table 6.3.1.
const (
	avpPublicIdentity     uint32 = 601
	avpUserIdentity       uint32 = 700
	avpMSISDN             uint32 = 701
	avpUserData           uint32 = 702
	avpDataReference      uint32 = 703
	avpServiceIndication  uint32 = 704
	avpSubsReqType        uint32 = 705
	avpIdentitySet        uint32 = 708
	avpExpiryTime         uint32 = 709
	avpSendDataIndication uint32 = 710
)

// TS 29.329 §6.3.4 — Data-Reference RepositoryData.
const dataReferenceRepository uint32 = 0

// TS 29.329 §6.3.4 — Data-Reference IMSPublicIdentity, and §6.3.10 —
// Identity-Set ALL_IDENTITIES.
const (
	dataReferencePublicIdentity uint32 = 10
	allIdentities               uint32 = 0
)

// TS 29.329 §6.3.4 — Data-Reference MSISDN.
const dataReferenceMSISDN uint32 = 17

// TS 29.329 §6.3.6 — Subs-Req-Type.
const (
	subscribe   uint32 = 0
	unsubscribe uint32 = 1
)

// TS 29.329 §6.3.17 — Send-Data-Indication USER_DATA_REQUESTED.
const userDataRequested uint32 = 1

// Result codes the AS acts on. Experimental-Result values (TS 29.329 §6.2,
// TS 29.229 §6.2) are only meaningful with Vendor-Id 10415: Result.Experimental.
const (
	ResultSuccess = codec.DiameterSuccess // 2001, Result-Code

	ErrorUserUnknown           uint32 = 5001 // TS 29.229 §6.2.2.1
	ErrorIdentitiesDontMatch   uint32 = 5002 // TS 29.229 §6.2.2.2
	ErrorTooMuchData           uint32 = 5008 // TS 29.229 §6.2.2.8
	ErrorFeatureUnsupported    uint32 = 5011 // TS 29.229 §6.2.2.11
	ErrorUserDataNotRecognized uint32 = 5100 // TS 29.329 §6.2.2.1
	ErrorOperationNotAllowed   uint32 = 5101 // §6.2.2.2
	ErrorCannotBeRead          uint32 = 5102 // §6.2.2.3
	ErrorCannotBeModified      uint32 = 5103 // §6.2.2.4
	ErrorCannotBeNotified      uint32 = 5104 // §6.2.2.5
	ErrorOutOfSync             uint32 = 5105 // §6.2.2.7
	ErrorSubsDataAbsent        uint32 = 5106 // §6.2.2.9
	ErrorNoSubscriptionToData  uint32 = 5107 // §6.2.2.10
	UserDataNotAvailable       uint32 = 4100 // §6.2.3.1
	PriorUpdateInProgress      uint32 = 4101 // §6.2.3.2
)

// Result is the result of an answer.
type Result struct {
	Code         uint32
	Experimental bool // from Experimental-Result (Vendor-Id 10415)
}

// Success reports DIAMETER_SUCCESS.
func (r Result) Success() bool { return !r.Experimental && r.Code == ResultSuccess }

// Is reports the experimental result code c.
func (r Result) Is(c uint32) bool { return r.Experimental && r.Code == c }

func (r Result) String() string {
	if r.Experimental {
		return fmt.Sprintf("experimental %d", r.Code)
	}
	return fmt.Sprintf("%d", r.Code)
}

// ResultOf reads Result-Code, else Experimental-Result (RFC 6733 §7.6). The
// zero Result means the answer has neither.
func ResultOf(m *codec.Message) Result {
	if a := m.FindAVP(codec.CodeResultCode, 0); a != nil {
		v, _ := a.Uint32()
		return Result{Code: v}
	}
	if a := m.FindAVP(codec.CodeExperimentalResult, 0); a != nil {
		list, _ := codec.DecodeGrouped(a)
		var r Result
		for _, x := range list {
			switch x.Code {
			case codec.CodeVendorID:
				v, _ := x.Uint32()
				r.Experimental = v == gpp
			case codec.CodeExperimentalResultCode:
				r.Code, _ = x.Uint32()
			}
		}
		return r
	}
	return Result{}
}

// Origin names this AS and where its requests go.
type Origin struct {
	Host, Realm      string // Origin-Host, Origin-Realm
	DestinationRealm string // the HSS's realm
	DestinationHost  string // optional; empty lets the realm route
}

func u32(code, vendor uint32, flags byte, v uint32) *codec.AVP {
	return codec.NewUint32(code, vendor, flags, v)
}

func str(code, vendor uint32, flags byte, v string) *codec.AVP {
	return codec.NewString(code, vendor, flags, v)
}

func group(code, vendor uint32, flags byte, list ...*codec.AVP) *codec.AVP {
	a, _ := codec.NewGrouped(code, vendor, flags, list) // Encode has no error cases
	return a
}

const m = codec.FlagMandatory

// request starts an Sh request. TS 29.329 §6.1.1, §6.1.3, §6.1.5: Session-Id,
// Vendor-Specific-Application-Id (still required, §6.1 NOTE),
// Auth-Session-State, Origin-Host, Origin-Realm, [Destination-Host],
// Destination-Realm, then User-Identity.
func request(cmd uint32, o Origin, user string) *codec.Builder {
	b := codec.NewRequest(cmd, AppID).Add(
		str(codec.CodeSessionID, 0, m, codec.NewSessionID(o.Host)),
		group(codec.CodeVendorSpecificApplicationID, 0, m,
			u32(codec.CodeVendorID, 0, m, gpp),
			u32(codec.CodeAuthApplicationID, 0, m, AppID)),
		// TS 29.229 §6.1 (Sh by TS 29.329 §6) — NO_STATE_MAINTAINED.
		u32(codec.CodeAuthSessionState, 0, m, codec.AuthSessionStateNoStateMaintained),
		str(codec.CodeOriginHost, 0, m, o.Host),
		str(codec.CodeOriginRealm, 0, m, o.Realm))
	if o.DestinationHost != "" {
		b.Add(str(codec.CodeDestinationHost, 0, m, o.DestinationHost))
	}
	b.Add(str(codec.CodeDestinationRealm, 0, m, o.DestinationRealm),
		// TS 29.329 §6.3.1 — User-Identity holds a Public-Identity; both M, V.
		group(avpUserIdentity, gpp, m, str(avpPublicIdentity, gpp, m, user)))
	return b
}

// NewUDR is Sh-Pull of one Service-Indication (TS 29.328 §6.1.1; TS 29.329
// §6.1.1). TS 29.328 table 7.6.1: RepositoryData is read by IMS Public
// User Identity or PSI with the Service-Indication.
func NewUDR(o Origin, user, serviceIndication string) *codec.Message {
	return request(CmdUserData, o, user).Add(
		str(avpServiceIndication, gpp, m, serviceIndication),
		u32(avpDataReference, gpp, m, dataReferenceRepository)).Build()
}

// NewBelongs is an Sh-Pull whose result tells whether the private identity
// impi belongs to user: TS 29.328 §6.1.1.1 step 2a, "Check if the Private
// Identity (if received) corresponds to IMPU ... If not,
// Experimental-Result-Code shall be set to
// DIAMETER_ERROR_IDENTITIES_DONT_MATCH". It asks for the MSISDN because the
// access key of that data may hold a Private Identity (table 7.6.1); that of
// repository data does not.
func NewBelongs(o Origin, user, impi string) *codec.Message {
	return request(CmdUserData, o, user).Add(
		str(codec.CodeUserName, 0, m, impi),
		u32(avpDataReference, gpp, m, dataReferenceMSISDN)).Build()
}

// NewIdentities is an Sh-Pull of all public identities of the subscriber that
// user belongs to (TS 29.328 §7.6.2).
func NewIdentities(o Origin, user string) *codec.Message {
	return request(CmdUserData, o, user).Add(
		// TS 29.329 table 6.3.1: Identity-Set V, M must not be set.
		u32(avpIdentitySet, gpp, 0, allIdentities),
		u32(avpDataReference, gpp, m, dataReferencePublicIdentity)).Build()
}

// NewPUR is Sh-Update (TS 29.328 §6.1.2; TS 29.329 §6.1.3). shData is a
// complete Sh-Data document (EncodeUpdate).
func NewPUR(o Origin, user string, shData []byte) *codec.Message {
	return request(CmdProfileUpdate, o, user).Add(
		u32(avpDataReference, gpp, m, dataReferenceRepository),
		codec.NewOctetString(avpUserData, gpp, m, shData)).Build()
}

// NewSNR is Sh-Subs-Notif for one Service-Indication (TS 29.328 §6.1.3;
// TS 29.329 §6.1.5). expiry zero asks for no Expiry-Time; sendData asks for
// the data in the answer (Send-Data-Indication).
func NewSNR(o Origin, user, serviceIndication string, on bool, expiry time.Time, sendData bool) *codec.Message {
	b := request(CmdSubscribeNotifications, o, user).Add(
		str(avpServiceIndication, gpp, m, serviceIndication))
	if sendData {
		// TS 29.329 table 6.3.1: Send-Data-Indication V, M must not be set.
		b.Add(u32(avpSendDataIndication, gpp, 0, userDataRequested))
	}
	req := subscribe
	if !on {
		req = unsubscribe
	}
	b.Add(u32(avpSubsReqType, gpp, m, req),
		u32(avpDataReference, gpp, m, dataReferenceRepository))
	if !expiry.IsZero() {
		// TS 29.329 table 6.3.1: Expiry-Time V, M must not be set.
		b.Add(codec.NewOctetString(avpExpiryTime, gpp, 0, encodeTime(expiry)))
	}
	return b.Build()
}

// UserData returns the User-Data AVP (an Sh-Data document), or nil.
func UserData(msg *codec.Message) []byte {
	if a := msg.FindAVP(avpUserData, gpp); a != nil {
		return a.Data
	}
	return nil
}

// ExpiryTime returns the Expiry-Time AVP of an SNA. TS 29.328 §6.1.3.1 step 4:
// none means an unlimited subscription.
func ExpiryTime(msg *codec.Message) (time.Time, bool) {
	a := msg.FindAVP(avpExpiryTime, gpp)
	if a == nil {
		return time.Time{}, false
	}
	t, err := decodeTime(a.Data)
	return t, err == nil
}

// PNR is a Push-Notification-Request (TS 29.329 §6.1.7).
type PNR struct {
	User   string // User-Identity: Public-Identity, else MSISDN
	MSISDN bool   // User is an MSISDN
	Data   []byte // User-Data
}

// ErrNotPNR means the message is not a Sh Push-Notification-Request.
var ErrNotPNR = errors.New("sh: not a Push-Notification-Request")

// ReadPNR reads a Push-Notification-Request.
func ReadPNR(msg *codec.Message) (PNR, error) {
	if !msg.IsRequest() || msg.Header.AppID != AppID || msg.Header.CommandCode != CmdPushNotification {
		return PNR{}, ErrNotPNR
	}
	var p PNR
	if a := msg.FindAVP(avpUserIdentity, gpp); a != nil {
		list, err := codec.DecodeGrouped(a)
		if err != nil {
			return PNR{}, fmt.Errorf("sh: User-Identity: %w", err)
		}
		for _, x := range list {
			if x.VendorID != gpp {
				continue
			}
			switch x.Code {
			case avpPublicIdentity:
				p.User, p.MSISDN = string(x.Data), false
			case avpMSISDN:
				if p.User == "" {
					p.User, p.MSISDN = string(x.Data), true
				}
			}
		}
	}
	if p.User == "" {
		return PNR{}, errors.New("sh: PNR without a User-Identity")
	}
	p.Data = UserData(msg)
	if p.Data == nil {
		return PNR{}, errors.New("sh: PNR without User-Data")
	}
	return p, nil
}

// NewPNA answers a PNR with r (TS 29.328 table 6.1.4.1.1 lists the codes).
// TS 29.329 §6.1.8: Session-Id, Vendor-Specific-Application-Id, the result,
// Auth-Session-State, Origin-Host, Origin-Realm; Proxy-Info is copied
// (RFC 6733 §6.2).
func NewPNA(req *codec.Message, r Result, host, realm string) *codec.Message {
	b := codec.NewAnswer(req)
	if a := req.FindAVP(codec.CodeSessionID, 0); a != nil {
		b.Add(a)
	}
	b.Add(group(codec.CodeVendorSpecificApplicationID, 0, m,
		u32(codec.CodeVendorID, 0, m, gpp),
		u32(codec.CodeAuthApplicationID, 0, m, AppID)))
	if r.Experimental {
		b.Add(group(codec.CodeExperimentalResult, 0, m,
			u32(codec.CodeVendorID, 0, m, gpp),
			u32(codec.CodeExperimentalResultCode, 0, m, r.Code)))
	} else {
		b.Add(u32(codec.CodeResultCode, 0, m, r.Code))
	}
	b.Add(u32(codec.CodeAuthSessionState, 0, m, codec.AuthSessionStateNoStateMaintained),
		str(codec.CodeOriginHost, 0, m, host),
		str(codec.CodeOriginRealm, 0, m, realm))
	b.Add(req.FindAVPs(codec.CodeProxyInfo, 0)...)
	return b.Build()
}

// RFC 6733 §4.3.1 — Time: seconds since 1900-01-01 UTC in four octets (NTP).
// The value overflows on 2036-02-07 06:28:16 UTC; the SNTP procedure that
// extends it to 2104 "MUST be supported": with the top bit clear the time is
// counted from that moment (RFC 4330 §3). Encoding wraps the same way.
const ntpOffset = 2208988800

func encodeTime(t time.Time) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(t.Unix()+ntpOffset))
	return b
}

func decodeTime(b []byte) (time.Time, error) {
	if len(b) != 4 {
		return time.Time{}, fmt.Errorf("sh: Time of %d octets", len(b))
	}
	s := int64(binary.BigEndian.Uint32(b))
	if s < 1<<31 {
		s += 1 << 32
	}
	return time.Unix(s-ntpOffset, 0).UTC(), nil
}
