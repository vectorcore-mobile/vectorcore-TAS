package sh

import (
	"bytes"
	"testing"
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

var origin = Origin{Host: "tas.ims.example.net", Realm: "ims.example.net", DestinationRealm: "epc.example.net"}

// wire encodes and decodes m, as the peer would send and receive it.
func wire(t *testing.T, m *codec.Message) *codec.Message {
	t.Helper()
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	out, err := codec.DecodeMessage(bytes.NewReader(b), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func avp(t *testing.T, m *codec.Message, code, vendor uint32) *codec.AVP {
	t.Helper()
	a := m.FindAVP(code, vendor)
	if a == nil {
		t.Fatalf("AVP %d missing", code)
	}
	return a
}

func u(t *testing.T, a *codec.AVP) uint32 {
	t.Helper()
	v, err := a.Uint32()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// common checks the parts every Sh request has (TS 29.329 §6.1.1, §6.1.3, §6.1.5).
func common(t *testing.T, m *codec.Message, cmd uint32, user string) {
	t.Helper()
	if !m.IsRequest() || m.Header.CommandCode != cmd || m.Header.AppID != AppID {
		t.Fatalf("header = %+v", m.Header)
	}
	if m.Header.Flags&codec.FlagProxiable == 0 {
		t.Error("PXY not set")
	}
	if m.AVPs[0].Code != codec.CodeSessionID {
		t.Error("Session-Id is not first (RFC 6733 §8.8)")
	}
	vsai, err := codec.DecodeGrouped(avp(t, m, codec.CodeVendorSpecificApplicationID, 0))
	if err != nil || len(vsai) != 2 || u(t, vsai[0]) != codec.Vendor3GPP || u(t, vsai[1]) != AppID {
		t.Errorf("Vendor-Specific-Application-Id = %v %v", vsai, err)
	}
	if u(t, avp(t, m, codec.CodeAuthSessionState, 0)) != codec.AuthSessionStateNoStateMaintained {
		t.Error("Auth-Session-State is not NO_STATE_MAINTAINED")
	}
	if s, _ := avp(t, m, codec.CodeDestinationRealm, 0).String(); s != "epc.example.net" {
		t.Errorf("Destination-Realm = %q", s)
	}
	if m.FindAVP(codec.CodeDestinationHost, 0) != nil {
		t.Error("Destination-Host sent without one configured")
	}
	if m.FindAVP(628, gpp) != nil {
		t.Error("Supported-Features sent")
	}
	ui := avp(t, m, avpUserIdentity, gpp)
	if ui.Flags&codec.FlagMandatory == 0 {
		t.Error("User-Identity M bit not set")
	}
	list, err := codec.DecodeGrouped(ui)
	if err != nil || len(list) != 1 || list[0].Code != avpPublicIdentity || string(list[0].Data) != user {
		t.Errorf("User-Identity = %v %v", list, err)
	}
	if u(t, avp(t, m, avpDataReference, gpp)) != 0 {
		t.Error("Data-Reference is not RepositoryData (0)")
	}
}

func TestNewUDR(t *testing.T) {
	m := wire(t, NewUDR(origin, "sip:+15550100@ims.example.net", "MMTEL-Services"))
	common(t, m, CmdUserData, "sip:+15550100@ims.example.net")
	if s, _ := avp(t, m, avpServiceIndication, gpp).String(); s != "MMTEL-Services" {
		t.Errorf("Service-Indication = %q", s)
	}
}

func TestDestinationHost(t *testing.T) {
	o := origin
	o.DestinationHost = "hss.epc.example.net"
	m := wire(t, NewUDR(o, "tel:+15550100", "MMTEL-Services"))
	if s, _ := avp(t, m, codec.CodeDestinationHost, 0).String(); s != "hss.epc.example.net" {
		t.Errorf("Destination-Host = %q", s)
	}
}

func TestNewPUR(t *testing.T) {
	data := []byte("<Sh-Data/>")
	m := wire(t, NewPUR(origin, "tel:+15550100", data))
	common(t, m, CmdProfileUpdate, "tel:+15550100")
	if !bytes.Equal(UserData(m), data) {
		t.Errorf("User-Data = %q", UserData(m))
	}
}

func TestNewSNR(t *testing.T) {
	exp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	m := wire(t, NewSNR(origin, "tel:+15550100", "MMTEL-Services", true, exp, true))
	common(t, m, CmdSubscribeNotifications, "tel:+15550100")
	if u(t, avp(t, m, avpSubsReqType, gpp)) != subscribe {
		t.Error("Subs-Req-Type is not Subscribe")
	}
	sdi := avp(t, m, avpSendDataIndication, gpp)
	if u(t, sdi) != userDataRequested || sdi.Flags&codec.FlagMandatory != 0 {
		t.Errorf("Send-Data-Indication = %v flags %x (M must not be set)", sdi.Data, sdi.Flags)
	}
	et := avp(t, m, avpExpiryTime, gpp)
	if et.Flags&codec.FlagMandatory != 0 {
		t.Error("Expiry-Time M bit set (table 6.3.1: must not)")
	}
	if got, ok := ExpiryTime(m); !ok || !got.Equal(exp) {
		t.Errorf("Expiry-Time = %v %v", got, ok)
	}

	m = wire(t, NewSNR(origin, "tel:+15550100", "MMTEL-Services", false, time.Time{}, false))
	if u(t, avp(t, m, avpSubsReqType, gpp)) != unsubscribe {
		t.Error("Subs-Req-Type is not Unsubscribe")
	}
	if m.FindAVP(avpExpiryTime, gpp) != nil || m.FindAVP(avpSendDataIndication, gpp) != nil {
		t.Error("optional AVPs sent")
	}
}

func TestTimeEras(t *testing.T) {
	// RFC 6733 §4.3.1 with RFC 4330 §3: after 2036-02-07 06:28:16 UTC the
	// value starts again from 0.
	for _, tm := range []time.Time{
		time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
		time.Date(2036, 2, 7, 6, 28, 15, 0, time.UTC),
		time.Date(2036, 2, 7, 6, 28, 16, 0, time.UTC),
		time.Date(2050, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		got, err := decodeTime(encodeTime(tm))
		if err != nil || !got.Equal(tm) {
			t.Errorf("%v → %v %v", tm, got, err)
		}
	}
}

func TestResultOf(t *testing.T) {
	ok := codec.NewRequest(CmdUserData, AppID).Add(u32(codec.CodeResultCode, 0, m, 2001)).Build()
	if r := ResultOf(ok); !r.Success() {
		t.Errorf("2001 = %v", r)
	}
	exp := codec.NewRequest(CmdUserData, AppID).Add(group(codec.CodeExperimentalResult, 0, m,
		u32(codec.CodeVendorID, 0, m, gpp), u32(codec.CodeExperimentalResultCode, 0, m, ErrorOutOfSync))).Build()
	if r := ResultOf(wire(t, exp)); !r.Is(ErrorOutOfSync) || r.Success() {
		t.Errorf("5105 = %v", r)
	}
	// Result-Code 5001 is DIAMETER_AVP_UNSUPPORTED, not USER_UNKNOWN.
	base := codec.NewRequest(CmdUserData, AppID).Add(u32(codec.CodeResultCode, 0, m, 5001)).Build()
	if r := ResultOf(base); r.Is(ErrorUserUnknown) {
		t.Error("Result-Code 5001 taken as DIAMETER_ERROR_USER_UNKNOWN")
	}
	if r := ResultOf(codec.NewRequest(CmdUserData, AppID).Build()); r != (Result{}) {
		t.Errorf("no result = %v", r)
	}
}

func pnr(user *codec.AVP, data []byte) *codec.Message {
	b := codec.NewRequest(CmdPushNotification, AppID).Add(
		str(codec.CodeSessionID, 0, m, "hss;1;2"),
		str(codec.CodeOriginHost, 0, m, "hss.epc.example.net"))
	if user != nil {
		b.Add(user)
	}
	if data != nil {
		b.Add(codec.NewOctetString(avpUserData, gpp, m, data))
	}
	b.Add(str(codec.CodeProxyInfo, 0, 0, "proxy"))
	return b.Build()
}

func TestReadPNR(t *testing.T) {
	data := []byte("<Sh-Data/>")
	impu := group(avpUserIdentity, gpp, m, str(avpPublicIdentity, gpp, m, "sip:a@ims.example.net"))
	p, err := ReadPNR(wire(t, pnr(impu, data)))
	if err != nil || p.User != "sip:a@ims.example.net" || p.MSISDN || !bytes.Equal(p.Data, data) {
		t.Errorf("PNR = %+v %v", p, err)
	}
	msisdn := group(avpUserIdentity, gpp, m, codec.NewOctetString(avpMSISDN, gpp, m, []byte("15550100")))
	if p, err := ReadPNR(wire(t, pnr(msisdn, data))); err != nil || !p.MSISDN || p.User != "15550100" {
		t.Errorf("PNR by MSISDN = %+v %v", p, err)
	}
	if _, err := ReadPNR(pnr(nil, data)); err == nil {
		t.Error("PNR without User-Identity accepted")
	}
	if _, err := ReadPNR(pnr(impu, nil)); err == nil {
		t.Error("PNR without User-Data accepted")
	}
	if _, err := ReadPNR(NewUDR(origin, "tel:+1", "x")); err != ErrNotPNR {
		t.Errorf("UDR read as PNR: %v", err)
	}
}

func TestNewPNA(t *testing.T) {
	req := wire(t, pnr(group(avpUserIdentity, gpp, m, str(avpPublicIdentity, gpp, m, "sip:a@b")), []byte("<Sh-Data/>")))
	a := wire(t, NewPNA(req, Result{Code: ErrorNoSubscriptionToData, Experimental: true}, "tas.ims.example.net", "ims.example.net"))
	if a.IsRequest() || a.Header.HopByHop != req.Header.HopByHop || a.Header.EndToEnd != req.Header.EndToEnd {
		t.Errorf("header = %+v", a.Header)
	}
	if a.AVPs[0].Code != codec.CodeSessionID {
		t.Error("Session-Id is not first")
	}
	if r := ResultOf(a); !r.Is(ErrorNoSubscriptionToData) {
		t.Errorf("result = %v", r)
	}
	if a.FindAVP(codec.CodeProxyInfo, 0) == nil {
		t.Error("Proxy-Info not copied")
	}
	if r := ResultOf(wire(t, NewPNA(req, Result{Code: ResultSuccess}, "h", "r"))); !r.Success() {
		t.Errorf("success = %v", r)
	}
}
