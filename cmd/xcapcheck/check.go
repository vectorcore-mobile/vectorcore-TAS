package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/digest"
	"vectorcore-tas/internal/gba"
)

// Config is the configuration file.
type Config struct {
	SIM struct {
		IMPI string `yaml:"impi"`
		K    string `yaml:"k"`
		OPc  string `yaml:"opc"`
	} `yaml:"sim"`
	BSF  Server `yaml:"bsf"`
	XCAP Server `yaml:"xcap"`
	// Own is the test SIM's own public identity, Other another user's.
	Own     string          `yaml:"own"`
	Other   string          `yaml:"other"`
	Timeout config.Duration `yaml:"timeout"`

	usim gba.USIM
}

// Server is where a server is reached.
type Server struct {
	Name    string `yaml:"name"`
	Address string `yaml:"address"` // "": Name by DNS, port 80
}

// Validate reports every problem at once.
func (c *Config) Validate() error {
	var errs []error
	key := func(path, v string, to *[16]byte) {
		b, err := hex.DecodeString(v)
		if err != nil || len(b) != 16 {
			errs = append(errs, errors.New(path+" must be 32 hexadecimal digits")) // the value is a secret: not shown
			return
		}
		copy(to[:], b)
	}
	key("sim.k", c.SIM.K, &c.usim.K)
	key("sim.opc", c.SIM.OPc, &c.usim.OPc)
	need := func(ok bool, msg string) {
		if !ok {
			errs = append(errs, errors.New(msg))
		}
	}
	need(strings.Contains(c.SIM.IMPI, "@"), "sim.impi must be a private identity, as <IMSI>@ims.mnc001.mcc001.3gppnetwork.org")
	need(c.BSF.Name != "", "bsf.name must not be empty")
	need(c.XCAP.Name != "", "xcap.name must not be empty")
	for _, s := range []Server{c.BSF, c.XCAP} {
		if s.Address != "" {
			_, _, err := net.SplitHostPort(s.Address)
			need(err == nil, fmt.Sprintf("address %q must be host:port", s.Address))
		}
	}
	need(strings.HasPrefix(c.Own, "sip:"), "own must be a sip: URI")
	need(strings.HasPrefix(c.Other, "sip:"), "other must be a sip: URI")
	need(!strings.EqualFold(c.Own, c.Other), "own and other must be two users")
	need(c.Timeout > 0, "timeout must be positive")
	return errors.Join(errs...)
}

// errFailed means that a check failed; the report says which.
var errFailed = errors.New("a check failed")

// never is an entity tag no document has. A PUT or DELETE with
// If-Match: "xcapcheck-never" cannot change anything (RFC 9110 §13.1.1): a
// server that does not refuse the user answers 412.
const never = `"xcapcheck-never"`

const element = "/~~/simservs/communication-diversion"

// run is one run of the checks.
type run struct {
	c      *Config
	http   *http.Client
	out    io.Writer
	login  *gba.Login
	ch     map[string]string // the server's last challenge
	count  uint32            // uses of its nonce
	failed int
}

// Run does the checks and writes the report to out.
func (c *Config) Run(ctx context.Context, out io.Writer) error {
	at := map[string]string{}
	for _, s := range []Server{c.BSF, c.XCAP} {
		if s.Address != "" {
			at[net.JoinHostPort(strings.ToLower(s.Name), "80")] = s.Address
		}
	}
	var d net.Dialer
	tr := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if a := at[strings.ToLower(addr)]; a != "" {
			addr = a
		}
		return d.DialContext(ctx, network, addr)
	}}
	defer tr.CloseIdleConnections()
	x := &run{c: c, out: out, http: &http.Client{Transport: tr, Timeout: time.Duration(c.Timeout),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}

	if err := x.first(ctx); err != nil {
		return err
	}
	var err error
	if x.login, err = gba.Bootstrap(ctx, x.http, c.usim, c.SIM.IMPI, c.BSF.Name); err != nil {
		return err
	}
	x.say(true, "the SIM logs in at the BSF", "until "+x.login.Expires)
	if err := x.wrongKey(ctx); err != nil {
		return err
	}
	// Without this one the refusals below would prove nothing.
	if ok, err := x.want(ctx, "own settings", http.StatusOK, http.MethodGet, c.Own, "", nil); err != nil || !ok {
		return errors.Join(err, errFailed)
	}
	if err := x.others(ctx); err != nil {
		return err
	}
	if _, err := x.want(ctx, "own settings again", http.StatusOK, http.MethodGet, c.Own, element, nil); err != nil {
		return err
	}
	if x.failed > 0 {
		fmt.Fprintf(out, "\nFAILED: %d\n", x.failed)
		return errFailed
	}
	fmt.Fprintln(out, "\nAll passed: this SIM gets its own settings and not the other user's.")
	return nil
}

func (x *run) say(ok bool, what, more string) {
	r := "PASS"
	if !ok {
		r = "FAIL"
		x.failed++
	}
	fmt.Fprintf(x.out, "%s  %s: %s\n", r, what, more)
}

// first asks without a login. TS 24.109 §5.2.4: the realm of the 401 starts
// with "3GPP-bootstrapping@".
func (x *run) first(ctx context.Context) error {
	res, _, err := x.once(ctx, http.MethodGet, x.c.Own, "", nil, nil)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("the XCAP server answered %s to a request without login, not 401: is xcap.authentication \"gba\", and is this host in xcap.allowed_sources?", res.Status)
	}
	want := "3GPP-bootstrapping@" + x.c.XCAP.Name
	ok := strings.EqualFold(x.ch["realm"], want)
	x.say(ok, "no login", res.Status+", realm "+x.ch["realm"])
	if !ok {
		return errFailed
	}
	return nil
}

// wrongKey logs in with the right name and a wrong key.
func (x *run) wrongKey(ctx context.Context) error {
	res, _, err := x.once(ctx, http.MethodGet, x.c.Own, "", nil, []byte("wrong"))
	if err != nil {
		return err
	}
	x.say(res.StatusCode == http.StatusUnauthorized, "login with a wrong key", res.Status)
	return nil
}

// others asks for the other user's settings in every way there is to name
// them. Refused is 409 (TS 24.623 §6.2).
func (x *run) others(ctx context.Context) error {
	own, other := x.c.Own, x.c.Other
	forms := []struct{ what, xui string }{
		{"other user", other},
		{"other user, with a display name", `"Test" <` + other + ">"},
		{"other user, user=phone", other + ";user=phone"},
	}
	if user, _, _ := strings.Cut(strings.TrimPrefix(other, "sip:"), "@"); strings.HasPrefix(user, "+") {
		forms = append(forms, struct{ what, xui string }{"other user, tel URI", "tel:" + user})
	}
	for _, f := range forms {
		if err := x.refused(ctx, f.what, http.MethodGet, f.xui, "", nil); err != nil {
			return err
		}
	}
	rest := []struct {
		what, method, xui, node string
		h                       http.Header
	}{
		{"other user, one service", http.MethodGet, other, element, nil},
		{"other user, with my name in the header", http.MethodGet, other, "", intended(own)},
		{"my document, with the other name in the header", http.MethodGet, own, "", intended(other)},
		{"change the other user's (harmless)", http.MethodPut, other, element, http.Header{"If-Match": {never}, "Content-Type": {"application/xcap-el+xml"}}},
		{"delete the other user's (harmless)", http.MethodDelete, other, element, http.Header{"If-Match": {never}}},
	}
	for _, r := range rest {
		if err := x.refused(ctx, r.what, r.method, r.xui, r.node, r.h); err != nil {
			return err
		}
	}
	return nil
}

func intended(user string) http.Header {
	return http.Header{"X-3gpp-Intended-Identity": {`"` + user + `"`}}
}

// refused checks for a 409 that is about the user. A PUT can get a 409 for its
// body too (RFC 4825 §11), which would prove nothing.
func (x *run) refused(ctx context.Context, what, method, xui, node string, h http.Header) error {
	res, body, err := x.send(ctx, method, xui, node, h)
	if err != nil {
		return err
	}
	ok := res.StatusCode == http.StatusConflict && bytes.Contains(body, []byte("constraint-failure"))
	more := res.Status
	switch {
	case ok:
		more += ", refused"
	case res.StatusCode == http.StatusOK, res.StatusCode == http.StatusPreconditionFailed:
		more += ": THE SERVER LETS THIS SIM IN. Switch XCAP off until this is solved"
	case res.StatusCode == http.StatusNotFound:
		more += ": the HSS does not know the user, so nothing is proven; name one that exists"
	default:
		more += ": not refused as another user's"
	}
	x.say(ok, what, more)
	return nil
}

func (x *run) want(ctx context.Context, what string, status int, method, xui, node string, h http.Header) (bool, error) {
	res, _, err := x.send(ctx, method, xui, node, h)
	if err != nil {
		return false, err
	}
	ok := res.StatusCode == status
	x.say(ok, what, res.Status)
	return ok, nil
}

// send makes a request with the login. A stale nonce is renewed once
// (RFC 7616 §3.3).
func (x *run) send(ctx context.Context, method, xui, node string, h http.Header) (*http.Response, []byte, error) {
	password := x.login.Password(strings.ToLower(x.c.XCAP.Name))
	res, body, err := x.once(ctx, method, xui, node, h, password)
	if err == nil && res.StatusCode == http.StatusUnauthorized && strings.EqualFold(x.ch["stale"], "true") {
		res, body, err = x.once(ctx, method, xui, node, h, password)
	}
	return res, body, err
}

// once sends one request; password nil: without login.
func (x *run) once(ctx context.Context, method, xui, node string, h http.Header, password []byte) (*http.Response, []byte, error) {
	// TS 24.623 §5.2: the simservs document of the user xui.
	u := url.URL{Scheme: "http", Host: x.c.XCAP.Name, Path: "/simservs.ngn.etsi.org/users/" + xui + "/simservs.xml" + node}
	var body []byte
	if method == http.MethodPut {
		body = []byte(`<communication-diversion xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" active="false"/>`)
	}
	r, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	for k, v := range h {
		r.Header[k] = v
	}
	r.Header.Set("User-Agent", "xcapcheck 3gpp-gba") // TS 24.109 §B.3: the phone supports GBA
	var p map[string]string
	alg := digest.MD5
	if password != nil {
		if a := x.ch["algorithm"]; a != "" && !strings.EqualFold(a, string(digest.MD5)) {
			if !strings.EqualFold(a, string(digest.SHA256)) {
				return nil, nil, fmt.Errorf("the XCAP server's algorithm %q is not known here", a)
			}
			alg = digest.SHA256
		}
		x.count++
		p = gba.Answer(x.ch, x.login.BTID, r.URL.RequestURI(), password, alg, method, body, x.count)
		r.Header.Set("Authorization", gba.Header(p))
	}
	res, got, err := gba.Do(x.http, r)
	if err != nil {
		return nil, nil, err
	}
	if res.StatusCode == http.StatusUnauthorized {
		ch, err := digest.Parse(res.Header.Get("WWW-Authenticate"))
		if err != nil {
			return nil, nil, fmt.Errorf("the XCAP server's challenge: %w", err)
		}
		x.ch, x.count = ch, 0
	} else if p != nil {
		if err := gba.Verify(res, p, password, alg, got); err != nil {
			return nil, nil, fmt.Errorf("the XCAP server: %w", err)
		}
	}
	return res, got, nil
}
