package imap

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"strings"
)

// DIGEST-MD5, RFC 2831, the only mechanism of TS.46 §2.1.1 (Authenticate). RFC
// 6331 calls it historic; TS.46 V3.0 still asks for it. Only the qop "auth".

type digest struct{ realm, nonce string }

func newDigest(realm string) digest { return digest{realm, rand.Text()} }

// challenge is digest-challenge, §2.1.1.
func (d digest) challenge() string {
	return `realm="` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(d.realm) + `",nonce="` + d.nonce + `",qop="auth",charset=utf-8,algorithm=md5-sess`
}

// response is what the client says, §2.1.2.
type response map[string]string

func (d digest) parse(s string) (response, error) {
	p, err := params(s)
	switch {
	case err != nil:
		return nil, err
	case p["username"] == "" || p["cnonce"] == "" || p["realm"] != d.realm || p["nonce"] != d.nonce || p["nc"] != "00000001",
		p["qop"] != "" && p["qop"] != "auth",
		!strings.HasPrefix(strings.ToLower(p["digest-uri"]), "imap/"),
		p["authzid"] != "" && p["authzid"] != p["username"]:
		return nil, errSyntax
	}
	return p, nil
}

// value is response-value, §2.1.2.1; with method "" that of rspauth, §2.1.3.
func (p response) value(password, method string) string {
	hash := func(s string) string { h := md5.Sum([]byte(s)); return string(h[:]) }
	h := func(s string) string { return hex.EncodeToString([]byte(hash(s))) }
	a1 := hash(p["username"]+":"+p["realm"]+":"+password) + ":" + p["nonce"] + ":" + p["cnonce"]
	if v := p["authzid"]; v != "" {
		a1 += ":" + v
	}
	a2 := method + ":" + p["digest-uri"]
	return h(h(a1) + ":" + p["nonce"] + ":" + p["nc"] + ":" + p["cnonce"] + ":auth:" + h(a2))
}

func (p response) right(password string) bool {
	return same(p["response"], p.value(password, "AUTHENTICATE"))
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
