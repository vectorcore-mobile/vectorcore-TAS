// Derived from KimTel-Core-BSF by itskimffs (github.com/itskimffs/KimTel-Core-BSF,
// commit 2116635), used with permission; changes in ORIGIN.md.

package digest

import (
	"errors"
	"testing"
)

// RFC 2617 §3.5 (the same computation as RFC 7616 with MD5), qop auth.
func TestResponseRFC2617(t *testing.T) {
	p, err := Parse(`Digest username="Mufasa", realm="testrealm@host.com", nonce="dcd98b7102dd2f0e8b11d0f600bfb0c093", uri="/dir/index.html", qop=auth, nc=00000001, cnonce="0a4f113b", response="6629fae49393a05397450978507c4ef1", opaque="5ccc069c403ebaf9f0171e9517f30e41"`)
	if err != nil {
		t.Fatal(err)
	}
	if got := MD5.Response(p, []byte("Circle Of Life"), "GET", nil); got != "6629fae49393a05397450978507c4ef1" {
		t.Errorf("response %s", got)
	}
	if p["opaque"] != "5ccc069c403ebaf9f0171e9517f30e41" || p["nc"] != "00000001" {
		t.Errorf("%v", p)
	}
}

func TestParse(t *testing.T) {
	p, err := Parse("Digest username=\"a@b\",\r\n realm=\"bsf\", nonce=\"\", URI=\"/\", response=\"\", auts=\"x/y+==\",")
	if err != nil || p["username"] != "a@b" || p["nonce"] != "" || p["auts"] != "x/y+==" || p["uri"] != "/" {
		t.Errorf("%v %v", p, err)
	}
	// The iPhone's first request (lab capture 2026-12-24): no spaces between parameters.
	p, err = Parse(`Digest nonce="",uri="/",username="001010000000001@ims.mnc001.mcc001.3gppnetwork.org",response="",realm="bsf.mnc001.mcc001.pub.3gppnetwork.org"`)
	if err != nil || len(p) != 5 || p["realm"] != "bsf.mnc001.mcc001.pub.3gppnetwork.org" {
		t.Errorf("%v %v", p, err)
	}
	if p, _ := Parse(`Digest username="a\"b"`); p["username"] != `a"b` {
		t.Errorf("escape %v", p)
	}
	if _, err := Parse("Basic abc"); !errors.Is(err, ErrNotDigest) {
		t.Errorf("basic: %v", err)
	}
	for _, bad := range []string{`Digest a`, `Digest a="b`, `Digest a="b\`, `Digest a="b"c`, `Digest a=`, `Digest ="b"`, `Digest a=b, A="c"`, `Digest a b="c"`, `Digest a=b c`} {
		if p, err := Parse(bad); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v %v", bad, p, err)
		}
	}
}

// Whatever Parse accepts reads the same again when written with Quote.
func FuzzParse(f *testing.F) {
	f.Add(`Digest nonce="",uri="/",username="a@b",response="",realm="r"`)
	f.Add(`Digest a="\\\"", qop=auth-int,, nc=00000001`)
	f.Fuzz(func(t *testing.T, s string) {
		p, err := Parse(s)
		if err != nil {
			return
		}
		out := "Digest "
		for k, v := range p {
			out += k + "=" + Quote(v) + ", "
		}
		q, err := Parse(out)
		if err != nil || len(p) != len(q) {
			t.Fatalf("%q -> %q: %v", s, out, err)
		}
		for k := range p {
			if p[k] != q[k] {
				t.Fatalf("%s: %q -> %q", k, p[k], q[k])
			}
		}
	})
}
