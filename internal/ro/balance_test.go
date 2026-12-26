package ro

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"vectorcore-tas/internal/diameter/codec"
	"vectorcore-tas/internal/ro/rotest"
)

func TestFloor(t *testing.T) {
	for _, x := range []struct {
		digits   int64
		exp      int32
		decimals int
		want     string
	}{{100000, -4, 2, "10.00"}, {98700, -4, 2, "9.87"}, {5, -2, 2, "0.05"}, {99999, -4, 2, "9.99"}, {0, -4, 2, "0.00"},
		{23, -1, 2, "2.30"}, {12, 0, 2, "12.00"}, {12, 3, 0, "12000"}, {19, -1, 0, "1"}, {-50, -4, 2, "-0.01"}, {-12345, -2, 2, "-123.45"},
		{1234567891200, -4, 2, "123456789.12"}, {math.MaxInt64, 18, 1, "9223372036854775807000000000000000000.0"}, {math.MinInt64, 0, 0, "-9223372036854775808"}} {
		if got := (Money{Digits: x.digits, Exponent: x.exp}).Floor(x.decimals); got != x.want {
			t.Errorf("%d e%d, %d: %s, want %s", x.digits, x.exp, x.decimals, got, x.want)
		}
	}
}

func balanceClient(t *testing.T, o *rotest.OCS, change func(*Config)) *Client {
	cfg := testConfig()
	if change != nil {
		change(&cfg)
	}
	c, err := New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	c.Attach(o)
	return c
}

// RFC 4006 §6.2, TS 32.299 table 6.4.2.1.
func TestBalance(t *testing.T) {
	o := rotest.New(map[string]int{user: 100})
	o.Hook = func(rotest.Request) *rotest.Reply {
		return &rotest.Reply{Result: 2001, Balance: rotest.Money(98700, -4, 840)}
	}
	c := balanceClient(t, o, nil)
	m, err := c.Balance(context.Background(), service())
	if err != nil || m != (Money{98700, -4, 840}) {
		t.Fatalf("%+v %v", m, err)
	}
	r := o.Requests()[0]
	if r.Type != rotest.Event || r.Number != 0 || r.Action != 2 || r.Context != "17.32260@3gpp.org" || len(r.Subscriptions) != 1 || r.Subscriptions[0] != user ||
		r.Host != "ocs1.example.net" || r.Requested != -1 || r.Message.FindAVP(456, 0) != nil || r.Retransmitted {
		t.Errorf("%+v", r)
	}
	if h := c.Health(); h.LastAnswer.IsZero() || h.Failures != 0 || c.Sessions() != 0 {
		t.Errorf("%+v", h)
	}
}

func TestBalanceNone(t *testing.T) {
	unit := func(kids ...*codec.AVP) *codec.AVP { return group(avpRemainingBalance, gpp, mand, kids...) }
	digits := func(b ...byte) *codec.AVP { return codec.NewOctetString(avpValueDigits, 0, mand, b) }
	money := u32(avpCurrencyCode, 0, 840)
	eight := digits(0, 0, 0, 0, 0, 0, 0, 7)
	for name, x := range map[string]struct {
		rep  *rotest.Reply
		want string // "": no error
	}{
		"no amount":     {nil, ErrNoBalance.Error()},
		"unknown user":  {&rotest.Reply{Result: 5030}, "ro: refused by the OCS (5030)"},
		"no exponent":   {&rotest.Reply{Result: 2001, Balance: unit(group(avpUnitValue, 0, mand, eight), money)}, ""},
		"no currency":   {&rotest.Reply{Result: 2001, Balance: unit(group(avpUnitValue, 0, mand, eight))}, "ro: Remaining-Balance: the value or the currency is missing"},
		"no digits":     {&rotest.Reply{Result: 2001, Balance: unit(group(avpUnitValue, 0, mand), money)}, "ro: Remaining-Balance: the value or the currency is missing"},
		"short digits":  {&rotest.Reply{Result: 2001, Balance: unit(group(avpUnitValue, 0, mand, digits(1)), money)}, "ro: Remaining-Balance: Value-Digits is not 8 bytes"},
		"huge exponent": {&rotest.Reply{Result: 2001, Balance: rotest.Money(1, 2000000000, 840)}, "ro: Remaining-Balance: exponent 2000000000"},
	} {
		o := rotest.New(map[string]int{user: 100})
		o.Hook = func(rotest.Request) *rotest.Reply { return x.rep }
		m, err := balanceClient(t, o, nil).Balance(context.Background(), service())
		switch {
		case x.want == "" && (err != nil || m != (Money{7, 0, 840})), x.want != "" && (err == nil || err.Error() != x.want):
			t.Errorf("%s: %+v %v", name, m, err)
		}
	}
	if _, err := balanceClient(t, rotest.New(nil), nil).Balance(context.Background(), Service{ContextID: "x"}); err == nil {
		t.Error("no user, no error")
	}
}

// RFC 4006 §6.5 — another OCS is asked when one does not answer.
func TestBalanceOtherOCS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, first := range []rotest.Reply{{Silent: true}, {Err: errors.New("down")}, {Result: 3004}, {Result: 3002}} {
			o := rotest.New(nil)
			o.Hook = func(r rotest.Request) *rotest.Reply {
				if r.Host == "ocs1.example.net" {
					return &first
				}
				return &rotest.Reply{Result: 2001, Balance: rotest.Money(1, 0, 840)}
			}
			c := balanceClient(t, o, nil)
			if m, err := c.Balance(context.Background(), service()); err != nil || m.Digits != 1 {
				t.Errorf("%+v: %+v %v", first, m, err)
			}
			if l := o.Requests(); len(l) != 2 || !l[1].Retransmitted || l[0].Session != l[1].Session {
				t.Errorf("%+v", l)
			}
		}
		// Nobody answers: Tx for each.
		o := rotest.New(nil)
		o.Hook = func(rotest.Request) *rotest.Reply { return &rotest.Reply{Silent: true} }
		c := balanceClient(t, o, nil)
		from := time.Now()
		if _, err := c.Balance(context.Background(), service()); err == nil || time.Since(from) != 20*time.Second || c.Health().Failures != 1 {
			t.Errorf("%v after %v, %+v", err, time.Since(from), c.Health())
		}
		// The user gave up: no other OCS is asked, and it is no failure of theirs.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := c.Balance(ctx, service()); !errors.Is(err, context.DeadlineExceeded) || len(o.Requests()) != 3 || c.Health().Failures != 1 {
			t.Errorf("%v, %d requests", err, len(o.Requests()))
		}
		// Without hosts an agent chooses, once.
		o = rotest.New(map[string]int{user: 1})
		c = balanceClient(t, o, func(c *Config) { c.DestinationHosts = nil })
		if _, err := c.Balance(context.Background(), service()); !errors.Is(err, ErrNoBalance) || o.Requests()[0].Host != "" {
			t.Error(err)
		}
	})
}

func FuzzBalance(f *testing.F) {
	f.Add(rotest.Money(98700, -4, 840).Data)
	f.Fuzz(func(t *testing.T, b []byte) {
		m := codec.NewRequest(CmdCreditControl, AppID).Add(codec.NewOctetString(avpRemainingBalance, gpp, mand, b)).Build()
		if v, err := readBalance(m); err == nil {
			v.Floor(2)
		}
	})
}
