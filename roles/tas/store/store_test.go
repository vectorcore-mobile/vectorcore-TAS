package store

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/sh"
	"vectorcore-tas/roles/tas/simservs"
)

const (
	impu = "sip:+15550100@ims.example.net"
	ns   = simservs.NS
)

func cfu(target string) []byte {
	return []byte(`<simservs xmlns="` + ns + `" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><communication-diversion active="true">` +
		`<cp:ruleset><cp:rule id="CFU"><cp:conditions/><cp:actions><forward-to><target>` + target +
		`</target></forward-to></cp:actions></cp:rule></cp:ruleset></communication-diversion></simservs>`)
}

func newStore(f *MemoryHSS) *Store {
	return New(f, true, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func target(t *testing.T, d Doc) string {
	t.Helper()
	cd, err := simservs.ParseCDIV(d.XML)
	if err != nil || cd == nil {
		t.Fatalf("settings: %v %v\n%s", cd, err, d.XML)
	}
	r := cd.Select(simservs.Call{Event: simservs.Setup})
	if r == nil || r.Forward == nil {
		return ""
	}
	return r.Forward.Target
}

func TestPutGet(t *testing.T) {
	ctx := context.Background()
	f := NewMemoryHSS()
	s := newStore(f)

	// No data: not found, and not held (decision 7).
	if _, err := s.Get(ctx, impu); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty: %v", err)
	}
	s.Wait()
	if s.Held() != 0 {
		t.Error("absent data held")
	}

	// Created with Sequence Number 0, then subscribed to.
	tag, err := s.Put(ctx, impu, cfu("tel:+15550199"), "")
	if err != nil || tag != "0" {
		t.Fatalf("Put = %q %v", tag, err)
	}
	s.Wait()
	if s.Held() != 1 || f.Subs[impu] != 1 {
		t.Errorf("held %d, subscriptions %v", s.Held(), f.Subs)
	}
	// The identity sent to the HSS keeps the SIP form; tel:+ shares the held copy.
	if _, ok := f.Data[impu]; !ok {
		t.Errorf("HSS data under %v", f.Data)
	}
	reads := f.Reads
	d, err := s.Get(ctx, "tel:+15550100")
	if err != nil || d.ETag != "0" || target(t, d) != "tel:+15550199" || !d.Operator.Authorized {
		t.Fatalf("Get = %+v %v", d, err)
	}
	if f.Reads != reads {
		t.Error("held data read again")
	}

	// Changed with n+1; If-Match checked.
	if _, err := s.Put(ctx, impu, cfu("tel:+15550198"), "7"); !errors.Is(err, ErrPrecondition) {
		t.Errorf("wrong If-Match: %v", err)
	}
	if tag, err = s.Put(ctx, impu, cfu("tel:+15550198"), "0"); err != nil || tag != "1" {
		t.Fatalf("second Put = %q %v", tag, err)
	}
	if d, _ := s.Get(ctx, impu); target(t, d) != "tel:+15550198" || d.ETag != "1" {
		t.Errorf("after change: %+v", d)
	}
	if f.Subs[impu] != 1 {
		t.Errorf("subscribed again: %v", f.Subs)
	}
}

func TestNotify(t *testing.T) {
	ctx := context.Background()
	f := NewMemoryHSS()
	s := newStore(f)
	if _, err := s.Put(ctx, impu, cfu("tel:+15550199"), ""); err != nil {
		t.Fatal(err)
	}
	s.Wait()

	// Changed in the HSS UI: Sh-Notif replaces the held copy.
	doc, _ := simservs.Put(nil, cfu("tel:+15550111"), simservs.Authorize{CDIV: true})
	r := f.Set(impu, doc)
	if res := s.Notify(impu, sh.ShData{Repository: []sh.Repository{r}}); !res.Success() {
		t.Fatalf("Notify = %v", res)
	}
	if d, _ := s.Get(ctx, impu); target(t, d) != "tel:+15550111" || d.ETag != "1" {
		t.Errorf("after Sh-Notif: %+v", d)
	}

	// Removed in the HSS: no ServiceData; the next Get asks the HSS.
	f.Mu.Lock()
	delete(f.Data, impu)
	f.Mu.Unlock()
	if res := s.Notify(impu, sh.ShData{Repository: []sh.Repository{{ServiceIndication: si, SequenceNumber: 2}}}); !res.Success() {
		t.Fatalf("removal = %v", res)
	}
	if s.Held() != 0 {
		t.Error("removed data still held")
	}
	if _, err := s.Get(ctx, impu); !errors.Is(err, ErrNotFound) {
		t.Errorf("after removal: %v", err)
	}

	// Not subscribed: 5107 (TS 29.328 table 6.1.4.1.1).
	if res := s.Notify("sip:other@ims.example.net", sh.ShData{Repository: []sh.Repository{r}}); !res.Is(sh.ErrorNoSubscriptionToData) {
		t.Errorf("unknown user = %v", res)
	}
	if res := s.Notify("not a uri", sh.ShData{}); !res.Is(sh.ErrorNoSubscriptionToData) {
		t.Errorf("bad user = %v", res)
	}
}

func TestNotifyDeletedIdentity(t *testing.T) {
	ctx := context.Background()
	f := NewMemoryHSS()
	s := newStore(f)
	if _, err := s.Put(ctx, impu, cfu("tel:+15550199"), ""); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	res := s.Notify(impu, sh.ShData{Repository: []sh.Repository{{ServiceIndication: si, SequenceNumber: 1}}, Deleted: []string{impu}})
	if !res.Success() || s.Held() != 0 {
		t.Errorf("deleted identity: %v, held %d", res, s.Held())
	}
}

func TestDelete(t *testing.T) {
	ctx := context.Background()
	f := NewMemoryHSS()
	s := newStore(f)
	if err := s.Delete(ctx, impu, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("nothing to delete: %v", err)
	}
	if _, err := s.Put(ctx, impu, cfu("tel:+15550199"), ""); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	if err := s.Delete(ctx, impu, "5"); !errors.Is(err, ErrPrecondition) {
		t.Errorf("wrong If-Match: %v", err)
	}
	// Only what the TAS wrote: the data is removed from the HSS (decision 9).
	if err := s.Delete(ctx, impu, "0"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Data[impu]; ok || s.Held() != 0 {
		t.Errorf("not removed: %v held %d", f.Data, s.Held())
	}

	// With the operator's values: the user part is emptied, the data stays.
	op := `<MMTelServices xmlns="` + ns + `"><complete-communication-diversion>` +
		`<communication-diversion><NoReplyTimer>20</NoReplyTimer></communication-diversion>` +
		`<operator-communication-diversion authorized="true"><total-number-of-diversions-for-each-communication>3</total-number-of-diversions-for-each-communication></operator-communication-diversion>` +
		`</complete-communication-diversion></MMTelServices>`
	f.Set(impu, []byte(op))
	if err := s.Delete(ctx, impu, ""); err != nil {
		t.Fatal(err)
	}
	r := f.Data[impu]
	if r.SequenceNumber != 1 || !strings.Contains(string(r.ServiceData), "total-number-of-diversions-for-each-communication>3<") ||
		strings.Contains(string(r.ServiceData), "NoReplyTimer") {
		t.Errorf("after delete: %+v\n%s", r, r.ServiceData)
	}
}

func TestAuthorization(t *testing.T) {
	ctx := context.Background()
	f := NewMemoryHSS()
	s := newStore(f)
	s.SetAuthorizeAbsent(false)
	if _, err := s.Put(ctx, impu, cfu("tel:+15550199"), ""); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("not authorized when absent: %v", err)
	}
	if len(f.Data) != 0 {
		t.Error("written anyway")
	}
	if _, err := s.Put(ctx, impu, []byte(`<simservs xmlns="`+ns+`"><communication-hold/></simservs>`), ""); !errors.Is(err, ErrOtherServices) {
		t.Errorf("other services: %v", err)
	}
}

func TestHSSDown(t *testing.T) {
	f := NewMemoryHSS()
	f.Down = true
	s := newStore(f)
	if _, err := s.Get(context.Background(), impu); !errors.Is(err, ErrUnavailable) {
		t.Errorf("down: %v", err)
	}
	if _, err := s.Get(context.Background(), "not a uri"); err == nil || errors.Is(err, ErrUnavailable) {
		t.Errorf("bad identity: %v", err)
	}
}

func TestOutOfSync(t *testing.T) {
	ctx := context.Background()
	f := NewMemoryHSS()
	s := newStore(f)
	if _, err := s.Put(ctx, impu, cfu("tel:+15550199"), ""); err != nil {
		t.Fatal(err)
	}
	// Someone else writes between our read and update: the HSS answers 5105.
	f.Mu.Lock()
	f.Down = false
	f.Mu.Unlock()
	racing := &racer{MemoryHSS: f}
	s2 := New(racing, true, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := s2.Put(ctx, impu, cfu("tel:+15550198"), ""); !errors.Is(err, ErrPrecondition) {
		t.Errorf("5105: %v", err)
	}
}

// racer changes the data after each read.
type racer struct{ *MemoryHSS }

func (r *racer) Read(ctx context.Context, user, si string) (sh.Repository, bool, error) {
	rep, ok, err := r.MemoryHSS.Read(ctx, user, si)
	if ok {
		doc, _ := simservs.Put(nil, cfu("tel:+15550100"), simservs.Authorize{CDIV: true})
		r.Set(user, doc)
	}
	return rep, ok, err
}

func TestSubscriptionEnds(t *testing.T) {
	ctx := context.Background()
	f := NewMemoryHSS()
	f.Expiry = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	s := newStore(f)
	if _, err := s.Put(ctx, impu, cfu("tel:+15550199"), ""); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	s.now = func() time.Time { return f.Expiry }
	reads := f.Reads
	if _, err := s.Get(ctx, impu); err != nil {
		t.Fatal(err)
	}
	if f.Reads != reads+1 {
		t.Error("data read from an ended subscription")
	}
	s.Wait()
	if f.Subs[impu] != 2 {
		t.Errorf("not subscribed again: %v", f.Subs)
	}
}

func TestIdentity(t *testing.T) {
	for in, want := range map[string]string{
		"sip:+15550100@IMS.example.net:5060;user=phone": "sip:+15550100@ims.example.net",
		"sip:+15550100;npdi@ims.example.net":            "sip:+15550100@ims.example.net",
		"sips:alice@ims.example.net?x=y":                "sip:alice@ims.example.net",
		"tel:+1-555-0100":                               "tel:+15550100",
	} {
		if got, ok := Identity(in); !ok || got != want {
			t.Errorf("Identity(%q) = %q %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "x", "sip:@a", "sip:a@", "mailto:a@b"} {
		if got, ok := Identity(in); ok {
			t.Errorf("Identity(%q) = %q", in, got)
		}
	}
}

func TestKey(t *testing.T) {
	for in, want := range map[string]string{
		"tel:+1-555-010-0100":                           "tel:+15550100100",
		"tel:+15550100;npdi":                            "tel:+15550100",
		"sip:+15550100@ims.example.net;user=phone":      "tel:+15550100",
		"sip:+15550100@IMS.example.net":                 "tel:+15550100",
		"sip:+15550100;npdi@ims.example.net;user=phone": "tel:+15550100",
		"sip:alice@IMS.Example.net:5060;transport=tcp":  "sip:alice@ims.example.net",
		"sips:alice@[2001:db8::1]":                      "sip:alice@[2001:db8::1]",
		"tel:5550100;phone-context=IMS.example.net":     "tel:5550100;phone-context=ims.example.net",
		" sip:bob@x ": "sip:bob@x",
	} {
		got, ok := Key(in)
		if !ok || got != want {
			t.Errorf("Key(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "alice", "tel:", "tel:5550100", "sip:host.only", "mailto:a@b", "sip:@x", "sip:a@"} {
		if got, ok := Key(in); ok {
			t.Errorf("Key(%q) = %q", in, got)
		}
	}
}
