package ro

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"vectorcore-tas/internal/diameter/codec"
	"vectorcore-tas/internal/ro/rotest"
)

const user = "15551230001"

func testConfig() Config {
	return Config{OriginHost: "tas.example.net", OriginRealm: "example.net", DestinationRealm: "example.net",
		DestinationHosts: []string{"ocs1.example.net", "ocs2.example.net"},
		RequestTime:      time.Minute, RenewBefore: 10 * time.Second, Tx: 10 * time.Second, RequestTimeout: 2 * time.Minute}
}

// call is one session with an OCS, in synthetic time.
type call struct {
	*Session
	t     *testing.T
	c     *Client
	o     *rotest.OCS
	stops chan *Stop
}

func service() Service {
	return Service{ContextID: "17.32260@3gpp.org", Subscriptions: []Subscription{{SubscriptionE164, user}}}
}

func dial(t *testing.T, o *rotest.OCS, change func(*Config)) *call {
	t.Helper()
	cfg := testConfig()
	if change != nil {
		change(&cfg)
	}
	c, err := New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	c.Attach(o)
	x := &call{t: t, c: c, o: o, stops: make(chan *Stop, 2)}
	if x.Session, err = c.Start(service(), nil, func(s *Stop) { x.stops <- s }); err != nil {
		t.Fatal(err)
	}
	return x
}

func (x *call) granted() {
	x.t.Helper()
	if err := x.Granted(context.Background()); err != nil {
		x.t.Fatal(err)
	}
}

// refused wants the first request refused for this reason.
func (x *call) refused(why StopReason, result uint32) {
	x.t.Helper()
	var s *Stop
	if err := x.Granted(context.Background()); !errors.As(err, &s) || s.Reason != why || s.Result != result {
		x.t.Errorf("verdict %v, want %v (%d)", err, why, result)
	}
}

// stop wants the service ended for this reason exactly after d.
func (x *call) stop(why StopReason, after time.Duration) {
	x.t.Helper()
	from := time.Now()
	select {
	case s := <-x.stops:
		if s.Reason != why {
			x.t.Errorf("stopped: %v, want %v", s, why)
		}
		if d := time.Since(from); d != after {
			x.t.Errorf("stopped after %v, want %v", d, after)
		}
	case <-time.After(time.Hour):
		x.t.Fatal("not stopped")
	}
}

// over wants the session gone on our side, and these requests sent.
func (x *call) over(want ...string) {
	x.t.Helper()
	select {
	case <-x.Done():
	case <-time.After(time.Hour):
		x.t.Fatal("session not over")
	}
	synctest.Wait()
	if n := x.c.Sessions(); n != 0 {
		x.t.Errorf("%d sessions left", n)
	}
	select {
	case s := <-x.stops:
		x.t.Errorf("unexpected stop: %v", s)
	default:
	}
	var got []string
	for _, r := range x.o.Requests() {
		got = append(got, r.String())
	}
	if !slices.Equal(got, want) {
		x.t.Errorf("requests:\n got %q\nwant %q", got, want)
	}
}

func bubble(t *testing.T, name string, f func(t *testing.T)) {
	t.Run(name, func(t *testing.T) { synctest.Test(t, f) })
}

func p32(v uint32) *uint32 { return &v }

func TestCall(t *testing.T) {
	bubble(t, "renewed", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		x := dial(t, o, nil)
		x.granted()
		time.Sleep(20 * time.Second) // ringing is free
		x.Answered(nil)
		time.Sleep(125*time.Second + 700*time.Millisecond)
		x.End(CauseLogout, nil)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=50 why=0", "U3 req=60 used=50 why=0", "T4 used=25 why=2 cause=1")
		if b := o.Balance(user); b != 875 || o.Open() != 0 {
			t.Errorf("balance %d, %d open", b, o.Open())
		}
	})
	bubble(t, "credit runs out", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 70})
		x := dial(t, o, nil)
		x.granted()
		x.Answered(nil)
		x.stop(StopCredit, 70*time.Second)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=50 why=0", "T3 used=20 why=2 cause=4")
		if b := o.Balance(user); b != 0 {
			t.Errorf("balance %d", b)
		}
	})
	bubble(t, "no credit", func(t *testing.T) {
		x := dial(t, rotest.New(map[string]int{user: 0}), nil)
		x.refused(StopCredit, ResultCreditLimit)
		x.End(CauseServiceNotProvided, nil)
		x.over("I0 req=60")
	})
	bubble(t, "unknown user", func(t *testing.T) {
		x := dial(t, rotest.New(nil), nil)
		x.refused(StopRefused, ResultUserUnknown)
		x.over("I0 req=60")
	})
	bubble(t, "not answered", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 100})
		x := dial(t, o, nil)
		x.granted()
		time.Sleep(30 * time.Second)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "T1 used=0 why=2 cause=1")
		if b := o.Balance(user); b != 100 {
			t.Errorf("balance %d", b)
		}
	})
}

func TestAnswerRules(t *testing.T) {
	reply := func(o *rotest.OCS, r map[int]rotest.Reply) {
		o.Hook = func(q rotest.Request) *rotest.Reply {
			if a, ok := r[q.Number]; ok {
				return &a
			}
			return nil
		}
	}
	bubble(t, "threshold of the OCS", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		o.Threshold = 25
		x := dial(t, o, nil)
		x.granted()
		x.Answered(nil)
		time.Sleep(36 * time.Second)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=35 why=0", "T3 used=1 why=2 cause=1")
	})
	bubble(t, "validity while ringing and in the call", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		o.Validity = 30
		x := dial(t, o, nil)
		x.granted()
		time.Sleep(40 * time.Second)
		x.Answered(nil)
		time.Sleep(31 * time.Second)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "U1 req=60 used=0 why=4", "U2 req=60 used=0", "U3 req=60 used=30 why=4", "T4 used=1 why=2 cause=1")
	})
	bubble(t, "one second at a time", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		o.Hook = func(q rotest.Request) *rotest.Reply {
			if q.Type == rotest.Termination {
				return &rotest.Reply{Result: 2001}
			}
			return &rotest.Reply{Result: 2001, Grant: p32(1)}
		}
		x := dial(t, o, nil)
		x.granted()
		x.Answered(nil)
		time.Sleep(3500 * time.Millisecond)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=1 why=3", "U3 req=60 used=1 why=3", "U4 req=60 used=1 why=3", "T5 used=0 why=2 cause=1")
	})
	bubble(t, "zero granted", func(t *testing.T) {
		o := rotest.New(nil)
		reply(o, map[int]rotest.Reply{0: {Result: 2001, Grant: p32(0)}, 1: {Result: 2001}})
		x := dial(t, o, nil)
		x.refused(StopCredit, 0)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "T1 used=0 why=2 cause=4")
	})
	bubble(t, "service refused, session open", func(t *testing.T) {
		o := rotest.New(nil)
		reply(o, map[int]rotest.Reply{0: {Result: 2001, ServiceResult: 4012}, 1: {Result: 2001}})
		x := dial(t, o, nil)
		x.refused(StopCredit, ResultCreditLimit)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "T1 used=0 why=2 cause=4")
	})
	bubble(t, "refused in the call", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		reply(o, map[int]rotest.Reply{2: {Result: 5003}})
		x := dial(t, o, func(c *Config) { c.FailureHandling = Continue })
		x.granted()
		x.Answered(nil)
		x.stop(StopRefused, 50*time.Second)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=50 why=0")
	})
	bubble(t, "not charged", func(t *testing.T) {
		o := rotest.New(nil)
		reply(o, map[int]rotest.Reply{0: {Result: 4011}})
		x := dial(t, o, nil)
		x.granted()
		x.Answered(nil)
		x.End(CauseLogout, nil)
		x.over("I0 req=60")
	})
	bubble(t, "service not charged", func(t *testing.T) {
		o := rotest.New(nil)
		reply(o, map[int]rotest.Reply{0: {Result: 2001, ServiceResult: 4011}, 1: {Result: 2001}})
		x := dial(t, o, nil)
		x.granted()
		x.Answered(nil)
		time.Sleep(time.Hour)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "T1 used=3600 why=2 cause=1")
	})
	bubble(t, "units we do not know", func(t *testing.T) {
		o := rotest.New(nil)
		octets := codec.NewOctetString(421, 0, codec.FlagMandatory, make([]byte, 8))
		reply(o, map[int]rotest.Reply{0: {Result: 2001, Grant: p32(60), Extra: []*codec.AVP{octets}}, 1: {Result: 2001}})
		x := dial(t, o, nil)
		x.refused(StopBadAnswer, 0)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "T1 used=0 why=2 cause=3")
	})
}

func TestFailures(t *testing.T) {
	silent := func(o *rotest.OCS, numbers ...int) {
		o.Hook = func(q rotest.Request) *rotest.Reply {
			if slices.Contains(numbers, q.Number) {
				return &rotest.Reply{Silent: true}
			}
			return nil
		}
	}
	with := func(f FailureHandling) func(*Config) { return func(c *Config) { c.FailureHandling = f } }

	bubble(t, "terminate, at the start", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		silent(o, 0)
		from := time.Now()
		x := dial(t, o, nil)
		x.refused(StopNoAnswer, 0)
		if d := time.Since(from); d != 10*time.Second {
			t.Errorf("waited %v", d)
		}
		x.over("I0 req=60")
	})
	bubble(t, "terminate, in the call", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		silent(o, 2)
		x := dial(t, o, nil)
		x.granted()
		x.Answered(nil)
		x.stop(StopNoAnswer, time.Minute)
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=50 why=0")
	})
	bubble(t, "terminate, quota used up before Tx", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		silent(o, 2)
		x := dial(t, o, func(c *Config) { c.RenewBefore = 4 * time.Second })
		x.granted()
		x.Answered(nil)
		x.stop(StopNoAnswer, time.Minute)
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=56 why=0")
	})
	bubble(t, "continue", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		o.Hook = func(rotest.Request) *rotest.Reply { return &rotest.Reply{Silent: true} }
		x := dial(t, o, with(Continue))
		x.granted()
		x.Answered(nil)
		x.over("I0 req=60", "I0 req=60") // to both, 2 minutes each
		x.End(CauseLogout, nil)
		if r := o.Requests()[1]; !r.Retransmitted || r.Host != "ocs2.example.net" {
			t.Errorf("second try: T %v to %s", r.Retransmitted, r.Host)
		}
	})
	// No configured OCS: an agent chooses one, which the session then names.
	hosts := func(o *rotest.OCS) (out []string) {
		for _, r := range o.Requests() {
			out = append(out, r.Host)
		}
		return out
	}
	bubble(t, "no host configured", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		x := dial(t, o, func(c *Config) { c.DestinationHosts = nil })
		x.granted()
		x.Answered(nil)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "U1 req=60 used=0", "T2 used=0 why=2 cause=1")
		if h := hosts(o); !slices.Equal(h, []string{"", "ocs.example.net", "ocs.example.net"}) {
			t.Errorf("%q", h)
		}
	})
	bubble(t, "no host configured, the OCS is lost", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		o.Hook = func(q rotest.Request) *rotest.Reply {
			if q.Number == 0 {
				return &rotest.Reply{Result: 2001, Grant: p32(60), Failover: true}
			}
			return &rotest.Reply{Err: errors.New("connection lost")}
		}
		x := dial(t, o, func(c *Config) { c.DestinationHosts = nil })
		x.granted()
		x.Answered(nil)
		x.stop(StopNoAnswer, 0)
		x.over("I0 req=60", "U1 req=60 used=0", "U1 req=60 used=0")
		if h := hosts(o); !slices.Equal(h, []string{"", "ocs.example.net", ""}) {
			t.Errorf("%q", h)
		}
	})
	bubble(t, "retry and terminate", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		silent(o, 2)
		x := dial(t, o, with(RetryAndTerminate))
		x.granted()
		x.Answered(nil)
		x.stop(StopNoAnswer, 50*time.Second+2*time.Minute) // no failover allowed by the OCS
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=50 why=0")
	})
	bubble(t, "the OCS's own handling wins", func(t *testing.T) {
		o := rotest.New(nil)
		o.Hook = func(q rotest.Request) *rotest.Reply {
			if q.Number < 2 {
				return &rotest.Reply{Result: 2001, Grant: p32(60), Failure: p32(1)}
			}
			return &rotest.Reply{Err: errors.New("connection lost")}
		}
		x := dial(t, o, nil)
		x.granted()
		x.Answered(nil)
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=50 why=0")
	})
	bubble(t, "new session moves to the backup and stays", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		o.Hook = func(q rotest.Request) *rotest.Reply {
			if q.Host == "ocs1.example.net" {
				return &rotest.Reply{Result: 3002}
			}
			return nil
		}
		x := dial(t, o, nil)
		x.granted()
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "I0 req=60", "T1 used=0 why=2 cause=1")
		if r := o.Requests(); r[1].Retransmitted || r[2].Host != "ocs2.example.net" {
			t.Errorf("requests %+v", r)
		}
	})
	for _, allowed := range []bool{true, false} {
		bubble(t, map[bool]string{true: "failover allowed", false: "failover not allowed"}[allowed], func(t *testing.T) {
			o := rotest.New(nil)
			o.Hook = func(q rotest.Request) *rotest.Reply {
				if q.Number == 1 && q.Host == "ocs1.example.net" {
					return &rotest.Reply{Result: 3004}
				}
				return &rotest.Reply{Result: 2001, Grant: p32(60), Failover: allowed}
			}
			x := dial(t, o, nil)
			x.granted()
			x.Answered(nil)
			if !allowed {
				x.stop(StopNoAnswer, 0)
				x.over("I0 req=60", "U1 req=60 used=0")
				return
			}
			time.Sleep(time.Second)
			x.End(CauseLogout, nil)
			x.over("I0 req=60", "U1 req=60 used=0", "U1 req=60 used=0", "T2 used=1 why=2 cause=1")
		})
	}
}

// delayed answers after d.
type delayed struct {
	*rotest.OCS
	d atomic.Int64
}

func slow(o *rotest.OCS, d time.Duration) *delayed {
	s := &delayed{OCS: o}
	s.d.Store(int64(d))
	return s
}

func (o *delayed) Request(ctx context.Context, m *codec.Message) (*codec.Message, error) {
	select {
	case <-time.After(time.Duration(o.d.Load())):
		return o.OCS.Request(ctx, m)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestSlowOCS(t *testing.T) {
	bubble(t, "late answer counts from the start", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		cfg := testConfig()
		cfg.FailureHandling = Continue
		c, _ := New(cfg, slog.New(slog.DiscardHandler))
		c.Attach(slow(o, 15*time.Second))
		s, err := c.Start(service(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		from := time.Now()
		if err := s.Granted(context.Background()); err != nil || time.Since(from) != 10*time.Second {
			t.Fatalf("%v after %v", err, time.Since(from))
		}
		s.Answered(nil) // at 10 s; INITIAL is answered at 15 s
		time.Sleep(8 * time.Second)
		s.End(CauseLogout, nil)
		<-s.Done()
		r := o.Requests()
		last := r[len(r)-1].String()
		if last != "T2 used=8 why=2 cause=1" || o.Open() != 0 {
			t.Errorf("last request %s, %d open", last, o.Open())
		}
	})
	bubble(t, "the caller gives up first", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		c, _ := New(testConfig(), slog.New(slog.DiscardHandler))
		c.Attach(slow(o, 5*time.Second))
		s, err := c.Start(service(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		s.End(CauseServiceNotProvided, nil)
		if err := s.Granted(context.Background()); !errors.Is(err, ErrEnded) {
			t.Errorf("verdict %v", err)
		}
		if err := c.Drain(context.Background()); err != nil {
			t.Error(err)
		}
		if r := o.Requests(); len(r) != 2 || r[1].String() != "T1 used=0 why=2 cause=2" || o.Balance(user) != 1000 {
			t.Errorf("%v, balance %d", r, o.Balance(user))
		}
	})
}

func TestServerRequests(t *testing.T) {
	ask := func(c *Client, m *codec.Message) uint32 {
		a := c.Handle(m)
		if a == nil {
			return 0
		}
		return rotest.Result(a)
	}
	bubble(t, "abort", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		x := dial(t, o, nil)
		x.granted()
		x.Answered(nil)
		time.Sleep(12 * time.Second)
		if r := ask(x.c, rotest.Abort(x.ID(), "tas.example.net")); r != 2001 {
			t.Errorf("answer %d", r)
		}
		x.stop(StopAborted, 0)
		x.End(CauseLogout, nil)
		x.over("I0 req=60", "U1 req=60 used=0", "T2 used=12 why=2 cause=4")
		if r := ask(x.c, rotest.Abort(x.ID(), "tas.example.net")); r != ResultUnknownSession {
			t.Errorf("unknown session: %d", r)
		}
	})
	bubble(t, "re-authorise", func(t *testing.T) {
		o := rotest.New(map[string]int{user: 1000})
		way := slow(o, 0)
		c, _ := New(testConfig(), slog.New(slog.DiscardHandler))
		c.Attach(way)
		s, err := c.Start(service(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Granted(context.Background()); err != nil {
			t.Fatal(err)
		}
		s.Answered(nil)
		time.Sleep(12 * time.Second)
		if r := ask(c, rotest.ReAuth(s.ID(), "tas.example.net")); r != 2002 {
			t.Errorf("answer %d", r)
		}
		synctest.Wait()
		way.d.Store(int64(time.Second))
		time.Sleep(50*time.Second + time.Millisecond) // the renewal is under way
		if r := ask(c, rotest.ReAuth(s.ID(), "tas.example.net")); r != 2001 {
			t.Errorf("answer during an update %d", r)
		}
		s.End(CauseLogout, nil)
		x := &call{Session: s, t: t, c: c, o: o}
		x.over("I0 req=60", "U1 req=60 used=0", "U2 req=60 used=12 why=7", "U3 req=60 used=50 why=0", "T4 used=0 why=2 cause=1")
	})
	t.Run("not ours", func(t *testing.T) {
		c, _ := New(testConfig(), slog.New(slog.DiscardHandler))
		if c.Handle(codec.NewRequest(CmdAbortSession, 16777217).Build()) != nil || c.Handle(codec.NewRequest(275, AppID).Build()) != nil {
			t.Error("answered a request that is not ours")
		}
	})
}

func TestConfig(t *testing.T) {
	if err := testConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"origin":      func(c *Config) { c.OriginHost = "" },
		"realm":       func(c *Config) { c.DestinationRealm = "" },
		"empty host":  func(c *Config) { c.DestinationHosts = []string{""} },
		"request":     func(c *Config) { c.RequestTime = 0 },
		"fraction":    func(c *Config) { c.RequestTime += time.Millisecond },
		"renew":       func(c *Config) { c.RenewBefore = c.RequestTime },
		"tx":          func(c *Config) { c.Tx = 0 },
		"timeout":     func(c *Config) { c.RequestTimeout = c.Tx - 1 },
		"failure":     func(c *Config) { c.FailureHandling = 3 },
		"renew never": func(c *Config) { c.RenewBefore = 0 },
	} {
		c := testConfig()
		change(&c)
		if c.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, _ := New(testConfig(), slog.New(slog.DiscardHandler))
	if _, err := c.Start(service(), nil, nil); err == nil {
		t.Error("started without a way to the OCS")
	}
	c.Attach(rotest.New(nil))
	if _, err := c.Start(Service{ContextID: "x"}, nil, nil); err == nil {
		t.Error("started without a user")
	}
}

// Health tells an OCS that answers from one that does not, and counts what
// went on uncharged.
func TestHealth(t *testing.T) {
	for _, x := range []struct {
		handling  FailureHandling
		uncharged uint64
	}{{Terminate, 0}, {Continue, 1}} {
		bubble(t, fmt.Sprint(x.handling), func(t *testing.T) {
			o := rotest.New(map[string]int{user: 1000})
			o.Hook = func(q rotest.Request) *rotest.Reply {
				if q.Number == 1 {
					return &rotest.Reply{Silent: true}
				}
				return nil
			}
			c := dial(t, o, func(c *Config) { c.FailureHandling = x.handling })
			c.granted()
			if a, ok := c.Allowance(); !ok || a.Seconds != 60 || a.Final {
				t.Errorf("allowance %+v %v", a, ok)
			}
			at := time.Now()
			if h := c.c.Health(); !h.LastAnswer.Equal(at) || h.From == "" || h.Failures != 0 || !h.LastFailure.IsZero() {
				t.Errorf("answering: %+v", h)
			}
			c.Answered(nil)
			<-c.Done()
			h := c.c.Health()
			if h.Failures != 1 || h.Uncharged != x.uncharged || !h.LastFailure.After(at) || !h.LastAnswer.Equal(at) {
				t.Errorf("silent: %+v", h)
			}
			if _, ok := c.Allowance(); x.handling == Continue && ok {
				t.Error("an allowance without credit control")
			}
		})
	}
}
