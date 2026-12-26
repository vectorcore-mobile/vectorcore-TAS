package ro

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

// AVPs of a balance enquiry: RFC 4006 §8.8 to §8.11 and §8.41, TS 32.299
// §7.2.172.
const (
	avpCurrencyCode     uint32 = 425
	avpExponent         uint32 = 429
	avpRequestedAction  uint32 = 436
	avpUnitValue        uint32 = 445
	avpValueDigits      uint32 = 447
	avpRemainingBalance uint32 = 2021 // 3GPP
)

// checkBalance is Requested-Action CHECK_BALANCE (RFC 4006 §8.41): nothing is
// reserved or charged.
const checkBalance uint32 = 2

// maxExponent is the largest exponent of an amount taken, either way: an
// Integer64 has 19 digits, so beyond it there is no amount of money.
const maxExponent = 18

// ErrNoBalance: the OCS answered without the amount, which is optional (TS
// 32.299 table 6.4.3.1, "OC").
var ErrNoBalance = errors.New("ro: no Remaining-Balance in the answer")

// Money is an amount: Digits * 10^Exponent (RFC 4006 §8.8).
type Money struct {
	Digits   int64
	Exponent int32
	Currency uint32 // ISO 4217, numeric
}

// Floor writes the amount with this many decimals, rounded down.
func (m Money) Floor(decimals int) string {
	n := big.NewInt(m.Digits)
	shift := int64(m.Exponent) + int64(decimals)
	pow := func(e int64) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(e), nil) }
	if shift >= 0 {
		n.Mul(n, pow(shift))
	} else {
		n.Div(n, pow(-shift)) // towards minus infinity: the divisor is positive
	}
	sign := ""
	if n.Sign() < 0 {
		sign = "-"
		n.Neg(n)
	}
	s := n.String()
	if decimals == 0 {
		return sign + s
	}
	if len(s) <= decimals {
		s = strings.Repeat("0", decimals+1-len(s)) + s
	}
	return sign + s[:len(s)-decimals] + "." + s[len(s)-decimals:]
}

// Balance asks what is left on a user's account: a one time event (RFC 4006
// §6.2). Each OCS has Tx to answer; §6.5 — for CHECK_BALANCE the client "SHOULD
// forward the request messages to an alternative credit-control server".
func (c *Client) Balance(ctx context.Context, sv Service) (Money, error) {
	if err := sv.validate(); err != nil {
		return Money{}, err
	}
	if c.send == nil {
		return Money{}, errors.New("ro: not attached")
	}
	hosts := c.cfg.DestinationHosts
	if len(hosts) == 0 {
		hosts = []string{""} // an agent chooses
	}
	r := ccr{sessionID: codec.NewSessionID(c.cfg.OriginHost), typ: Event, at: time.Now()}
	var err error
	for _, host := range hosts {
		m := r.message(c.cfg, host, sv)
		if err != nil {
			// RFC 6733 §3 — T: a possible duplicate, sent again after a failure.
			m.Header.Flags |= codec.FlagRetransmit
		}
		var ans *codec.Message
		tx, cancel := context.WithTimeout(ctx, c.cfg.Tx)
		ans, err = c.send.Request(tx, m)
		cancel()
		if ctx.Err() != nil {
			return Money{}, ctx.Err() // nobody waits any more
		}
		if err != nil {
			continue
		}
		a, bad := ReadAnswer(ans)
		if a.Result == codec.DiameterTooBusy || a.Result == codec.DiameterUnableToDeliver || a.Result == ResultLoopDetected {
			err = fmt.Errorf("ro: not delivered (%d)", a.Result)
			continue
		}
		c.heard(text(ans, codec.CodeOriginHost))
		switch {
		case bad != nil:
			return Money{}, bad
		case !success(a.Result):
			return Money{}, fmt.Errorf("ro: refused by the OCS (%d)", a.Result)
		}
		return readBalance(ans)
	}
	c.unheard(false)
	return Money{}, fmt.Errorf("ro: no OCS answered: %w", err)
}

// readBalance reads Remaining-Balance (TS 32.299 §7.2.172): Unit-Value and
// Currency-Code, both required.
func readBalance(m *codec.Message) (Money, error) {
	x := m.FindAVP(avpRemainingBalance, gpp)
	if x == nil {
		return Money{}, ErrNoBalance
	}
	bad := func(err error) (Money, error) { return Money{}, fmt.Errorf("ro: Remaining-Balance: %w", err) }
	kids, err := codec.DecodeGrouped(x)
	if err != nil {
		return bad(err)
	}
	var out Money
	var digits, currency bool
	for _, k := range kids {
		if k.VendorID != 0 {
			continue
		}
		switch k.Code {
		case avpCurrencyCode:
			if out.Currency, err = k.Uint32(); err != nil {
				return bad(err)
			}
			currency = true
		case avpUnitValue:
			unit, err := codec.DecodeGrouped(k)
			if err != nil {
				return bad(err)
			}
			for _, u := range unit {
				switch {
				case u.VendorID != 0:
				case u.Code == avpValueDigits:
					if len(u.Data) != 8 { // Integer64
						return bad(errors.New("Value-Digits is not 8 bytes"))
					}
					out.Digits, digits = int64(binary.BigEndian.Uint64(u.Data)), true
				case u.Code == avpExponent:
					// "The absence of the exponent part MUST be interpreted as an
					// exponent equal to zero" (RFC 4006 §8.8).
					v, err := u.Uint32()
					if err != nil {
						return bad(err)
					}
					out.Exponent = int32(v)
				}
			}
		}
	}
	if !digits || !currency {
		return bad(errors.New("the value or the currency is missing"))
	}
	if out.Exponent > maxExponent || out.Exponent < -maxExponent {
		return bad(fmt.Errorf("exponent %d", out.Exponent))
	}
	return out, nil
}
