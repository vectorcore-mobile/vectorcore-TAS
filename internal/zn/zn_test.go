package zn

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/diameter/codec"
)

const (
	naf  = "xcap.ims.mnc001.mcc001.pub.3gppnetwork.org"
	btid = "EREREREREREREREREREREQ==@bsf.mnc001.mcc001.pub.3gppnetwork.org"
	list = `<ussList xmlns="urn:3gpp:gba:GBAGUSSSchema-R9:2010-02"><uss id="0" type="0"><uids><uid>sip:+15550100001@ims.example.net</uid><uid> tel:+15550100001 </uid></uids><flags/></uss></ussList>`
)

type sender func(ctx context.Context, m *codec.Message) (*codec.Message, error)

func (f sender) Request(ctx context.Context, m *codec.Message) (*codec.Message, error) {
	return f(ctx, m)
}

var end = time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)

func bia(change map[uint32]*codec.AVP) *codec.Message {
	all := map[uint32]*codec.AVP{
		codec.CodeResultCode: codec.NewUint32(codec.CodeResultCode, 0, m, 2001),
		codec.CodeUserName:   codec.NewString(codec.CodeUserName, 0, m, "impi@x"),
		avpMEKeyMaterial:     codec.NewOctetString(avpMEKeyMaterial, gpp, m, bytes.Repeat([]byte{7}, 32)),
		avpKeyExpiryTime:     codec.NewOctetString(avpKeyExpiryTime, gpp, m, binary.BigEndian.AppendUint32(nil, uint32(end.Unix()+ntpEpoch))),
	}
	for k, v := range change {
		all[k] = v
	}
	b := codec.NewAnswer(codec.NewRequest(CmdBootstrappingInfo, AppID).Build())
	for _, v := range all {
		if v != nil {
			b.Add(v)
		}
	}
	return b.Build()
}

func TestKey(t *testing.T) {
	var req *codec.Message
	c, err := New(Config{OriginHost: "tas.x", OriginRealm: "x", DestinationRealm: "y", DestinationHost: "bsf.y", Service: "0", AnswerTimeout: time.Second},
		sender(func(ctx context.Context, m *codec.Message) (*codec.Message, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("no deadline")
			}
			req = m
			return bia(map[uint32]*codec.AVP{avpGBAUserSecSettings: codec.NewString(avpGBAUserSecSettings, gpp, codec.FlagMandatory, list)}), nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	k, err := c.Key(context.Background(), btid, naf)
	if err != nil || len(k.KsNAF) != 32 || k.IMPI != "impi@x" || !k.Expires.Equal(end) ||
		strings.Join(k.Users, " ") != "sip:+15550100001@ims.example.net tel:+15550100001" {
		t.Errorf("%+v %v", k, err)
	}
	get := func(code, vendor uint32) string {
		if a := req.FindAVP(code, vendor); a != nil {
			return string(a.Data)
		}
		return "(none)"
	}
	if h := req.Header; h.CommandCode != 310 || h.AppID != 16777220 || !req.IsRequest() || get(avpTransactionIdentifier, gpp) != btid ||
		get(avpNAFID, gpp) != naf+"\x01\x00\x00\x00\x02" || get(avpGAAServiceIdentifier, gpp) != "0" ||
		get(codec.CodeDestinationHost, 0) != "bsf.y" || get(codec.CodeDestinationRealm, 0) != "y" || get(codec.CodeOriginHost, 0) != "tas.x" {
		t.Errorf("BIR %+v", req)
	}
}

func TestKeyErrors(t *testing.T) {
	exp := func(code uint32) map[uint32]*codec.AVP {
		return map[uint32]*codec.AVP{codec.CodeResultCode: nil, codec.CodeExperimentalResult: diameter.Group(codec.CodeExperimentalResult, 0, m,
			codec.NewUint32(codec.CodeVendorID, 0, m, gpp), codec.NewUint32(codec.CodeExperimentalResultCode, 0, m, code))}
	}
	uss := func(s string) map[uint32]*codec.AVP {
		return map[uint32]*codec.AVP{avpGBAUserSecSettings: codec.NewString(avpGBAUserSecSettings, gpp, m, s)}
	}
	for name, x := range map[string]struct {
		change map[uint32]*codec.AVP
		is     error
	}{
		"5403":         {exp(5403), ErrUnknown},
		"5402":         {exp(5402), ErrNotAuthorized},
		"5012":         {map[uint32]*codec.AVP{codec.CodeResultCode: codec.NewUint32(codec.CodeResultCode, 0, m, 5012)}, nil},
		"no result":    {map[uint32]*codec.AVP{codec.CodeResultCode: nil}, nil},
		"no key":       {map[uint32]*codec.AVP{avpMEKeyMaterial: nil}, nil},
		"short key":    {map[uint32]*codec.AVP{avpMEKeyMaterial: codec.NewString(avpMEKeyMaterial, gpp, m, "abc")}, nil},
		"no expiry":    {map[uint32]*codec.AVP{avpKeyExpiryTime: nil}, nil},
		"2G GBA":       {map[uint32]*codec.AVP{avpGBAType: codec.NewUint32(avpGBAType, gpp, m, 1)}, nil},
		"not XML":      {uss("<ussList"), nil},
		"SIM key only": {uss(strings.Replace(list, "<flags/>", "<flags/><Extension><keyChoice>UICC-based-key</keyChoice></Extension>", 1)), nil},
	} {
		if k, err := readBIA(bia(x.change)); err == nil || (x.is != nil && !errors.Is(err, x.is)) || k.KsNAF != nil {
			t.Errorf("%s: %+v %v", name, k, err)
		}
	}
	if _, err := readBIA(bia(map[uint32]*codec.AVP{avpGBAType: codec.NewUint32(avpGBAType, gpp, m, 0)})); err != nil {
		t.Error(err)
	}
	c, _ := New(Config{OriginHost: "a", OriginRealm: "b", DestinationRealm: "c", AnswerTimeout: time.Second},
		sender(func(context.Context, *codec.Message) (*codec.Message, error) { return nil, errors.New("down") }))
	if _, err := c.Key(context.Background(), btid, naf); !errors.Is(err, ErrNoAnswer) {
		t.Error(err)
	}
	if _, err := New(Config{}, nil); err == nil {
		t.Error("empty config accepted")
	}
}

// RFC 6733 §4.3.1: the count starts again in 2036.
func TestTime(t *testing.T) {
	for _, x := range []time.Time{end, time.Date(2037, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if got := ntpTime(uint32(x.Unix() + ntpEpoch)); !got.Equal(x) {
			t.Errorf("%v, want %v", got.UTC(), x)
		}
	}
}

func FuzzReadBIA(f *testing.F) {
	b, _ := bia(map[uint32]*codec.AVP{avpGBAUserSecSettings: codec.NewString(avpGBAUserSecSettings, gpp, m, list)}).Encode()
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := codec.DecodeMessage(bytes.NewReader(b), 1<<16)
		if err != nil {
			return
		}
		if k, err := readBIA(a); err == nil && (len(k.KsNAF) != 32 || k.Expires.IsZero()) {
			t.Fatalf("%+v", k)
		}
	})
}
