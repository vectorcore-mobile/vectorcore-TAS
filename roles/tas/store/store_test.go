package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sub", "tas.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "tel:+1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get on empty: %v", err)
	}
	if _, err := s.Put(ctx, "tel:+1", []byte("<a/>"), "*"); !errors.Is(err, ErrPrecondition) {
		t.Errorf("Put If-Match * on none: %v", err)
	}
	e1, err := s.Put(ctx, "tel:+1", []byte("<a/>"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "tel:+1", []byte("<b/>"), "wrong"); !errors.Is(err, ErrPrecondition) {
		t.Errorf("Put with a wrong tag: %v", err)
	}
	e2, err := s.Put(ctx, "tel:+1", []byte("<b/>"), e1)
	if err != nil || e2 == e1 {
		t.Fatalf("Put with the tag: %v (%s, %s)", err, e1, e2)
	}
	d, err := s.Get(ctx, "tel:+1")
	if err != nil || string(d.XML) != "<b/>" || d.ETag != e2 || d.Updated.IsZero() {
		t.Errorf("Get: %+v, %v", d, err)
	}
	if _, err := s.Put(ctx, "sip:a@b", []byte("<c/>"), ""); err != nil {
		t.Fatal(err)
	}
	if u, err := s.Users(ctx); err != nil || len(u) != 2 || u[0] != "sip:a@b" {
		t.Errorf("Users: %v, %v", u, err)
	}
	if err := s.Delete(ctx, "tel:+1", e1); !errors.Is(err, ErrPrecondition) {
		t.Errorf("Delete with an old tag: %v", err)
	}
	if err := s.Delete(ctx, "tel:+1", ""); err != nil {
		t.Error(err)
	}
	if err := s.Delete(ctx, "tel:+1", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete again: %v", err)
	}
	s.Close()
	s, err = Open(path) // kept across a restart
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if d, err := s.Get(ctx, "sip:a@b"); err != nil || string(d.XML) != "<c/>" {
		t.Errorf("after reopening: %+v, %v", d, err)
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
