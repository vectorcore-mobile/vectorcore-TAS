// Derived from KimTel-Core-BSF by itskimffs (github.com/itskimffs/KimTel-Core-BSF,
// commit 2116635), used with permission; changes in ORIGIN.md.

// Package gba is the phone's side of the Generic Bootstrapping Architecture
// (3GPP TS 33.220, TS 24.109), for tests of a network: a SIM (usim.go), its
// login at a BSF over Ub (ue.go), and the key for an application server.
package gba

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
)

// UaHTTPDigest is the Ua security protocol identifier for HTTP Digest
// authentication according to TS 24.109 (TS 33.220 Annex H.3).
var UaHTTPDigest = []byte{0x01, 0x00, 0x00, 0x00, 0x02}

// KDF is the key derivation function of TS 33.220 Annex B.2: HMAC-SHA-256 of
// key over S = FC || P0 || L0 || P1 || L1 || ..., where each Li is the length
// of Pi in two octets.
func KDF(key []byte, fc byte, params ...[]byte) []byte {
	s := []byte{fc}
	for _, p := range params {
		s = append(s, p...)
		s = append(s, byte(len(p)>>8), byte(len(p)))
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(s)
	return mac.Sum(nil)
}

// KsNAF is the key for the server naf (its DNS name) with GBA_ME
// (TS 33.220 §4.5.2, §B.3): KDF(Ks, "gba-me", RAND, IMPI, NAF_Id), FC 0x01,
// where Ks is CK || IK.
func KsNAF(ck, ik, rand []byte, impi, naf string) []byte {
	ks := append(append([]byte{}, ck...), ik...)
	return KDF(ks, 0x01, []byte("gba-me"), rand, []byte(impi), append([]byte(naf), UaHTTPDigest...))
}

// Password is Ks_NAF as the Digest password (TS 24.109 §5.2.2.1 item 2).
func Password(ksNAF []byte) []byte { return []byte(base64.StdEncoding.EncodeToString(ksNAF)) }
