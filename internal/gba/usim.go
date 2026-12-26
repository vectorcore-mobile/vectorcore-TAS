package gba

import (
	"crypto/aes"
	"crypto/subtle"
	"errors"
)

// USIM is a SIM with the Milenage algorithms (TS 35.206) and their standard
// constants.
type USIM struct {
	K, OPc [16]byte
}

// ErrMAC means that the network's proof is wrong: another K or OPc in the HSS.
var ErrMAC = errors.New("gba: the network's AUTN does not fit the SIM's K and OPc")

// out is OUT = E_K(rot(TEMP xor OPc, r) xor c) xor OPc of TS 35.206 §4.1, with
// r in octets and c a constant whose last octet alone is not 0.
func (u USIM) out(temp [16]byte, r int, c byte) [16]byte {
	var in [16]byte
	for i := range in {
		in[i] = temp[(i+r)%16] ^ u.OPc[(i+r)%16]
	}
	in[15] ^= c
	return u.encrypt(in)
}

// encrypt is E_K(in) xor OPc.
func (u USIM) encrypt(in [16]byte) (out [16]byte) {
	b, _ := aes.NewCipher(u.K[:]) // 16 octets: never fails
	b.Encrypt(out[:], in[:])
	for i := range out {
		out[i] ^= u.OPc[i]
	}
	return out
}

// Authenticate checks AUTN and answers a challenge (TS 33.102 §6.3.3).
//
// A real SIM also refuses a sequence number it has seen (synchronisation
// failure). This one keeps none and takes every number.
func (u USIM) Authenticate(rand, autn [16]byte) (res [8]byte, ck, ik [16]byte, err error) {
	var temp [16]byte
	for i := range temp {
		temp[i] = rand[i] ^ u.OPc[i]
	}
	temp = u.encrypt(temp)
	for i := range temp {
		temp[i] ^= u.OPc[i] // TEMP itself has no OPc at the end
	}
	// f2 and f5: r2 = 0, c2 = 1.
	o2 := u.out(temp, 0, 1)
	// f1: OUT1 = E_K(TEMP xor rot(IN1 xor OPc, r1) xor c1) xor OPc with r1 = 64
	// bits, c1 = 0, IN1 = SQN || AMF || SQN || AMF.
	var in1, x [16]byte
	for i := range 8 {
		v := autn[i]
		if i < 6 {
			v ^= o2[i] // SQN = (SQN xor AK) xor AK
		}
		in1[i], in1[i+8] = v, v
	}
	for i := range x {
		x[i] = temp[i] ^ in1[(i+8)%16] ^ u.OPc[(i+8)%16]
	}
	mac := u.encrypt(x)
	if subtle.ConstantTimeCompare(mac[:8], autn[8:]) != 1 {
		return res, ck, ik, ErrMAC
	}
	copy(res[:], o2[8:])
	// f3: r3 = 32 bits, c3 = 2. f4: r4 = 64 bits, c4 = 4.
	return res, u.out(temp, 4, 2), u.out(temp, 8, 4), nil
}
