package gba

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"vectorcore-tas/internal/digest"
)

// maxReply bounds what is read of an answer.
const maxReply = 1 << 20

// Login is a finished bootstrapping.
type Login struct {
	BTID       string
	impi       string
	rand       []byte
	ck, ik     [16]byte
	Expires    string // as the BSF wrote it
	ServerName string // the BSF's Server header
}

// Password is the Digest password for the server naf.
func (l *Login) Password(naf string) []byte {
	return Password(KsNAF(l.ck[:], l.ik[:], l.rand, l.impi, naf))
}

// Bootstrap logs the SIM in at the BSF whose DNS name is bsf (Ub, TS 24.109
// §4 and Annex A): HTTP Digest AKAv1-MD5 (RFC 3310).
func Bootstrap(ctx context.Context, c *http.Client, u USIM, impi, bsf string) (*Login, error) {
	// TS 24.109 §4.2 a): the first request already names the user.
	p := map[string]string{"username": impi, "realm": bsf, "nonce": "", "uri": "/", "response": ""}
	res, _, err := get(ctx, c, bsf, Header(p))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusUnauthorized {
		return nil, fmt.Errorf("gba: the BSF answered %s to the first request, not 401", res.Status)
	}
	ch, err := digest.Parse(res.Header.Get("WWW-Authenticate"))
	if err != nil {
		return nil, fmt.Errorf("gba: the BSF's challenge: %w", err)
	}
	if !strings.EqualFold(ch["algorithm"], "AKAv1-MD5") {
		return nil, fmt.Errorf("gba: the BSF's algorithm is %q, not AKAv1-MD5", ch["algorithm"])
	}
	// RFC 3310 §3.2: the nonce is base64 of RAND, AUTN and server data.
	n, err := base64.StdEncoding.DecodeString(ch["nonce"])
	if err != nil || len(n) < 32 {
		return nil, errors.New("gba: the BSF's nonce holds no RAND and AUTN")
	}
	xres, ck, ik, err := u.Authenticate([16]byte(n[:16]), [16]byte(n[16:32]))
	if err != nil {
		return nil, err
	}
	p = Answer(ch, impi, "/", xres[:], digest.MD5, http.MethodGet, nil, 1)
	res, body, err := get(ctx, c, bsf, Header(p))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gba: the BSF answered %s to the login", res.Status)
	}
	// TS 24.109 §4.3: the phone authenticates the BSF.
	if err := Verify(res, p, xres[:], digest.MD5, body); err != nil {
		return nil, fmt.Errorf("gba: the BSF: %w", err)
	}
	var info struct {
		BTID     string `xml:"btid"`
		Lifetime string `xml:"lifetime"`
	}
	if err := xml.Unmarshal(body, &info); err != nil || info.BTID == "" {
		return nil, fmt.Errorf("gba: the BSF's answer has no B-TID (%v)", err)
	}
	return &Login{BTID: strings.TrimSpace(info.BTID), impi: impi, rand: n[:16], ck: ck, ik: ik,
		Expires: strings.TrimSpace(info.Lifetime), ServerName: res.Header.Get("Server")}, nil
}

func get(ctx context.Context, c *http.Client, host, authorization string) (*http.Response, []byte, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/", nil)
	if err != nil {
		return nil, nil, err
	}
	r.Header.Set("Authorization", authorization)
	return Do(c, r)
}

// Do sends r and reads the answer.
func Do(c *http.Client, r *http.Request) (*http.Response, []byte, error) {
	res, err := c.Do(r)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxReply))
	return res, b, err
}

// Answer makes the parameters that answer the challenge ch with qop auth-int
// (RFC 7616 §3.4). count is how often the nonce has been used, this time
// included.
func Answer(ch map[string]string, username, uri string, password []byte, a digest.Algorithm, method string, body []byte, count uint32) map[string]string {
	var cnonce [8]byte
	_, _ = rand.Read(cnonce[:]) // never fails (crypto/rand)
	p := map[string]string{"username": username, "realm": ch["realm"], "nonce": ch["nonce"], "uri": uri, "qop": "auth-int",
		"nc": fmt.Sprintf("%08x", count), "cnonce": hex.EncodeToString(cnonce[:])}
	for _, k := range []string{"algorithm", "opaque"} {
		if ch[k] != "" {
			p[k] = ch[k]
		}
	}
	p["response"] = a.Response(p, password, method, body)
	return p
}

// Verify checks the server's proof, rspauth in Authentication-Info
// (RFC 7616 §3.5), of the answer to a request made with p.
func Verify(res *http.Response, p map[string]string, password []byte, a digest.Algorithm, body []byte) error {
	i, err := digest.Parse("Digest " + res.Header.Get("Authentication-Info"))
	if err != nil {
		return fmt.Errorf("Authentication-Info: %w", err)
	}
	if !strings.EqualFold(i["rspauth"], a.Response(p, password, "", body)) {
		return errors.New("the server's proof (rspauth) is wrong or missing")
	}
	return nil
}

// Header writes an Authorization header.

func Header(p map[string]string) string {
	var l []string
	// RFC 7616 §3.4: these are quoted strings, the others are tokens.
	for _, k := range []string{"username", "realm", "nonce", "uri", "response", "cnonce", "opaque"} {
		if v, ok := p[k]; ok {
			l = append(l, k+"="+digest.Quote(v))
		}
	}
	for _, k := range []string{"algorithm", "qop", "nc"} {
		if v, ok := p[k]; ok {
			l = append(l, k+"="+v)
		}
	}
	return "Digest " + strings.Join(l, ", ")
}
