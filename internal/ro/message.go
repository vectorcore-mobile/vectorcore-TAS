// Package ro is the client side of online charging over Ro: Diameter credit
// control for sessions (RFC 4006, as TS 32.299 V17.1.0 §6.3 to §6.5 uses it).
//
// message.go builds and reads the messages, information.go builds
// Service-Information, session.go runs one charged session. Only sessions
// charged by time are here (SCUR with CC-Time: TS 32.260 §5.1.14, "IMS
// charging only supports duration based charging"). It knows nothing of SIP.
package ro

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

// AppID is Diameter credit control (RFC 4006 §1.3). It has no vendor.
const AppID uint32 = 4

const gpp = codec.Vendor3GPP

// Commands.
const (
	CmdCreditControl uint32 = 272 // CCR/CCA, RFC 4006 §3
	CmdReAuth        uint32 = 258 // RAR/RAA, RFC 6733 §8.3
	CmdAbortSession  uint32 = 274 // ASR/ASA, RFC 6733 §8.5
)

// AVP codes: RFC 4006 §8, TS 32.299 table 7.2.0.1 for the vendor's; the last
// two are RFC 6733 §8.21 and §8.15.
const (
	avpCCRequestNumber    uint32 = 415
	avpCCRequestType      uint32 = 416
	avpCCSessionFailover  uint32 = 418
	avpCCTime             uint32 = 420
	avpFailureHandling    uint32 = 427
	avpFinalUnit          uint32 = 430
	avpGrantedUnit        uint32 = 431
	avpRatingGroup        uint32 = 432
	avpRequestedUnit      uint32 = 437
	avpServiceIdentifier  uint32 = 439
	avpSubscriptionID     uint32 = 443
	avpSubscriptionIDData uint32 = 444
	avpUsedUnit           uint32 = 446
	avpValidityTime       uint32 = 448
	avpSubscriptionIDType uint32 = 450
	avpMultipleIndicator  uint32 = 455
	avpMultipleServices   uint32 = 456
	avpUserEquipment      uint32 = 458
	avpUserEquipmentType  uint32 = 459
	avpUserEquipmentValue uint32 = 460
	avpServiceContextID   uint32 = 461
	avpTimeQuotaThreshold uint32 = 868 // TS 32.299 §7.2.229
	avpReportingReason    uint32 = 872 // TS 32.299 §7.2.175
	avpEventTimestamp     uint32 = 55
	avpTerminationCause   uint32 = 295
)

// RequestType is CC-Request-Type (RFC 4006 §8.3).
type RequestType uint32

const (
	Initial     RequestType = 1
	Update      RequestType = 2
	Termination RequestType = 3
	Event       RequestType = 4 // one time event (§6): only the balance enquiry
)

func (t RequestType) String() string {
	switch t {
	case Initial:
		return "INITIAL"
	case Update:
		return "UPDATE"
	case Termination:
		return "TERMINATION"
	case Event:
		return "EVENT"
	}
	return strconv.FormatUint(uint64(t), 10)
}

// TerminationCause is Termination-Cause (RFC 6733 §8.15; the values are in
// the IANA registry, first defined in RFC 3588 §8.15).
type TerminationCause uint32

const (
	CauseLogout             TerminationCause = 1 // the user ended it
	CauseServiceNotProvided TerminationCause = 2 // the user left before the answer
	CauseBadAnswer          TerminationCause = 3 // the answer was not understood
	CauseAdministrative     TerminationCause = 4 // not granted, or an Abort-Session-Request
	CauseLinkBroken         TerminationCause = 5 // the user was lost
)

// unsupportedUnits are the unit types of Granted-Service-Unit other than
// CC-Time (RFC 4006 §8.22 to §8.26): CC-Money, CC-Total-Octets,
// CC-Input-Octets, CC-Output-Octets, CC-Service-Specific-Units.
var unsupportedUnits = []uint32{413, 421, 412, 414, 417}

// reason is Reporting-Reason (TS 32.299 §7.2.175).
type reason uint32

const (
	reasonThreshold    reason = 0
	reasonFinal        reason = 2
	reasonExhausted    reason = 3
	reasonValidityTime reason = 4
	reasonForced       reason = 7 // Re-Auth-Request
)

// inUnits reports whether the reason goes in Used-Service-Unit; the others
// go beside it, in Multiple-Services-Credit-Control (§7.2.175).
func (r reason) inUnits() bool { return r == reasonThreshold || r == reasonExhausted }

// Result codes the client acts on.
const (
	ResultLoopDetected          uint32 = 3005 // RFC 6733 §7.1.3
	ResultServiceDenied         uint32 = 4010 // RFC 4006 §9.1
	ResultNotApplicable         uint32 = 4011
	ResultCreditLimit           uint32 = 4012
	ResultUnknownSession        uint32 = 5002 // RFC 6733 §7.1.5
	ResultAuthorizationRejected uint32 = 5003 // TS 32.299 §6.5.5
	ResultUserUnknown           uint32 = 5030 // RFC 4006 §9.2
	ResultRatingFailed          uint32 = 5031
	resultLimitedSuccess        uint32 = 2002 // RFC 6733 §7.1.2
)

// FailureHandling is Credit-Control-Failure-Handling (RFC 4006 §8.14).
type FailureHandling uint32

const (
	Terminate         FailureHandling = 0
	Continue          FailureHandling = 1
	RetryAndTerminate FailureHandling = 2
)

// SubscriptionType is Subscription-Id-Type (RFC 4006 §8.47).
type SubscriptionType uint32

const (
	SubscriptionE164   SubscriptionType = 0 // digits, no "+"
	SubscriptionIMSI   SubscriptionType = 1
	SubscriptionSIPURI SubscriptionType = 2
)

// Subscription names the charged user (Subscription-Id).
type Subscription struct {
	Type SubscriptionType
	Data string
}

// Service says who is charged for what; it is the same in every request of a
// session.
type Service struct {
	// ContextID is Service-Context-Id, e.g. "17.32260@3gpp.org" (TS 32.299
	// §7.1.12).
	ContextID     string
	Subscriptions []Subscription
	// RatingGroup and ServiceID are optional (RFC 4006 §8.29, §8.28).
	RatingGroup, ServiceID *uint32
	// Equipment is the device's IMEISV (16 digits) or IMEI (15), or "".
	// TS 32.299 §7.1.17 — for IMS it is sent as type IMEISV (0), decimal
	// digits.
	Equipment string
}

func (s Service) validate() error {
	if s.ContextID == "" || len(s.Subscriptions) == 0 {
		return errors.New("ro: a service context and a subscription are required")
	}
	return nil
}

// ccr is one Credit-Control-Request.
type ccr struct {
	sessionID   string
	typ         RequestType
	number      uint32
	at          time.Time
	requested   *uint32 // seconds
	used        *uint32
	reason      *reason          // why used is reported
	cause       TerminationCause // Termination only
	information *codec.AVP
}

const mand = codec.FlagMandatory

func u32(code, vendor, v uint32) *codec.AVP { return codec.NewUint32(code, vendor, mand, v) }

func str(code, vendor uint32, v string) *codec.AVP { return codec.NewString(code, vendor, mand, v) }

// group makes a Grouped AVP. NewGrouped only fails when a child cannot be
// encoded, and the children made here always can.
func group(code, vendor uint32, flags byte, kids ...*codec.AVP) *codec.AVP {
	g, _ := codec.NewGrouped(code, vendor, flags, kids)
	return g
}

// ntpEpoch is 1900-01-01 in Unix seconds.
const ntpEpoch = -2208988800

// timeAVP is an AVP of type Time (RFC 6733 §4.3.1): the seconds of an NTP
// timestamp, whose 32 bits start again in 2036.
func timeAVP(code, vendor uint32, t time.Time) *codec.AVP {
	return u32(code, vendor, uint32(t.Unix()-ntpEpoch))
}

// message builds the request (TS 32.299 §6.4.2). Units go only inside
// Multiple-Services-Credit-Control (table 6.4.2.1). Destination-Host is left
// out when host is "" (OC in the same table).
func (r ccr) message(cfg Config, host string, sv Service) *codec.Message {
	b := codec.NewRequest(CmdCreditControl, AppID).Add(
		str(codec.CodeSessionID, 0, r.sessionID),
		str(codec.CodeOriginHost, 0, cfg.OriginHost),
		str(codec.CodeOriginRealm, 0, cfg.OriginRealm),
		str(codec.CodeDestinationRealm, 0, cfg.DestinationRealm))
	if host != "" {
		b.Add(str(codec.CodeDestinationHost, 0, host))
	}
	b.Add(
		u32(codec.CodeAuthApplicationID, 0, AppID),
		str(avpServiceContextID, 0, sv.ContextID),
		u32(avpCCRequestType, 0, uint32(r.typ)),
		u32(avpCCRequestNumber, 0, r.number),
		u32(codec.CodeOriginStateID, 0, codec.OriginStateID()),
		timeAVP(avpEventTimestamp, 0, r.at))
	for _, x := range sv.Subscriptions {
		b.Add(group(avpSubscriptionID, 0, mand,
			u32(avpSubscriptionIDType, 0, uint32(x.Type)), str(avpSubscriptionIDData, 0, x.Data)))
	}
	if r.typ == Termination {
		b.Add(u32(avpTerminationCause, 0, uint32(r.cause)))
	}
	if r.typ == Event {
		// Nothing is asked for but the balance: no units, no service.
		return b.Add(u32(avpRequestedAction, 0, checkBalance)).Build()
	}
	// RFC 4006 §8.40 — MULTIPLE_SERVICES_SUPPORTED (1).
	b.Add(u32(avpMultipleIndicator, 0, 1))
	var ms []*codec.AVP
	if r.requested != nil {
		ms = append(ms, group(avpRequestedUnit, 0, mand, u32(avpCCTime, 0, *r.requested)))
	}
	if r.used != nil {
		used := []*codec.AVP{u32(avpCCTime, 0, *r.used)}
		if r.reason != nil {
			why := u32(avpReportingReason, gpp, uint32(*r.reason))
			if r.reason.inUnits() {
				used = append(used, why)
			} else {
				ms = append(ms, why)
			}
		}
		ms = append(ms, group(avpUsedUnit, 0, mand, used...))
	}
	if sv.ServiceID != nil {
		ms = append(ms, u32(avpServiceIdentifier, 0, *sv.ServiceID))
	}
	if sv.RatingGroup != nil {
		ms = append(ms, u32(avpRatingGroup, 0, *sv.RatingGroup))
	}
	b.Add(group(avpMultipleServices, 0, mand, ms...))
	if sv.Equipment != "" {
		// RFC 4006 §8 table — the M bit may be left off these.
		b.Add(group(avpUserEquipment, 0, 0,
			codec.NewUint32(avpUserEquipmentType, 0, 0, 0),
			codec.NewString(avpUserEquipmentValue, 0, 0, sv.Equipment)))
	}
	if r.information != nil {
		b.Add(r.information)
	}
	return b.Build()
}

// Answer is what the client needs of a Credit-Control-Answer.
type Answer struct {
	Result uint32 // Result-Code, or the code in Experimental-Result
	// ServiceResult is the Result-Code inside
	// Multiple-Services-Credit-Control, 0 when absent.
	ServiceResult uint32
	Granted       *uint32       // seconds; nil: no time in the answer
	Final         bool          // Final-Unit-Indication
	Validity      time.Duration // Validity-Time; 0: none
	Threshold     time.Duration // Time-Quota-Threshold; 0: none
	Failure       *FailureHandling
	Failover      bool // CC-Session-Failover FAILOVER_SUPPORTED
}

func success(code uint32) bool { return code/1000 == 2 }

// ReadAnswer reads a Credit-Control-Answer. An error means an incorrect
// answer; Failure and Failover are then not read either.
func ReadAnswer(m *codec.Message) (Answer, error) {
	if m.IsRequest() || m.Header.CommandCode != CmdCreditControl {
		return Answer{}, errors.New("ro: not a Credit-Control-Answer")
	}
	var a Answer
	var err error
	num := func(x *codec.AVP) uint32 {
		v, e := x.Uint32()
		if e != nil {
			err = errors.Join(err, e)
		}
		return v
	}
	kids := func(x *codec.AVP) []*codec.AVP {
		list, e := codec.DecodeGrouped(x)
		if e != nil {
			err = errors.Join(err, e)
		}
		return list
	}
	if x := m.FindAVP(codec.CodeResultCode, 0); x != nil {
		a.Result = num(x)
	} else if x := m.FindAVP(codec.CodeExperimentalResult, 0); x != nil {
		for _, k := range kids(x) {
			if k.Code == codec.CodeExperimentalResultCode {
				a.Result = num(k)
			}
		}
	}
	if x := m.FindAVP(avpFailureHandling, 0); x != nil {
		if v := FailureHandling(num(x)); v <= RetryAndTerminate {
			a.Failure = &v
		}
	}
	if x := m.FindAVP(avpCCSessionFailover, 0); x != nil {
		a.Failover = num(x) == 1
	}
	// One service is asked for, so one instance is read. Tariff-Time-Change
	// is not supported: TS 32.299 §6.3.7.2 — the OCS may handle a tariff
	// change with Validity-Time instead.
	if x := m.FindAVP(avpMultipleServices, 0); x != nil {
		for _, k := range kids(x) {
			if k.VendorID == gpp && k.Code == avpTimeQuotaThreshold {
				a.Threshold = time.Duration(num(k)) * time.Second
			}
			if k.VendorID != 0 {
				continue
			}
			switch k.Code {
			case codec.CodeResultCode:
				a.ServiceResult = num(k)
			case avpValidityTime:
				a.Validity = time.Duration(num(k)) * time.Second
			case avpFinalUnit:
				// Every action ends the call: RFC 4006 §5.6.1 — TERMINATE is
				// "the default handling applicable whenever the credit-control
				// client receives an unsupported Final-Unit-Action value".
				a.Final = true
			case avpGrantedUnit:
				for _, g := range kids(k) {
					switch {
					case g.VendorID != 0:
					case g.Code == avpCCTime:
						v := num(g)
						a.Granted = &v
					case slices.Contains(unsupportedUnits, g.Code):
						// RFC 4006 §8.17 — the client "must treat unknown or
						// unsupported unit types in the answer message as an
						// incorrect CCA answer".
						err = errors.Join(err, fmt.Errorf("unit type %d granted, only time is supported", g.Code))
					}
				}
			}
		}
	}
	if err != nil {
		return Answer{}, fmt.Errorf("ro: answer: %w", err)
	}
	if a.Result == 0 {
		return Answer{}, errors.New("ro: answer without a result")
	}
	return a, nil
}

func text(m *codec.Message, code uint32) string {
	if a := m.FindAVP(code, 0); a != nil {
		return string(a.Data)
	}
	return ""
}
