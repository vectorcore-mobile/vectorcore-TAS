package ut

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/digest"
	"vectorcore-tas/internal/sh"
	"vectorcore-tas/internal/zn"
)

const (
	gbaBTID = "EREREREREREREREREREREQ==@bsf.mnc001.mcc001.pub.3gppnetwork.org"
	gbaIMPI = "001010000000001@ims.mnc001.mcc001.3gppnetwork.org"
)

var gbaKs = bytes.Repeat([]byte{7}, 32)

// bsf gives the key of gbaBTID.
type bsf struct {
	asked int
	name  string
	key   zn.Key
	err   error
}

func (b *bsf) Key(_ context.Context, btid, naf string) (zn.Key, error) {
	b.asked++
	b.name = naf
	if b.err != nil {
		return zn.Key{}, b.err
	}
	if btid != gbaBTID {
		return zn.Key{}, zn.ErrUnknown
	}
	return b.key, nil
}

// owners knows one user per private identity.
type owners struct {
	asked int
	users string // the identities of gbaIMPI, separated by spaces
	err   error
}

func (o *owners) Belongs(_ context.Context, user, impi string) (bool, error) {
	o.asked++
	return impi == gbaIMPI && strings.Contains(" "+o.users+" ", " "+user+" "), o.err
}

func loginServer(cfg GBAConfig) (*Server, *bsf) {
	x, _ := server(true)
	b := &bsf{key: zn.Key{KsNAF: gbaKs, IMPI: gbaIMPI, Expires: time.Now().Add(time.Hour)}}
	cfg.Keys = b
	if cfg.Algorithm == "" {
		cfg.Algorithm = digest.MD5
	}
	x.GBA = NewGBA(cfg)
	return x, b
}

// phone is the login of a phone: it answers challenges as TS 24.109 §5.2.2.1.
type phone struct {
	t         *testing.T
	x         *Server
	algorithm digest.Algorithm
	challenge map[string]string
	nc        int
	change    func(map[string]string) // to the parameters, before they are signed
}

// send sends r with body; after a 401 once more, with a login.
func (p *phone) send(r *http.Request, body []byte) *httptest.ResponseRecorder {
	p.t.Helper()
	if p.challenge == nil {
		w := p.once(r, body, "")
		p.read(w)
	}
	return p.once(r, body, p.sign(r, body))
}

func (p *phone) once(r *http.Request, body []byte, authorization string) *httptest.ResponseRecorder {
	r = r.Clone(context.Background())
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.Header.Del("Authorization")
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	return do(p.x, r)
}

func (p *phone) read(w *httptest.ResponseRecorder) {
	p.t.Helper()
	l := w.Header()["WWW-Authenticate"] // the exact spelling
	if w.Code != http.StatusUnauthorized || len(l) != 1 {
		p.t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	c, err := digest.Parse(l[0])
	if err != nil || !strings.HasPrefix(c["realm"], "3GPP-bootstrapping@xcap.") {
		p.t.Fatalf("%v %v", c, err)
	}
	p.challenge, p.nc = c, 0
}

func (p *phone) sign(r *http.Request, body []byte) string {
	p.nc++
	c := map[string]string{"username": gbaBTID, "realm": p.challenge["realm"], "nonce": p.challenge["nonce"], "uri": r.RequestURI, "qop": "auth-int",
		"nc": fmt.Sprintf("%08x", p.nc), "cnonce": "0a4f113b", "opaque": p.challenge["opaque"], "algorithm": p.challenge["algorithm"]}
	password := []byte(base64.StdEncoding.EncodeToString(gbaKs))
	if p.change != nil {
		p.change(c)
	}
	if c["password"] != "" {
		password = []byte(c["password"])
		delete(c, "password")
	}
	alg := p.algorithm
	if alg == "" {
		alg = digest.MD5
	}
	c["response"] = alg.Response(c, password, r.Method, body)
	var l []string
	for k, v := range c {
		l = append(l, k+"="+digest.Quote(v))
	}
	return "Digest " + strings.Join(l, ",")
}

// The iPhone's captured session with a login: all its requests are answered as
// without one, the BSF is asked once, and the answers carry the server's proof.
func TestLoginCapture(t *testing.T) {
	const user = "sip:+00004039862@ims.mnc001.mcc001.3gppnetwork.org"
	for _, alg := range []digest.Algorithm{digest.MD5, digest.SHA256} {
		o := &owners{users: user}
		x, b := loginServer(GBAConfig{Owners: o, Algorithm: alg})
		plainServer, _ := server(true)
		p := &phone{t: t, x: x, algorithm: alg}
		for i, r := range capturedRequests(t, "xcap-iphone-03.pcap") {
			body, _ := io.ReadAll(r.Body)
			want := (&phone{t: t, x: plainServer}).once(r, body, "")
			w := p.send(r, body)
			if w.Code != want.Code || !bytes.Equal(w.Body.Bytes(), want.Body.Bytes()) || w.Code >= 400 {
				t.Fatalf("%s request %d %s %s: %d %s, without login %d", alg, i, r.Method, r.RequestURI, w.Code, w.Body, want.Code)
			}
			info, err := digest.Parse("Digest " + w.Header().Get("Authentication-Info"))
			params := map[string]string{"username": gbaBTID, "realm": p.challenge["realm"], "nonce": p.challenge["nonce"], "uri": r.RequestURI,
				"qop": "auth-int", "nc": info["nc"], "cnonce": info["cnonce"]}
			if proof := alg.Response(params, []byte(base64.StdEncoding.EncodeToString(gbaKs)), "", w.Body.Bytes()); err != nil || info["rspauth"] != proof {
				t.Errorf("%s request %d: Authentication-Info %v, want rspauth %s", alg, i, info, proof)
			}
		}
		if c := &x.GBA.Counters; b.asked != 1 || o.asked != 1 || c.Challenges.Load() != 1 || c.BadLogins.Load() != 0 || x.GBA.Sessions() != 1 {
			t.Errorf("%s: BSF asked %d times, HSS %d; %d challenges", alg, b.asked, o.asked, c.Challenges.Load())
		}
		if !strings.HasPrefix(b.name, "xcap.") {
			t.Errorf("key asked for %q", b.name)
		}
	}
}

func getRequest(user string) *http.Request {
	uri := "/simservs.ngn.etsi.org/users/" + user + "/simservs.xml"
	r := httptest.NewRequest(http.MethodGet, uri, nil)
	r.Host, r.RemoteAddr = "xcap.ims.mnc001.mcc001.pub.3gppnetwork.org", "198.18.8.16:49155"
	return r
}

const (
	mine   = "sip:+15550100001@ims.example.net"
	theirs = "sip:+15550100002@ims.example.net"
)

// A login opens the phone's own settings only, whichever way they are known.
func TestLoginOwner(t *testing.T) {
	for name, x := range map[string]struct {
		owners *owners
		users  []string
		user   string
		want   int
	}{
		"sh, own":              {&owners{users: mine}, nil, mine, 200},
		"sh, another's":        {&owners{users: mine}, nil, theirs, 409},
		"sh, HSS down":         {&owners{err: sh.ErrNoAnswer}, nil, mine, 503},
		"sh, unknown user":     {&owners{err: &sh.Error{Op: "UDR", Result: sh.Result{Code: sh.ErrorUserUnknown, Experimental: true}}}, nil, mine, 404},
		"sh, other error":      {&owners{err: &sh.Error{Op: "UDR", Result: sh.Result{Code: sh.ErrorCannotBeRead, Experimental: true}}}, nil, mine, 500},
		"guss, own (as tel)":   {nil, []string{"tel:+15550100001"}, mine, 200},
		"guss, another's":      {nil, []string{"tel:+15550100001"}, theirs, 409},
		"guss, none were sent": {nil, nil, mine, 500},
	} {
		cfg := GBAConfig{}
		if x.owners != nil {
			cfg.Owners = x.owners
		}
		s, b := loginServer(cfg)
		b.key.Users = x.users
		p := &phone{t: t, x: s}
		if w := p.send(getRequest(x.user), nil); w.Code != x.want {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// Without the private identity the HSS cannot be asked.
	s, b := loginServer(GBAConfig{Owners: &owners{users: mine}})
	b.key.IMPI = ""
	if w := (&phone{t: t, x: s}).send(getRequest(mine), nil); w.Code != http.StatusInternalServerError {
		t.Errorf("no IMPI: %d", w.Code)
	}
}

// Every way a login can be wrong gives a 401 or 400, and no settings.
func TestLoginRefused(t *testing.T) {
	for name, x := range map[string]struct {
		change func(map[string]string)
		want   int
	}{
		"wrong key":         {func(p map[string]string) { p["password"] = "x" }, 401},
		"unknown B-TID":     {func(p map[string]string) { p["username"] = "a@b" }, 401},
		"no B-TID":          {func(p map[string]string) { p["username"] = "" }, 401},
		"another realm":     {func(p map[string]string) { p["realm"] = "3GPP-bootstrapping@other.example" }, 401},
		"SIM key realm":     {func(p map[string]string) { p["realm"] = strings.Replace(p["realm"], "@", "-uicc@", 1) }, 401},
		"another algorithm": {func(p map[string]string) { p["algorithm"] = "SHA-256" }, 401},
		"qop auth":          {func(p map[string]string) { p["qop"] = "auth" }, 401},
		"no qop":            {func(p map[string]string) { delete(p, "qop") }, 401},
		"made-up nonce":     {func(p map[string]string) { p["nonce"] = strings.Repeat("00", 24) }, 401},
		"another uri":       {func(p map[string]string) { p["uri"] = "/other" }, 400},
		"another host":      {func(p map[string]string) { p["uri"] = "http://other.example" + p["uri"] }, 400},
		"no uri":            {func(p map[string]string) { delete(p, "uri") }, 400},
		"no cnonce":         {func(p map[string]string) { delete(p, "cnonce") }, 400},
		"nc not hex":        {func(p map[string]string) { p["nc"] = "0000000x" }, 400},
		"nc 0":              {func(p map[string]string) { p["nc"] = "00000000" }, 401},
	} {
		s, _ := loginServer(GBAConfig{Owners: &owners{users: mine}})
		w := (&phone{t: t, x: s, change: x.change}).send(getRequest(mine), nil)
		if w.Code != x.want || w.Body.Len() != 0 || w.Header().Get("Authentication-Info") != "" || (w.Code == 401) != (len(w.Header()["WWW-Authenticate"]) == 1) {
			t.Errorf("%s: %d %v %s", name, w.Code, w.Header(), w.Body)
		}
		if stale := strings.Contains(strings.Join(w.Header()["WWW-Authenticate"], ""), "stale=true"); stale != (name == "made-up nonce" || name == "nc 0") {
			t.Errorf("%s: stale %v", name, stale)
		}
	}
	for err, want := range map[error]int{zn.ErrNoAnswer: 503, zn.ErrNotAuthorized: 500} {
		s, b := loginServer(GBAConfig{})
		b.err = err
		if w := (&phone{t: t, x: s}).send(getRequest(mine), nil); w.Code != want {
			t.Errorf("%v: %d", err, w.Code)
		}
	}
	s, _ := loginServer(GBAConfig{})
	for name, x := range map[string]struct {
		change func(*http.Request)
		want   int
	}{
		"another network": {func(r *http.Request) { r.RemoteAddr = "203.0.113.1:5" }, 403},
		"no name":         {func(r *http.Request) { r.Host = "192.0.2.1" }, 400},
		"Basic":           {func(r *http.Request) { r.Header.Set("Authorization", "Basic abc") }, 401},
		"malformed":       {func(r *http.Request) { r.Header.Set("Authorization", `Digest username="`) }, 400},
		"two":             {func(r *http.Request) { r.Header["Authorization"] = []string{"Digest a=b", "Digest a=b"} }, 400},
		"long body":       {func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(strings.Repeat("a", 1<<17))) }, 413},
	} {
		r := getRequest(mine)
		x.change(r)
		if w := do(s, r); w.Code != x.want {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

// The body is part of the login; with qop auth, when offered, it is not.
func TestLoginBody(t *testing.T) {
	r := getRequest(mine)
	r.Method = http.MethodPut
	r.RequestURI += "/~~/simservs/ss:communication-waiting?" + query
	r.Header.Set("Content-Type", TypeElement)
	for _, qop := range []string{"auth-int", "auth"} {
		s, _ := loginServer(GBAConfig{Owners: &owners{users: mine}, AllowAuth: qop == "auth"})
		p := &phone{t: t, x: s, change: func(p map[string]string) { p["qop"] = qop }}
		p.read(p.once(r, []byte(cwOff), ""))
		if want := map[string]string{"auth-int": "auth-int", "auth": "auth,auth-int"}[qop]; p.challenge["qop"] != want {
			t.Errorf("offered %q, want %q", p.challenge["qop"], want)
		}
		w := p.once(r, []byte(strings.Replace(cwOff, "false", "true", 1)), p.sign(r, []byte(cwOff)))
		if changed := w.Code < 300; changed != (qop == "auth") {
			t.Errorf("%s: a body changed on the way: %d", qop, w.Code)
		}
	}
}

// A request is taken once, also when others came between; a nonce of another
// process, or one long gone, only costs a new challenge with stale.
func TestLoginReplay(t *testing.T) {
	s, b := loginServer(GBAConfig{Owners: &owners{users: mine}})
	r := getRequest(mine)
	p := &phone{t: t, x: s}
	p.read(p.once(r, nil, ""))
	first := p.sign(r, nil)
	stale := func(w *httptest.ResponseRecorder) bool {
		return w.Code == 401 && strings.Contains(w.Header()["WWW-Authenticate"][0], "stale=true")
	}
	if w := p.once(r, nil, first); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if !stale(p.once(r, nil, first)) {
		t.Error("a request was taken twice")
	}
	for range 2 * maxNonces {
		p.read(p.once(r, nil, ""))
		if w := p.once(r, nil, p.sign(r, nil)); w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if !stale(p.once(r, nil, first)) {
		t.Error("a request was taken again after many nonces")
	}
	for _, x := range s.GBA.sessions {
		if len(x.seen) > maxNonces {
			t.Errorf("%d nonces kept", len(x.seen))
		}
	}
	// After a restart: the key is asked for again, the nonce is unknown.
	s.GBA = NewGBA(s.GBA.cfg)
	if w := p.once(r, nil, p.sign(r, nil)); !stale(w) {
		t.Error(w.Code)
	} else if p.read(w); p.once(r, nil, p.sign(r, nil)).Code != 200 || b.asked != 2 {
		t.Errorf("after a restart; BSF asked %d times", b.asked)
	}
}

// The login ends with its key, and is then forgotten.
func TestLoginExpires(t *testing.T) {
	s, b := loginServer(GBAConfig{Owners: &owners{users: mine}})
	r := getRequest(mine)
	p := &phone{t: t, x: s}
	if w := p.send(r, nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	end := b.key.Expires
	s.GBA.now = func() time.Time { return end }
	if w := p.send(r, nil); w.Code != 401 || strings.Contains(w.Header()["WWW-Authenticate"][0], "stale") {
		t.Errorf("%d %v", w.Code, w.Header())
	}
	b.key.Expires = b.key.Expires.Add(time.Hour)
	if w := p.send(r, nil); w.Code != 200 || s.GBA.Sessions() != 1 {
		t.Errorf("%d, %d logins held", w.Code, s.GBA.Sessions())
	}
}

// Nothing without the key gets past the login.
func FuzzLogin(f *testing.F) {
	s, _ := loginServer(GBAConfig{Owners: &owners{users: mine}})
	p := &phone{t: nil, x: s, challenge: map[string]string{"realm": realmPrefix + "xcap.ims.mnc001.mcc001.pub.3gppnetwork.org", "nonce": s.GBA.nonce()},
		change: func(p map[string]string) { p["password"] = "x" }}
	f.Add("xcap.ims.mnc001.mcc001.pub.3gppnetwork.org", p.sign(getRequest(mine), nil))
	f.Add("xcap.example.net:80", `Digest username="a", response="b", realm="3GPP-bootstrapping@xcap.example.net"`)
	f.Fuzz(func(t *testing.T, host, authorization string) {
		r := getRequest(mine)
		r.Host = host
		r.Header.Set("Authorization", authorization)
		if w := do(s, r); w.Code < 400 {
			t.Fatalf("%d for %q", w.Code, authorization)
		}
	})
}
