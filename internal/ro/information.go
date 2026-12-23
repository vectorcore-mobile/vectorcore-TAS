package ro

import (
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

// AVP codes of Service-Information, TS 32.299 table 7.2.0.1. All carry the
// V and M flags.
const (
	avpEventType              uint32 = 823
	avpSIPMethod              uint32 = 824
	avpRoleOfNode             uint32 = 829
	avpUserSessionID          uint32 = 830
	avpCallingPartyAddress    uint32 = 831
	avpCalledPartyAddress     uint32 = 832
	avpTimeStamps             uint32 = 833
	avpSIPRequestTimestamp    uint32 = 834
	avpSIPResponseTimestamp   uint32 = 835
	avpInterOperatorID        uint32 = 838
	avpOriginatingIOI         uint32 = 839
	avpTerminatingIOI         uint32 = 840
	avpIMSChargingIdentifier  uint32 = 841
	avpCauseCode              uint32 = 861
	avpNodeFunctionality      uint32 = 862
	avpServiceInformation     uint32 = 873
	avpIMSInformation         uint32 = 876
	avpCalledAssertedIdentity uint32 = 1250
	avpRequestedPartyAddress  uint32 = 1251
	avpAccessNetworkInfo      uint32 = 1263
	avpMMTelInformation       uint32 = 2030
	avpMMTelServiceType       uint32 = 2031
	avpServiceMode            uint32 = 2032
	avpNumberOfDiversions     uint32 = 2034
	avpAssociatedPartyAddress uint32 = 2035
	avpSupplementaryService   uint32 = 2048
	avpOutgoingSessionID      uint32 = 2320
	avpFromAddress            uint32 = 2708
	avpReasonHeader           uint32 = 3401
)

// nodeAS is Node-Functionality AS (TS 32.299 §7.2.113).
const nodeAS uint32 = 6

// Role is Role-Of-Node (TS 32.299 §7.2.177).
type Role uint32

const (
	RoleOriginating Role = 0
	RoleTerminating Role = 1
	RoleForwarding  Role = 2
)

// serviceCDIV is MMTel-SService-Type Communication Diversion (TS 32.299
// §7.2.111A).
const serviceCDIV uint32 = 6

// Diversion describes a forwarded call for the user who forwards it
// (Supplementary-Service, TS 32.299 §7.2.219).
type Diversion struct {
	Mode      uint32 // Service-Mode, TS 32.299 §7.2.193: 0 CFU, 1 CFB, 2 no reply, ...
	Count     uint32 // Number-Of-Diversions
	Forwarder string // Associated-Party-Address: SIP or tel URI
}

// Information is Service-Information for an IMS session handled by an AS
// (TS 32.299 §7.2.192; which field goes in which request: TS 32.260
// §6.3.1.2). An empty field is left out.
type Information struct {
	Method            string // of the SIP request behind this one
	Role              Role
	UserSessionID     string // Call-ID of the incoming side (§7.2.242)
	OutgoingSessionID string // Call-ID of the outgoing side (§7.2.128A)
	Calling           []string
	Called            string // Request-URI sent on (§7.2.32)
	Requested         string // Request-URI received; left out when it equals Called (§7.2.176)
	CalledAsserted    []string
	RequestAt         time.Time // SIP request
	ResponseAt        time.Time // and its response
	ICID              string
	OriginatingIOI    string
	TerminatingIOI    string
	AccessNetwork     []string // P-Access-Network-Info
	From              string
	Cause             *int32   // Cause-Code, TS 32.299 §7.2.35; Termination only
	Reasons           []string // Reason header fields (§7.2.164A); Termination only
	Diversion         *Diversion
}

// AVP builds Service-Information.
func (i Information) AVP() *codec.AVP {
	var ims []*codec.AVP
	text := func(code uint32, list ...string) {
		for _, v := range list {
			if v != "" {
				ims = append(ims, str(code, gpp, v))
			}
		}
	}
	if i.Method != "" {
		ims = append(ims, group(avpEventType, gpp, mand, str(avpSIPMethod, gpp, i.Method)))
	}
	ims = append(ims, u32(avpRoleOfNode, gpp, uint32(i.Role)), u32(avpNodeFunctionality, gpp, nodeAS))
	text(avpUserSessionID, i.UserSessionID)
	text(avpOutgoingSessionID, i.OutgoingSessionID)
	text(avpCallingPartyAddress, i.Calling...)
	text(avpCalledPartyAddress, i.Called)
	text(avpCalledAssertedIdentity, i.CalledAsserted...)
	if i.Requested != i.Called {
		text(avpRequestedPartyAddress, i.Requested)
	}
	var stamps []*codec.AVP
	if !i.RequestAt.IsZero() {
		stamps = append(stamps, timeAVP(avpSIPRequestTimestamp, gpp, i.RequestAt))
	}
	if !i.ResponseAt.IsZero() {
		stamps = append(stamps, timeAVP(avpSIPResponseTimestamp, gpp, i.ResponseAt))
	}
	if stamps != nil {
		ims = append(ims, group(avpTimeStamps, gpp, mand, stamps...))
	}
	var ioi []*codec.AVP
	if i.OriginatingIOI != "" {
		ioi = append(ioi, str(avpOriginatingIOI, gpp, i.OriginatingIOI))
	}
	if i.TerminatingIOI != "" {
		ioi = append(ioi, str(avpTerminatingIOI, gpp, i.TerminatingIOI))
	}
	if ioi != nil {
		ims = append(ims, group(avpInterOperatorID, gpp, mand, ioi...))
	}
	text(avpIMSChargingIdentifier, i.ICID)
	if i.Cause != nil {
		// Integer32: the same 32 bits, in two's complement.
		ims = append(ims, u32(avpCauseCode, gpp, uint32(*i.Cause)))
	}
	text(avpReasonHeader, i.Reasons...)
	text(avpAccessNetworkInfo, i.AccessNetwork...)
	text(avpFromAddress, i.From)

	kids := []*codec.AVP{group(avpIMSInformation, gpp, mand, ims...)}
	if d := i.Diversion; d != nil {
		sv := []*codec.AVP{u32(avpMMTelServiceType, gpp, serviceCDIV), u32(avpServiceMode, gpp, d.Mode),
			u32(avpNumberOfDiversions, gpp, d.Count)}
		if d.Forwarder != "" {
			sv = append(sv, str(avpAssociatedPartyAddress, gpp, d.Forwarder))
		}
		kids = append(kids, group(avpMMTelInformation, gpp, mand, group(avpSupplementaryService, gpp, mand, sv...)))
	}
	return group(avpServiceInformation, gpp, mand, kids...)
}
