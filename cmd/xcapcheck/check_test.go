package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/digest"
	"vectorcore-tas/internal/gba"
	"vectorcore-tas/internal/sh"
	"vectorcore-tas/internal/zn"
	"vectorcore-tas/roles/tas/store"
	"vectorcore-tas/roles/tas/ut"
)

// The SIM and the vector of TS 35.207 test set 1 (internal/gba).
const (
	simK   = "465b5ce8b199b49faa5f0a2ee238a6bc"
	simOPc = "cd63cb71954a9f4e48a5994e37a02baf"
	vector = "23553cbe9637a89d218ae64dae47bf35" + "55f328b43577b9b94a9ffac354dfafb3" // RAND, AUTN
	xres   = "a54211d5e3ba50bf"
	ck     = "b40ba9a3c58b2a05bbf0d987b21bf8cb"
	ik     = "f769bcd751044604127672711c6d3441"

	btid = "I1U8vpY3qJ0hiuZNrke/NQ==@bsf.mnc001.mcc001.pub.3gppnetwork.org"
	own  = "sip:+15550100@ims.mnc001.mcc001.3gppnetwork.org"
	oth  = "sip:+15550101@ims.mnc001.mcc001.3gppnetwork.org"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// network is a BSF on Ub and Zn, and the HSS's answer to whose identity it is.
type network struct {
	impi    string
	belongs func(user string) (bool, error)
}

func (n *network) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p, err := digest.Parse(r.Header.Get("Authorization"))
	realm, _, _ := strings.Cut(r.Host, ":")
	nonce := base64.StdEncoding.EncodeToString(unhex(vector))
	if err != nil || p["username"] != n.impi {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if p["nonce"] != nonce {
		w.Header()["WWW-Authenticate"] = []string{`Digest realm="` + realm + `", nonce="` + nonce + `", algorithm=AKAv1-MD5, qop="auth-int", opaque="1"`}
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if p["response"] != digest.MD5.Response(p, unhex(xres), r.Method, nil) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	body := []byte(`<?xml version="1.0"?><BootstrappingInfo xmlns="uri:3gpp-gba"><btid>` + btid + `</btid><lifetime>2030-01-01T00:00:00Z</lifetime></BootstrappingInfo>`)
	w.Header().Set("Authentication-Info", `qop=auth-int, rspauth="`+digest.MD5.Response(p, unhex(xres), "", body)+`", cnonce="`+p["cnonce"]+`", nc=`+p["nc"])
	_, _ = w.Write(body)
}

func (n *network) Key(_ context.Context, b, naf string) (zn.Key, error) {
	if b != btid {
		return zn.Key{}, zn.ErrUnknown
	}
	return zn.Key{KsNAF: gba.KsNAF(unhex(ck), unhex(ik), unhex(vector)[:16], n.impi, naf), IMPI: n.impi, Expires: time.Now().Add(time.Hour)}, nil
}

func (n *network) Belongs(_ context.Context, user, impi string) (bool, error) {
	if impi != n.impi {
		return false, errors.New("wrong IMPI")
	}
	return n.belongs(user)
}

func isOwn(user string) (bool, error) { return user == own || user == "tel:+15550100", nil }

// check runs xcapcheck with the example configuration against the real XCAP
// server and a stand-in BSF and HSS.
func check(t *testing.T, n *network, alg digest.Algorithm, change func(*Config)) (string, *store.MemoryHSS, *ut.Server, error) {
	t.Helper()
	var c Config
	if err := config.Load("../../config/xcapcheck.example.yaml", &c); err != nil {
		t.Fatal(err)
	}
	c.SIM.K, c.SIM.OPc = simK, simOPc
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	n.impi = c.SIM.IMPI
	hss := store.NewMemoryHSS()
	log := slog.New(slog.DiscardHandler)
	x := ut.NewServer(&ut.Ops{Store: store.New(hss, true, log)}, ut.Settings{Root: "/", Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		MaxBody: 1 << 16, NameInXUI: true, AnswerTimeout: time.Second}, log)
	if alg != "" {
		x.GBA = ut.NewGBA(ut.GBAConfig{Keys: n, Owners: n, Algorithm: alg})
	}
	bsf, tas := httptest.NewServer(n), httptest.NewServer(x)
	defer bsf.Close()
	defer tas.Close()
	c.BSF.Address, c.XCAP.Address = bsf.Listener.Addr().String(), tas.Listener.Addr().String()
	if change != nil {
		change(&c)
	}
	var out bytes.Buffer
	err := c.Run(context.Background(), io.MultiWriter(&out, t.Output()))
	return out.String(), hss, x, err
}

func TestPasses(t *testing.T) {
	for _, alg := range []digest.Algorithm{digest.MD5, digest.SHA256} {
		out, _, x, err := check(t, &network{belongs: isOwn}, alg, nil)
		if err != nil || strings.Contains(out, "FAIL") || strings.Count(out, "PASS") != 14 {
			t.Errorf("%s: %v\n%s", alg, err, out)
		}
		if n := x.GBA.Counters.NotOwner.Load(); n != 8 {
			t.Errorf("%d requests refused as another user's", n)
		}
	}
}

// An HSS that does not check the private identity lets everyone in
// (docs/plans/xcap-auth.md step 4): that must show, and still nothing may
// change.
func TestFindsOpenDoor(t *testing.T) {
	out, _, x, err := check(t, &network{belongs: func(string) (bool, error) { return true, nil }}, digest.MD5, nil)
	if !errors.Is(err, errFailed) || !strings.Contains(out, "LETS THIS SIM IN") || !strings.Contains(out, "change the other user's (harmless): 412") ||
		!strings.Contains(out, "delete the other user's (harmless): 412") {
		t.Errorf("%v\n%s", err, out)
	}
	if n := x.Counters.Changes.Load(); n != 0 {
		t.Errorf("%d changes", n)
	}
}

func TestOtherOutcomes(t *testing.T) {
	unknown := func(u string) (bool, error) {
		if ok, _ := isOwn(u); ok {
			return true, nil
		}
		return false, &sh.Error{Op: "UDR", Result: sh.Result{Code: sh.ErrorUserUnknown, Experimental: true}}
	}
	for _, c := range []struct {
		name    string
		belongs func(string) (bool, error)
		alg     digest.Algorithm
		change  func(*Config)
		want    string
	}{
		{"other user unknown", unknown, digest.MD5, nil, "nothing is proven"},
		{"nobody's", func(string) (bool, error) { return false, nil }, digest.MD5, nil, "FAIL  own settings: 409"},
		{"no login on the server", isOwn, "", nil, "not 401"},
		{"wrong K", isOwn, digest.MD5, func(c *Config) { c.usim.K[0] ^= 1 }, gba.ErrMAC.Error()},
		{"unknown SIM", isOwn, digest.MD5, func(c *Config) { c.SIM.IMPI = "001010000000009@x" }, "400"},
	} {
		out, _, _, err := check(t, &network{belongs: c.belongs}, c.alg, c.change)
		if err == nil || !strings.Contains(out+err.Error(), c.want) {
			t.Errorf("%s: %v\n%s", c.name, err, out)
		}
	}
}

func TestValidate(t *testing.T) {
	var c Config
	c.SIM.K = "secret"
	err := c.Validate()
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("%v", err)
	}
	for _, w := range []string{"sim.k", "sim.opc", "sim.impi", "bsf.name", "xcap.name", "own", "other", "timeout"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%s is not in %v", w, err)
		}
	}
}
