package ut

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/digest"
	"vectorcore-tas/internal/sh"
	"vectorcore-tas/internal/zn"
	"vectorcore-tas/roles/tas/store"
)

// The phones' login (setting xcap.authentication "gba"; docs/plans/xcap-auth.md
// step 4): HTTP Digest with the key of the phone's bootstrapping (Ua,
// TS 24.109 §5.2). The TAS is the NAF; it gets the key from the BSF over Zn.

// Keys gets the key of a login; *zn.Client is one.
type Keys interface {
	Key(ctx context.Context, btid, naf string) (zn.Key, error)
}

// Owners tells whether a private identity belongs to a public one;
// *sh.Client is one.
type Owners interface {
	Belongs(ctx context.Context, user, impi string) (bool, error)
}

// GBAConfig are the settings of the login.
type GBAConfig struct {
	Keys Keys
	// Owners is asked whose settings a phone may use. nil: the user security
	// settings that come with the key say it.
	Owners Owners
	// Algorithm of the challenge. TS 24.109 table B.3-2: SHA2-256,
	// SHA2-512/256, or MD5 "for backward compatibility".
	// OPEN: TS 24.109 writes "SHA2-256" where RFC 7616 §6.1 registers
	// "SHA-256" — which do phones take? The registered name is sent.
	Algorithm digest.Algorithm
	// AllowAuth offers qop "auth" beside "auth-int". TS 24.109 table B.3-2
	// has "auth" for connections inside TLS only: with it a request's body is
	// not protected.
	AllowAuth bool
}

// GBACounters are totals since start.
type GBACounters struct {
	Challenges atomic.Uint64 // 401
	BadLogins  atomic.Uint64 // answers to a challenge that are wrong
	NotOwner   atomic.Uint64 // requests for another user's settings
}

// GBA checks the phones' logins.
type GBA struct {
	Counters GBACounters

	cfg    GBAConfig
	secret [32]byte
	last   atomic.Uint64 // the number of the newest nonce
	now    func() time.Time

	mu       sync.Mutex
	sessions map[string]*session // by B-TID and server name
}

// session is a login the BSF gave the key of. It is kept until the key ends.
type session struct {
	password []byte // Ks_NAF, base64
	impi     string
	expires  time.Time

	mu sync.Mutex
	// users are the keys (store.Key) of the identities known to be the
	// phone's.
	users map[string]bool
	// seen is the highest nonce count used with each of the last nonces, and
	// floor the newest nonce no longer in it.
	seen  map[uint64]uint32
	floor uint64
}

// NewGBA makes the login check.
func NewGBA(cfg GBAConfig) *GBA {
	g := &GBA{cfg: cfg, now: time.Now, sessions: map[string]*session{}}
	_, _ = rand.Read(g.secret[:]) // never fails (crypto/rand)
	return g
}

// Sessions counts the logins held, ended ones not yet forgotten included.
func (g *GBA) Sessions() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.sessions)
}

// login is a request whose Digest is right.
type login struct {
	*session
	params map[string]string
}

// challenge is the 401. TS 24.109 §5.2.4: a realm that starts with
// "3GPP-bootstrapping@" "shall trigger UE to run bootstrapping procedure"; the
// rest is the server's name (§5.2.2.1 item 3). RFC 7616 §3.3: stale tells the
// phone that only the nonce was too old, its key is good.
func (g *GBA) challenge(name string, stale bool, why string) *answer {
	g.Counters.Challenges.Add(1)
	qop := "auth-int"
	if g.cfg.AllowAuth {
		qop = "auth,auth-int"
	}
	v := "Digest realm=" + digest.Quote(realmPrefix+name) + ", nonce=" + digest.Quote(g.nonce()) +
		", algorithm=" + string(g.cfg.Algorithm) + ", qop=" + digest.Quote(qop) + ", opaque=" + digest.Quote(token())
	if stale {
		v += ", stale=true"
	}
	return &answer{status: http.StatusUnauthorized, challenge: v, why: why}
}

const realmPrefix = "3GPP-bootstrapping@"

// A nonce is a number and its MAC, so nothing is kept for a challenge that is
// never answered.
func (g *GBA) nonce() string {
	b := binary.BigEndian.AppendUint64(nil, g.last.Add(1))
	return hex.EncodeToString(append(b, g.mac(b)...))
}

func (g *GBA) mac(b []byte) []byte {
	h := hmac.New(sha256.New, g.secret[:])
	h.Write(b)
	return h.Sum(nil)[:16]
}

// number is the number of a nonce made by this process.
func (g *GBA) number(nonce string) (uint64, bool) {
	b, err := hex.DecodeString(nonce)
	if err != nil || len(b) != 24 || !hmac.Equal(b[8:], g.mac(b[:8])) {
		return 0, false
	}
	return binary.BigEndian.Uint64(b), true
}

// maxNonces bounds the nonces remembered per login. A phone uses one, or a few
// on parallel connections.
const maxNonces = 16

// use takes a nonce count once (RFC 7616 §3.4, "allows the server to detect
// request replays"). false: used before, or the nonce is too old to know.
func (s *session) use(nonce uint64, nc uint32) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, ok := s.seen[nonce]; nonce <= s.floor || ok && nc <= last || nc == 0 {
		return false
	}
	s.seen[nonce] = nc
	if len(s.seen) > maxNonces {
		oldest := nonce
		for n := range s.seen {
			oldest = min(oldest, n)
		}
		delete(s.seen, oldest)
		s.floor = max(s.floor, oldest)
	}
	return true
}

// authenticate checks the login of r, whose body is body. It returns the login
// or the answer that refuses it.
func (g *GBA) authenticate(ctx context.Context, r *http.Request, body []byte) (*login, *answer) {
	bad := func(why string) (*login, *answer) {
		g.Counters.BadLogins.Add(1)
		a := plain(http.StatusBadRequest, why)
		return nil, &a
	}
	name, ok := hostName(r.Host)
	if !ok {
		return bad("the Host header has no DNS name for the login")
	}
	again := func(stale bool, why string) (*login, *answer) { return nil, g.challenge(name, stale, why) }
	h := r.Header.Values("Authorization")
	if len(h) == 0 {
		return again(false, "login needed")
	}
	if len(h) > 1 {
		return bad("more than one Authorization header")
	}
	p, err := digest.Parse(h[0])
	switch {
	case errors.Is(err, digest.ErrNotDigest):
		return again(false, "login needed: not Digest")
	case err != nil:
		return bad("Authorization: " + err.Error())
	case p["username"] == "" || p["response"] == "":
		return again(false, "login needed: no B-TID yet")
	case !strings.EqualFold(p["realm"], realmPrefix+name):
		// TS 24.109 §5.2.2.1 item 3: the NAF verifies the name in the realm.
		return again(false, "login for another server: "+p["realm"])
	case p["algorithm"] != "" && !strings.EqualFold(p["algorithm"], string(g.cfg.Algorithm)),
		p["algorithm"] == "" && g.cfg.Algorithm != digest.MD5:
		// RFC 7616 §3.4: algorithm is the one of the challenge; absent is MD5.
		return again(false, "algorithm "+p["algorithm"]+" was not offered")
	case p["qop"] != "auth-int" && (p["qop"] != "auth" || !g.cfg.AllowAuth):
		return again(false, "qop "+p["qop"]+" was not offered")
	case !sameURI(p["uri"], r, name):
		// RFC 7616 §3.4.6: a uri that is not the request's: 400.
		return bad("the login is for uri " + p["uri"])
	}
	nc, err := hex.DecodeString(p["nc"])
	if err != nil || len(nc) != 4 || p["cnonce"] == "" {
		return bad("cnonce or nc missing or wrong")
	}

	s, err := g.session(ctx, p["username"], name)
	switch {
	case errors.Is(err, zn.ErrUnknown):
		// TS 24.109 §5.2.5: a 401 makes the phone bootstrap again.
		return again(false, "the BSF does not know this login, or it is over")
	case errors.Is(err, zn.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		a := plain(http.StatusServiceUnavailable, err.Error())
		return nil, &a
	case err != nil:
		a := plain(http.StatusInternalServerError, err.Error())
		return nil, &a
	}
	want := g.cfg.Algorithm.Response(p, s.password, r.Method, body)
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(p["response"])), []byte(want)) != 1 {
		g.Counters.BadLogins.Add(1)
		return again(false, "wrong response")
	}
	n, ok := g.number(p["nonce"])
	if !ok || !s.use(n, binary.BigEndian.Uint32(nc)) {
		// The key is good, the nonce is not: from before a restart, or a replay.
		return again(true, "the nonce is not valid any more")
	}
	return &login{session: s, params: p}, nil
}

// session finds the login btid, or asks the BSF for its key.
func (g *GBA) session(ctx context.Context, btid, name string) (*session, error) {
	id := btid + "\x00" + name
	now := g.now()
	g.mu.Lock()
	s := g.sessions[id]
	g.mu.Unlock()
	if s != nil && now.Before(s.expires) {
		return s, nil
	}
	k, err := g.cfg.Keys.Key(ctx, btid, name)
	if err != nil {
		return nil, err
	}
	if !now.Before(k.Expires) {
		return nil, zn.ErrUnknown
	}
	// TS 24.109 §5.2.2.1 item 2: the password is Ks_NAF, base64.
	s = &session{password: []byte(base64.StdEncoding.EncodeToString(k.KsNAF)), impi: k.IMPI, expires: k.Expires,
		users: map[string]bool{}, seen: map[uint64]uint32{}}
	for _, u := range k.Users {
		if key, ok := store.Key(u); ok {
			s.users[key] = true
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, x := range g.sessions {
		if !now.Before(x.expires) {
			delete(g.sessions, i)
		}
	}
	if x := g.sessions[id]; x != nil {
		return x, nil // another request was faster; its nonce counts are in use
	}
	g.sessions[id] = s
	return s, nil
}

// owns reports whether the settings of user (a public identity, key its
// store.Key) belong to the phone that logged in.
func (g *GBA) owns(ctx context.Context, s *session, user, key string) (bool, error) {
	s.mu.Lock()
	known := s.users[key]
	s.mu.Unlock()
	if known {
		return true, nil
	}
	if g.cfg.Owners == nil {
		if len(s.users) == 0 {
			return false, errors.New("the BSF sends no user security settings with public identities: see xcap.gba.users_from")
		}
		return false, nil
	}
	if s.impi == "" {
		return false, errors.New("the BSF does not send the private identity, which xcap.gba.users_from \"sh\" needs")
	}
	id, ok := store.Identity(user)
	if !ok {
		return false, nil
	}
	yes, err := g.cfg.Owners.Belongs(ctx, id, s.impi)
	switch {
	case sh.IsResult(err, sh.ErrorUserUnknown):
		return false, fmt.Errorf("%w: %w", store.ErrUnknownUser, err)
	case errors.Is(err, sh.ErrNoAnswer):
		return false, fmt.Errorf("%w: %w", store.ErrUnavailable, err)
	case err != nil:
		return false, err
	}
	if yes {
		s.mu.Lock()
		s.users[key] = true
		s.mu.Unlock()
	}
	return yes, nil
}

// info is the Authentication-Info header of the answer to a login
// (TS 24.109 §B.3 step 7; RFC 7616 §3.5): the server proves that it has the
// key too, and with auth-int that body is its own.
func (g *GBA) info(l *login, body []byte) string {
	return "qop=" + l.params["qop"] + ", rspauth=" + digest.Quote(g.cfg.Algorithm.Response(l.params, l.password, "", body)) +
		", cnonce=" + digest.Quote(l.params["cnonce"]) + ", nc=" + l.params["nc"]
}

// sameURI reports whether the uri parameter names what was requested: the
// request target as sent, or the same as an absolute URI (RFC 7616 §3.4.6).
func sameURI(uri string, r *http.Request, name string) bool {
	if uri == "" || uri == r.RequestURI {
		return uri != ""
	}
	u, err := url.Parse(uri)
	return err == nil && u.IsAbs() && strings.EqualFold(u.Hostname(), name) && u.RequestURI() == r.RequestURI
}
