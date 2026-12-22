package cdiv

import (
	"testing"
	"time"

	"vectorcore-tas/internal/config"
)

func TestSettings(t *testing.T) {
	yes := true
	if s, err := (Config{MaxDiversions: 5, NoReplyTimer: config.Duration(20 * time.Second), AuthorizedWhenAbsent: &yes}).Settings(); err != nil || !s.AuthorizedWhenAbsent {
		t.Error(s, err)
	}
	for _, c := range []Config{
		{MaxDiversions: 0, NoReplyTimer: config.Duration(20 * time.Second), AuthorizedWhenAbsent: &yes},
		{MaxDiversions: 6, NoReplyTimer: config.Duration(20 * time.Second), AuthorizedWhenAbsent: &yes},
		{MaxDiversions: 5, NoReplyTimer: config.Duration(4 * time.Second), AuthorizedWhenAbsent: &yes},
		{MaxDiversions: 5, NoReplyTimer: config.Duration(181 * time.Second), AuthorizedWhenAbsent: &yes},
		{MaxDiversions: 5, NoReplyTimer: config.Duration(20*time.Second + time.Millisecond), AuthorizedWhenAbsent: &yes},
		{MaxDiversions: 5, NoReplyTimer: config.Duration(20 * time.Second)}, // authorized_when_absent missing
	} {
		if _, err := c.Settings(); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func TestToSIP(t *testing.T) {
	for in, want := range map[string]string{
		"tel:+15550100": "sip:+15550100@ims.example.net;user=phone",
		"tel:5550100;phone-context=ims.example.net": "sip:5550100;phone-context=ims.example.net@ims.example.net;user=phone",
		"tel:+1-555-0100":            "sip:+1-555-0100@ims.example.net;user=phone",
		"sip:office@ims.example.net": "sip:office@ims.example.net",
		" sips:a@b;transport=tls ":   "sips:a@b;transport=tls",
		"tel:+15550100;x=a%20b":      "sip:+15550100;x=a%20b@ims.example.net;user=phone",
	} {
		got, err := ToSIP(in, "ims.example.net")
		if err != nil || got != want {
			t.Errorf("ToSIP(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "mailto:a@b", "tel:", "nonsense"} {
		if got, err := ToSIP(in, "ims.example.net"); err == nil {
			t.Errorf("ToSIP(%q) = %q", in, got)
		}
	}
	if _, err := ToSIP("tel:+1", ""); err == nil {
		t.Error("no home domain")
	}
}

func TestURIEdits(t *testing.T) {
	u, err := WithCause("sip:+1@x;user=phone", CauseCFB)
	if err != nil || u != "sip:+1@x;user=phone;cause=486" {
		t.Errorf("WithCause: %q, %v", u, err)
	}
	if _, err := WithCause("tel:+1", "302"); err == nil {
		t.Error("WithCause on a tel URI")
	}
	u, _ = WithHeader("sip:+1@x;user=phone", "Reason", `SIP;cause=486;text="Busy Here"`)
	if u != "sip:+1@x;user=phone?Reason=SIP%3Bcause%3D486%3Btext%3D%22Busy%20Here%22" {
		t.Errorf("WithHeader: %q", u)
	}
	u, _ = WithHeader(u, "Privacy", "history")
	if !HasHeader(u, "privacy", "History") || !HasHeader(u, "Reason", `SIP;cause=486;text="Busy Here"`) || HasHeader(u, "Privacy", "id") {
		t.Errorf("HasHeader on %q", u)
	}
	for in, want := range map[string]string{
		"tel:+15550100;rn=+15559999;npdi": "tel:+15550100",
		"tel:+15550100;npdi;foo=1":        "tel:+15550100;foo=1",
		"sip:+15550100;npdi@x;user=phone": "sip:+15550100@x;user=phone",
		"sip:+15550100;npdi@x":            "sip:+15550100;npdi@x", // not user=phone
		"tel:+15550100":                   "tel:+15550100",
	} {
		if got := WithoutTelParams(in, "rn", "npdi"); got != want {
			t.Errorf("WithoutTelParams(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCount(t *testing.T) {
	entries := []string{
		"<sip:a@x>;index=1",
		"<sip:+1@x;user=phone;cause=302>;index=1.1;mp=1",
		"<tel:+2;cause=486>;index=1.1.1;mp=1.1",
		"<sip:dir@x;cause=380>;index=1.1.1.1;mp=1.1.1", // a service number, not a diversion
		"not a name-addr <",
		"<sip:c@x;cause=503>;index=1.1.1.1.1",
	}
	if n := Count(entries); n != 3 {
		t.Errorf("Count = %d, want 3", n)
	}
	if CauseOf("tel:+1;cause=408") != "408" || CauseOf("sip:a@b") != "" || CauseOf("::") != "" {
		t.Error("CauseOf")
	}
}

func FuzzCount(f *testing.F) {
	f.Add("<sip:+1@x;user=phone;cause=302>;index=1.1;mp=1")
	f.Fuzz(func(t *testing.T, e string) {
		if n := Count([]string{e}); n > 1 {
			t.Errorf("one entry counted %d times", n)
		}
		if u, err := ToSIP(e, "h"); err == nil {
			if _, err := WithCause(u, "302"); err != nil {
				t.Errorf("ToSIP made %q, which WithCause refuses", u)
			}
		}
	})
}

func TestVoicemailSettings(t *testing.T) {
	const home = "ims.example.net"
	v, err := VoicemailConfig{URI: "sip:voicemail@vm.ims.example.net", Defaults: []string{"busy", "no-answer", "busy"},
		OverLimit: "allow"}.Settings(home)
	if err != nil || !v.OverLimit || len(v.Defaults) != 2 {
		t.Fatalf("%+v %v", v, err)
	}
	if !v.Is("sip:voicemail@VM.ims.example.net;cause=486") || v.Is("sip:+15550100@ims.example.net;user=phone;cause=486") {
		t.Error("Is")
	}
	tel, err := VoicemailConfig{URI: "tel:+15550199", OverLimit: "reject"}.Settings(home)
	if err != nil || tel.OverLimit || !tel.Is("sip:+15550199@ims.example.net;user=phone;cause=408") {
		t.Errorf("tel: %+v %v", tel, err)
	}
	off, err := VoicemailConfig{}.Settings(home)
	if err != nil || off.URI != "" || off.Is("sip:voicemail@vm.ims.example.net") {
		t.Errorf("off: %+v %v", off, err)
	}
	for _, bad := range []VoicemailConfig{
		{URI: "sip:voicemail@vm.ims.example.net", OverLimit: "maybe"},
		{URI: "sip:voicemail@vm.ims.example.net"}, // over_limit required with a URI
		{URI: "mailto:vm@example.net", OverLimit: "reject"},
		{URI: "sip:voicemail@vm.ims.example.net", OverLimit: "reject", Defaults: []string{"unconditional"}},
	} {
		if _, err := bad.Settings(home); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// RFC 4458 §2.1, §5 — the mailbox in the target parameter, escaped.
func TestVoicemailTarget(t *testing.T) {
	const home = "ims.example.net"
	const to = "sip:voicemail@vm.ims.example.net;cause=486"
	for _, c := range []struct{ mode, served, other, want string }{
		{"none", "tel:+15550100", to, to},
		{"number", "tel:+15550100", to, "sip:voicemail@vm.ims.example.net;cause=486;target=+15550100"},
		{"uri", "tel:+15550100", to, "sip:voicemail@vm.ims.example.net;cause=486;target=tel:+15550100"},
		{"number", "sip:alice@ims.example.net", to, "sip:voicemail@vm.ims.example.net;cause=486;target=sip:alice%40ims.example.net"},
		{"uri", "tel:5550100;phone-context=ims.example.net", to,
			"sip:voicemail@vm.ims.example.net;cause=486;target=tel:5550100%3Bphone-context%3Dims.example.net"},
		{"number", "tel:+15550100", "sip:+15550101@ims.example.net;user=phone;cause=486", // not voicemail
			"sip:+15550101@ims.example.net;user=phone;cause=486"},
	} {
		v, err := VoicemailConfig{URI: "sip:voicemail@vm.ims.example.net", OverLimit: "reject", Target: c.mode}.Settings(home)
		if err != nil {
			t.Fatal(err)
		}
		got, err := v.WithTarget(c.other, c.served)
		if err != nil || got != c.want {
			t.Errorf("%s %s: %q %v, want %q", c.mode, c.served, got, err, c.want)
		}
	}
	if _, err := (VoicemailConfig{URI: "sip:vm@x", OverLimit: "reject", Target: "mailbox"}).Settings(home); err == nil {
		t.Error("bad target accepted")
	}
}
