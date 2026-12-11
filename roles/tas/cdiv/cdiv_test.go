package cdiv

import (
	"testing"
	"time"

	"vectorcore-tas/internal/config"
)

func TestSettings(t *testing.T) {
	if _, err := (Config{MaxDiversions: 5, NoReplyTimer: config.Duration(20 * time.Second)}).Settings(); err != nil {
		t.Error(err)
	}
	for _, c := range []Config{
		{MaxDiversions: 0, NoReplyTimer: config.Duration(20 * time.Second)},
		{MaxDiversions: 6, NoReplyTimer: config.Duration(20 * time.Second)},
		{MaxDiversions: 5, NoReplyTimer: config.Duration(4 * time.Second)},
		{MaxDiversions: 5, NoReplyTimer: config.Duration(181 * time.Second)},
		{MaxDiversions: 5, NoReplyTimer: config.Duration(20*time.Second + time.Millisecond)},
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
