package gba

import (
	"encoding/hex"
	"errors"
	"testing"
)

func h16(s string) (o [16]byte) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 16 {
		panic(s)
	}
	return [16]byte(b)
}

// Test set 1 of TS 35.207, as in vectorcore-hss internal/crypto/milenage_test.go.
func TestUSIM(t *testing.T) {
	u := USIM{K: h16("465b5ce8b199b49faa5f0a2ee238a6bc"), OPc: h16("cd63cb71954a9f4e48a5994e37a02baf")}
	// SQN ff9bb4d0b607 xor AK aa689c648370, AMF b9b9, MAC-A.
	autn := h16("55f328b43577b9b94a9ffac354dfafb3")
	res, ck, ik, err := u.Authenticate(h16("23553cbe9637a89d218ae64dae47bf35"), autn)
	if err != nil || hex.EncodeToString(res[:]) != "a54211d5e3ba50bf" ||
		ck != h16("b40ba9a3c58b2a05bbf0d987b21bf8cb") || ik != h16("f769bcd751044604127672711c6d3441") {
		t.Errorf("%x %x %x %v", res, ck, ik, err)
	}
	for i := range autn {
		bad := autn
		bad[i] ^= 1
		if _, _, _, err := u.Authenticate(h16("23553cbe9637a89d218ae64dae47bf35"), bad); !errors.Is(err, ErrMAC) {
			t.Errorf("AUTN changed at %d: %v", i, err)
		}
	}
}
