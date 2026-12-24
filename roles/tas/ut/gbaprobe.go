package ut

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// The GBA probe (setting xcap.gba_probe) is a lab switch that shows whether a
// phone starts the GBA login: every XCAP request is answered with the
// challenge of TS 24.109, and a phone that supports it then turns to the BSF.
// It authenticates nobody and grants nothing; docs/plans/xcap-auth.md step 1.

// gbaChallenge is the WWW-Authenticate value that asks the phone to bootstrap.
//
// TS 24.109 §5.2.4: a 401 whose realm starts with "3GPP-bootstrapping@"
// "shall trigger UE to run bootstrapping procedure over Ub interface";
// §5.2.2.1 item 3: after the "@" comes the FQDN of the NAF, the name the phone
// called, which it compares.
//
// qop and algorithm are the most widely usable values, so that a phone's
// silence is not caused by them: qop as in the example of TS 24.109 table
// B.3-2; algorithm MD5, which that clause allows "for backward compatibility".
// The real login (step 4) must choose both anew: the same clause wants
// "auth-int" outside TLS.
func gbaChallenge(naf string) string {
	return `Digest realm="3GPP-bootstrapping@` + naf + `", nonce="` + token() + `", algorithm=MD5, qop="auth,auth-int", opaque="` + token() + `"`
}

func token() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return hex.EncodeToString(b[:])
}

// hostName returns the DNS name of a Host header without its port, in lower
// case; ok is false for an address or anything that is not a DNS name.
func hostName(host string) (name string, ok bool) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if _, err := netip.ParseAddr(host); err == nil || host == "" {
		return "", false
	}
	for _, c := range []byte(host) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '.' {
			return "", false
		}
	}
	return strings.ToLower(host), true
}

// gbaProbe answers r while the probe is on.
func (x *Server) gbaProbe(r *http.Request, set *Settings) answer {
	name, ok := hostName(r.Host)
	// TS 23.003 §16.2: the BSF's name is "bsf." before a domain made from the
	// IMSI or the IMPI. In the lab it may point here. Looked at before the
	// source address, as a phone may use another APN for it.
	if ok && strings.HasPrefix(name, "bsf.") {
		x.log.InfoContext(r.Context(), "gba probe: the phone asks the BSF", "from", r.RemoteAddr, "host", r.Host,
			"method", r.Method, "uri", r.RequestURI, "user_agent", r.UserAgent(), "authorization", r.Header.Get("Authorization"))
		return plain(http.StatusNotFound, "gba probe: there is no BSF here")
	}
	if !allowed(r.RemoteAddr, set) {
		return notAllowed()
	}
	if !ok {
		return plain(http.StatusBadRequest, "gba probe: the Host header has no DNS name for the realm")
	}
	x.log.InfoContext(r.Context(), "gba probe: challenge", "from", r.RemoteAddr, "host", r.Host,
		"user_agent", r.UserAgent(), "with_authorization", r.Header.Get("Authorization") != "")
	return answer{status: http.StatusUnauthorized, challenge: gbaChallenge(name), why: "gba probe"}
}
