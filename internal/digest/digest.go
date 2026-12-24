// Derived from KimTel-Core-BSF by itskimffs (github.com/itskimffs/KimTel-Core-BSF,
// commit 2116635), used with permission; changes in ORIGIN.md.

// Package digest is HTTP Digest authentication (RFC 7616), the calculations only: with MD5 or SHA-256, qop auth or
// auth-int.
package digest

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

// Errors of Parse.
var (
	ErrNotDigest = errors.New("not Digest credentials")
	ErrMalformed = errors.New("malformed Digest parameters")
)

// Parse reads the parameters of a "Digest ..." header value (RFC 7616 §3.4, RFC 7235 §2.1). Names are returned in
// lower case. A parameter given twice is an error: RFC 7235 §2.1, "each parameter name MUST only occur once per
// challenge".
func Parse(header string) (map[string]string, error) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(header), " ")
	if !strings.EqualFold(scheme, "Digest") {
		return nil, ErrNotDigest
	}
	params := map[string]string{}
	for {
		// RFC 7230 §7: a list may have empty elements.
		rest = strings.TrimLeft(rest, " \t\r\n,")
		if rest == "" {
			return params, nil
		}
		name, after, found := strings.Cut(rest, "=")
		name = strings.ToLower(strings.TrimRight(name, " \t"))
		if !found || !token(name) {
			return nil, ErrMalformed
		}
		if _, twice := params[name]; twice {
			return nil, ErrMalformed
		}
		after = strings.TrimLeft(after, " \t\r\n")
		var value string
		if strings.HasPrefix(after, `"`) {
			var b strings.Builder
			i := 1
			for ; i < len(after) && after[i] != '"'; i++ {
				if after[i] == '\\' {
					if i++; i == len(after) {
						return nil, ErrMalformed
					}
				}
				b.WriteByte(after[i])
			}
			if i >= len(after) {
				return nil, ErrMalformed // no closing quote
			}
			value, rest = b.String(), strings.TrimLeft(after[i+1:], " \t\r\n")
			if rest != "" && rest[0] != ',' {
				return nil, ErrMalformed
			}
		} else {
			end := strings.IndexByte(after, ',')
			if end < 0 {
				end = len(after)
			}
			value, rest = strings.TrimRight(after[:end], " \t\r\n"), after[end:]
			if !token(value) {
				return nil, ErrMalformed
			}
		}
		params[name] = value
	}
}

// token reports a token of RFC 7230 §3.2.6.
func token(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return s != ""
}

// Algorithm names a hash as RFC 7616 §6.1 registers it.
type Algorithm string

// The algorithms calculated here.
const (
	MD5    Algorithm = "MD5"
	SHA256 Algorithm = "SHA-256"
)

func (a Algorithm) h(s string) string {
	if a == SHA256 {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Response is the request-digest of RFC 7616 §3.4.1 with qop auth or auth-int. method is empty for rspauth, the
// server's answer in Authentication-Info (§3.5); body is the request's body, or for rspauth the response's, and counts
// only with qop auth-int.
func (a Algorithm) Response(params map[string]string, password []byte, method string, body []byte) string {
	ha1 := a.h(params["username"] + ":" + params["realm"] + ":" + string(password))
	a2 := method + ":" + params["uri"]
	if params["qop"] == "auth-int" {
		a2 += ":" + a.h(string(body))
	}
	return a.h(ha1 + ":" + params["nonce"] + ":" + params["nc"] + ":" + params["cnonce"] + ":" + params["qop"] + ":" + a.h(a2))
}

// Quote makes a quoted-string.
func Quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
