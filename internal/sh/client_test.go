package sh

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

// fakeHSS answers with answer(req), and keeps the last request.
type fakeHSS struct {
	last   *codec.Message
	answer func(req *codec.Message) (*codec.Message, error)
}

func (f *fakeHSS) Request(ctx context.Context, req *codec.Message) (*codec.Message, error) {
	f.last = req
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("no deadline")
	}
	return f.answer(req)
}

func ans(req *codec.Message, r Result, userData string) *codec.Message {
	b := codec.NewAnswer(req)
	if r.Experimental {
		b.Add(group(codec.CodeExperimentalResult, 0, m, u32(codec.CodeVendorID, 0, m, gpp), u32(codec.CodeExperimentalResultCode, 0, m, r.Code)))
	} else {
		b.Add(u32(codec.CodeResultCode, 0, m, r.Code))
	}
	if userData != "" {
		b.Add(codec.NewOctetString(avpUserData, gpp, m, []byte(userData)))
	}
	return b.Build()
}

func client(t *testing.T, f *fakeHSS) *Client {
	t.Helper()
	c, err := New(Config{Origin: origin, AnswerTimeout: time.Second}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	c.Attach(f)
	return c
}

var ok = Result{Code: ResultSuccess}

func stored(seq string, data string) string {
	sd := ""
	if data != "" {
		sd = "<ServiceData>" + data + "</ServiceData>"
	}
	return `<Sh-Data><RepositoryData><ServiceIndication>MMTEL-Services</ServiceIndication><SequenceNumber>` + seq +
		`</SequenceNumber>` + sd + `</RepositoryData></Sh-Data>`
}

func TestConfig(t *testing.T) {
	if _, err := New(Config{}, slog.Default()); err == nil {
		t.Error("empty config accepted")
	}
}

func TestRead(t *testing.T) {
	f := &fakeHSS{answer: func(req *codec.Message) (*codec.Message, error) { return ans(req, ok, stored("5", mmtel)), nil }}
	r, found, err := client(t, f).Read(context.Background(), "tel:+15550100", "MMTEL-Services")
	if err != nil || !found || r.SequenceNumber != 5 || string(r.ServiceData) != mmtel {
		t.Errorf("Read = %+v %v %v", r, found, err)
	}
	if f.last.Header.CommandCode != CmdUserData {
		t.Errorf("sent command %d", f.last.Header.CommandCode)
	}
}

func TestReadNoData(t *testing.T) {
	// No User-Data, or an empty RepositoryData (vectorcore-hss Q110b), is no data.
	for name, ud := range map[string]string{"no User-Data": "", "empty RepositoryData": stored("0", ""), "other SI": `<Sh-Data/>`} {
		f := &fakeHSS{answer: func(req *codec.Message) (*codec.Message, error) { return ans(req, ok, ud), nil }}
		r, found, err := client(t, f).Read(context.Background(), "tel:+15550100", "MMTEL-Services")
		if err != nil || found || r.ServiceIndication != "MMTEL-Services" {
			t.Errorf("%s: Read = %+v %v %v", name, r, found, err)
		}
	}
}

func TestReadErrors(t *testing.T) {
	f := &fakeHSS{answer: func(req *codec.Message) (*codec.Message, error) {
		return ans(req, Result{Code: ErrorCannotBeRead, Experimental: true}, ""), nil
	}}
	_, _, err := client(t, f).Read(context.Background(), "tel:+15550100", "MMTEL-Services")
	if !IsResult(err, ErrorCannotBeRead) {
		t.Errorf("5102 = %v", err)
	}

	f.answer = func(*codec.Message) (*codec.Message, error) { return nil, errors.New("peer not open") }
	if _, _, err := client(t, f).Read(context.Background(), "tel:+15550100", "MMTEL-Services"); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("no answer = %v", err)
	}

	c, _ := New(Config{Origin: origin, AnswerTimeout: time.Second}, slog.Default())
	if _, _, err := c.Read(context.Background(), "tel:+1", "x"); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("not attached = %v", err)
	}

	f.answer = func(req *codec.Message) (*codec.Message, error) { return ans(req, ok, "<broken"), nil }
	if _, _, err := client(t, f).Read(context.Background(), "tel:+15550100", "MMTEL-Services"); err == nil {
		t.Error("bad User-Data accepted")
	}
}

func TestUpdate(t *testing.T) {
	f := &fakeHSS{answer: func(req *codec.Message) (*codec.Message, error) { return ans(req, ok, ""), nil }}
	c := client(t, f)
	if err := c.Update(context.Background(), "tel:+15550100", Repository{ServiceIndication: "MMTEL-Services", SequenceNumber: 6, ServiceData: []byte(mmtel)}); err != nil {
		t.Fatal(err)
	}
	sd, err := ParseShData(UserData(f.last))
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := sd.Find("MMTEL-Services"); r.SequenceNumber != 6 || string(r.ServiceData) != mmtel {
		t.Errorf("sent %+v", r)
	}

	f.answer = func(req *codec.Message) (*codec.Message, error) {
		return ans(req, Result{Code: ErrorOutOfSync, Experimental: true}, ""), nil
	}
	err = c.Update(context.Background(), "tel:+15550100", Repository{ServiceIndication: "MMTEL-Services", SequenceNumber: 6})
	if !IsResult(err, ErrorOutOfSync) {
		t.Errorf("5105 = %v", err)
	}
	if err := c.Update(context.Background(), "tel:+1", Repository{ServiceIndication: "x", ServiceData: []byte("<a/><b/>")}); err == nil {
		t.Error("two elements sent")
	}
}

func TestSubscribe(t *testing.T) {
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	f := &fakeHSS{answer: func(req *codec.Message) (*codec.Message, error) {
		a := ans(req, ok, stored("2", mmtel))
		a.AVPs = append(a.AVPs, codec.NewOctetString(avpExpiryTime, gpp, 0, encodeTime(exp)))
		return a, nil
	}}
	c := client(t, f)
	s, err := c.Subscribe(context.Background(), "tel:+15550100", "MMTEL-Services", exp.Add(time.Hour), true)
	if err != nil || !s.Expires.Equal(exp) || !s.Found || s.Data.SequenceNumber != 2 {
		t.Errorf("Subscribe = %+v %v", s, err)
	}
	if u(t, avp(t, f.last, avpSubsReqType, gpp)) != subscribe {
		t.Error("not a subscribe")
	}
	if err := c.Unsubscribe(context.Background(), "tel:+15550100", "MMTEL-Services"); err != nil {
		t.Fatal(err)
	}
	if u(t, avp(t, f.last, avpSubsReqType, gpp)) != unsubscribe {
		t.Error("not an unsubscribe")
	}

	f.answer = func(req *codec.Message) (*codec.Message, error) {
		return ans(req, Result{Code: ErrorSubsDataAbsent, Experimental: true}, ""), nil
	}
	if _, err := c.Subscribe(context.Background(), "tel:+15550100", "MMTEL-Services", time.Time{}, false); !IsResult(err, ErrorSubsDataAbsent) {
		t.Errorf("5106 = %v", err)
	}
}

func TestHandle(t *testing.T) {
	c := client(t, &fakeHSS{})
	impu := group(avpUserIdentity, gpp, m, str(avpPublicIdentity, gpp, m, "sip:+15550100@ims.example.net"))

	// No receiver: not subscribed.
	a := c.Handle(pnr(impu, []byte(stored("3", mmtel))))
	if r := ResultOf(a); !r.Is(ErrorNoSubscriptionToData) {
		t.Errorf("no receiver = %v", r)
	}

	var gotUser string
	var gotData ShData
	c.OnNotify(func(user string, data ShData) Result {
		gotUser, gotData = user, data
		return ok
	})
	a = c.Handle(pnr(impu, []byte(stored("3", mmtel))))
	if r := ResultOf(a); !r.Success() {
		t.Errorf("result = %v", r)
	}
	if gotUser != "sip:+15550100@ims.example.net" {
		t.Errorf("user = %q", gotUser)
	}
	if r, _ := gotData.Find("MMTEL-Services"); r.SequenceNumber != 3 {
		t.Errorf("data = %+v", gotData)
	}

	if r := ResultOf(c.Handle(pnr(impu, []byte("<broken")))); !r.Is(ErrorUserDataNotRecognized) {
		t.Errorf("bad data = %v", r)
	}
	if r := ResultOf(c.Handle(pnr(nil, []byte(stored("3", mmtel))))); r.Code != codec.DiameterUnableToComply {
		t.Errorf("no identity = %v", r)
	}
	msisdn := group(avpUserIdentity, gpp, m, codec.NewOctetString(avpMSISDN, gpp, m, []byte("15550100")))
	if r := ResultOf(c.Handle(pnr(msisdn, []byte(stored("3", mmtel))))); !r.Is(ErrorNoSubscriptionToData) {
		t.Errorf("by MSISDN = %v", r)
	}
	if c.Handle(NewUDR(origin, "tel:+1", "x")) != nil {
		t.Error("answered a UDR")
	}
}

// TS 29.328 §6.1.1.1 step 2a: the HSS says whether the private identity
// belongs to the user.
func TestBelongs(t *testing.T) {
	f := &fakeHSS{}
	c := client(t, f)
	for _, x := range []struct {
		result Result
		yes    bool
		err    bool
	}{{ok, true, false}, {Result{Code: ErrorIdentitiesDontMatch, Experimental: true}, false, false},
		{Result{Code: ErrorCannotBeRead, Experimental: true}, false, true}, {Result{Code: 5012}, false, true}} {
		f.answer = func(req *codec.Message) (*codec.Message, error) { return ans(req, x.result, ""), nil }
		if yes, err := c.Belongs(context.Background(), "tel:+15550100001", "impi@x"); yes != x.yes || (err != nil) != x.err {
			t.Errorf("%s: %v %v", x.result, yes, err)
		}
	}
	u, d := f.last.FindAVP(codec.CodeUserName, 0), f.last.FindAVP(avpDataReference, gpp)
	if u == nil || string(u.Data) != "impi@x" || d == nil {
		t.Fatalf("%+v", f.last)
	}
	if v, _ := d.Uint32(); v != 17 {
		t.Errorf("Data-Reference %d", v)
	}
	f.answer = func(*codec.Message) (*codec.Message, error) { return nil, errors.New("down") }
	if yes, err := c.Belongs(context.Background(), "tel:+15550100001", "impi@x"); yes || !errors.Is(err, ErrNoAnswer) {
		t.Errorf("%v %v", yes, err)
	}
}

func TestIdentities(t *testing.T) {
	f := &fakeHSS{answer: func(req *codec.Message) (*codec.Message, error) {
		return ans(req, ok, `<Sh-Data><PublicIdentifiers><IMSPublicIdentity>sip:a@example.net</IMSPublicIdentity>`+
			`<IMSPublicIdentity> tel:+15550100 </IMSPublicIdentity><MSISDN>15550100</MSISDN></PublicIdentifiers></Sh-Data>`), nil
	}}
	got, err := client(t, f).Identities(context.Background(), "tel:+15550100")
	if err != nil || len(got) != 2 || got[0] != "sip:a@example.net" || got[1] != "tel:+15550100" {
		t.Error(got, err)
	}
	q := wire(t, f.last)
	if a := avp(t, q, avpIdentitySet, gpp); u(t, a) != 0 || a.Flags&codec.FlagMandatory != 0 {
		t.Error("Identity-Set")
	}
	if u(t, avp(t, q, avpDataReference, gpp)) != 10 {
		t.Error("Data-Reference")
	}
	f.answer = func(req *codec.Message) (*codec.Message, error) {
		return ans(req, Result{Code: ErrorUserUnknown, Experimental: true}, ""), nil
	}
	if _, err := client(t, f).Identities(context.Background(), "tel:+15550199"); !IsResult(err, ErrorUserUnknown) {
		t.Error(err)
	}
}
