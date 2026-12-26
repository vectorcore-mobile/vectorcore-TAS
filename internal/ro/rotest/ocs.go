// Package rotest is a stand-in online charging system for tests. It keeps
// accounts in seconds, reserves and debits them as RFC 4006 §7 (server)
// describes, and records every request.
//
// It reads and writes the messages with its own AVP numbers, not those of
// package ro, so that a wrong number there is found.
package rotest

import (
	"bytes"
	"context"
	"encoding/binary"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/diameter/codec"
)

// CC-Request-Type.
const (
	Initial     = 1
	Update      = 2
	Termination = 3
	Event       = 4
)

const vendor = 10415

// Request is a Credit-Control-Request as the OCS reads it. -1 stands for an
// absent number.
type Request struct {
	Session, Context, Host string // Session-Id, Service-Context-Id, Destination-Host
	Type, Number           int
	Requested, Used        int // CC-Time in Multiple-Services-Credit-Control
	Reason                 int // Reporting-Reason, wherever it was
	Cause                  int // Termination-Cause
	Action                 int // Requested-Action
	Subscriptions          []string
	Retransmitted          bool // T flag
	At                     time.Time
	Message                *codec.Message
}

// Reply is the answer. The zero value of a field leaves its AVP out.
type Reply struct {
	Result        uint32
	ServiceResult uint32 // in Multiple-Services-Credit-Control
	Grant         *uint32
	Final         bool
	Validity      uint32
	Threshold     uint32
	Failure       *uint32 // Credit-Control-Failure-Handling
	Failover      bool
	Extra         []*codec.AVP // in Granted-Service-Unit
	Balance       *codec.AVP   // Remaining-Balance (Money)
	Silent        bool         // no answer at all (only for Request)
	Err           error        // a transport failure (only for Request)
}

type session struct {
	account  string
	reserved int
}

// OCS is the stand-in. Use it as a ro.Sender, or over TCP with Listen.
type OCS struct {
	// Hook, if set, may answer instead: nil leaves it to the accounts. Set
	// it before the first request.
	Hook func(Request) *Reply
	// Validity and Threshold go in every grant.
	Validity, Threshold uint32

	mu       sync.Mutex
	accounts map[string]int
	open     map[string]*session
	requests []Request
	peer     *diameter.Peer
}

// New makes an OCS with these accounts: seconds of credit by
// Subscription-Id-Data.
func New(accounts map[string]int) *OCS {
	return &OCS{accounts: accounts, open: map[string]*session{}}
}

// Balance is an account's credit, without what is reserved.
func (o *OCS) Balance(account string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.accounts[account]
}

// Open is the number of sessions the OCS holds.
func (o *OCS) Open() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.open)
}

// Requests are the requests so far.
func (o *OCS) Requests() []Request {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]Request(nil), o.requests...)
}

// Request makes the OCS a ro.Sender. The messages go through their wire form.
func (o *OCS) Request(ctx context.Context, m *codec.Message) (*codec.Message, error) {
	req, err := wire(m)
	if err != nil {
		return nil, err
	}
	r, rep := o.serve(req)
	if rep.Silent {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if rep.Err != nil {
		return nil, rep.Err
	}
	return wire(rep.message(req, r))
}

func wire(m *codec.Message) (*codec.Message, error) {
	b, err := m.Encode()
	if err != nil {
		return nil, err
	}
	return codec.DecodeMessage(bytes.NewReader(b), 1<<16)
}

func (o *OCS) serve(m *codec.Message) (Request, Reply) {
	r := read(m)
	o.mu.Lock()
	o.requests = append(o.requests, r)
	o.mu.Unlock()
	if o.Hook != nil {
		if rep := o.Hook(r); rep != nil {
			return r, *rep
		}
	}
	return r, o.account(r)
}

// account is the server state machine of RFC 4006 §7.
func (o *OCS) account(r Request) Reply {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.open[r.Session]
	if r.Type == Initial {
		for _, id := range r.Subscriptions {
			if _, ok := o.accounts[id]; ok && s == nil {
				s = &session{account: id}
			}
		}
		if s == nil {
			return Reply{Result: 5030} // DIAMETER_USER_UNKNOWN
		}
	}
	if r.Type == Event {
		for _, id := range r.Subscriptions {
			if _, ok := o.accounts[id]; ok {
				return Reply{Result: 2001} // the amount is for Hook to give
			}
		}
		return Reply{Result: 5030}
	}
	if s == nil {
		return Reply{Result: 5002} // DIAMETER_UNKNOWN_SESSION_ID
	}
	o.accounts[s.account] += s.reserved
	s.reserved = 0
	o.accounts[s.account] -= max(r.Used, 0)
	if r.Type == Termination {
		delete(o.open, r.Session)
		return Reply{Result: 2001}
	}
	have := o.accounts[s.account]
	if have <= 0 {
		delete(o.open, r.Session)
		return Reply{Result: 4012} // DIAMETER_CREDIT_LIMIT_REACHED
	}
	o.open[r.Session] = s
	s.reserved = min(have, r.Requested)
	o.accounts[s.account] -= s.reserved
	g := uint32(s.reserved)
	return Reply{Result: 2001, ServiceResult: 2001, Grant: &g, Final: o.accounts[s.account] == 0,
		Validity: o.Validity, Threshold: o.Threshold}
}

func num(code, vendor, v uint32) *codec.AVP {
	return codec.NewUint32(code, vendor, codec.FlagMandatory, v)
}

func group(code uint32, kids ...*codec.AVP) *codec.AVP {
	g, _ := codec.NewGrouped(code, 0, codec.FlagMandatory, kids)
	return g
}

// Money makes a Remaining-Balance (TS 32.299 §7.2.172).
func Money(digits int64, exponent int32, currency uint32) *codec.AVP {
	v := codec.NewOctetString(447, 0, codec.FlagMandatory, binary.BigEndian.AppendUint64(nil, uint64(digits)))
	g, _ := codec.NewGrouped(2021, vendor, codec.FlagMandatory, []*codec.AVP{
		group(445, v, num(429, 0, uint32(exponent))), num(425, 0, currency)})
	return g
}

func (p Reply) message(req *codec.Message, r Request) *codec.Message {
	b := codec.NewAnswer(req).Add(codec.NewString(263, 0, codec.FlagMandatory, r.Session), num(268, 0, p.Result),
		codec.NewString(264, 0, codec.FlagMandatory, "ocs.example.net"), codec.NewString(296, 0, codec.FlagMandatory, "example.net"),
		num(258, 0, 4), num(416, 0, uint32(r.Type)), num(415, 0, uint32(r.Number)))
	var ms []*codec.AVP
	if p.Grant != nil || p.Extra != nil {
		units := p.Extra
		if p.Grant != nil {
			units = append([]*codec.AVP{num(420, 0, *p.Grant)}, units...)
		}
		ms = append(ms, group(431, units...))
	}
	if p.ServiceResult != 0 {
		ms = append(ms, num(268, 0, p.ServiceResult))
	}
	if p.Validity != 0 {
		ms = append(ms, num(448, 0, p.Validity))
	}
	if p.Final {
		ms = append(ms, group(430, num(449, 0, 0)))
	}
	if p.Threshold != 0 {
		ms = append(ms, num(868, vendor, p.Threshold))
	}
	if ms != nil {
		b.Add(group(456, ms...))
	}
	if p.Balance != nil {
		b.Add(p.Balance)
	}
	if p.Failover {
		b.Add(num(418, 0, 1))
	}
	if p.Failure != nil {
		b.Add(num(427, 0, *p.Failure))
	}
	return b.Build()
}

func read(m *codec.Message) Request {
	r := Request{Type: -1, Number: -1, Requested: -1, Used: -1, Reason: -1, Cause: -1, Action: -1, Message: m,
		Retransmitted: m.Header.Flags&codec.FlagRetransmit != 0}
	n := func(a *codec.AVP) int { v, _ := a.Uint32(); return int(v) }
	kids := func(a *codec.AVP) []*codec.AVP { k, _ := codec.DecodeGrouped(a); return k }
	for _, a := range m.AVPs {
		if a.VendorID != 0 {
			continue
		}
		switch a.Code {
		case 263:
			r.Session = string(a.Data)
		case 461:
			r.Context = string(a.Data)
		case 293:
			r.Host = string(a.Data)
		case 416:
			r.Type = n(a)
		case 415:
			r.Number = n(a)
		case 295:
			r.Cause = n(a)
		case 436:
			r.Action = n(a)
		case 55:
			r.At = time.Unix(int64(uint32(n(a)))-2208988800, 0)
		case 443:
			for _, k := range kids(a) {
				if k.Code == 444 {
					r.Subscriptions = append(r.Subscriptions, string(k.Data))
				}
			}
		case 456:
			for _, k := range kids(a) {
				switch k.Code {
				case 437:
					for _, u := range kids(k) {
						if u.Code == 420 {
							r.Requested = n(u)
						}
					}
				case 446:
					for _, u := range kids(k) {
						switch u.Code {
						case 420:
							r.Used = n(u)
						case 872:
							r.Reason = n(u)
						}
					}
				case 872:
					r.Reason = n(k)
				}
			}
		}
	}
	return r
}

// Listen serves one Diameter connection over TCP as host, for the peer
// named client, and returns the address.
func (o *OCS) Listen(t testing.TB, host, client string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p, err := diameter.NewPeer(diameter.Config{Name: "client", Address: "unused:1", Transport: diameter.TransportTCP,
		LocalFQDN: host, LocalRealm: "example.net", ProductName: "rotest", PeerFQDN: client, BaseAppIDs: []uint32{4},
		DialTimeout: time.Second, CapabilityTimeout: 5 * time.Second, DisconnectTimeout: time.Second,
		ReconnectInterval: time.Second, WatchdogInterval: 30 * time.Second, MaxMessageBytes: 1 << 16, QueueLength: 16,
	}, func(m *codec.Message) *codec.Message {
		r, rep := o.serve(m)
		return rep.message(m, r)
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	o.peer = p
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if c, err := l.Accept(); err == nil {
			_ = p.RunInbound(ctx, c)
		}
	}()
	t.Cleanup(func() { cancel(); l.Close(); <-done })
	return l.Addr().String()
}

// Abort makes an Abort-Session-Request (RFC 6733 §8.5.1), ReAuth a
// Re-Auth-Request (§8.3.1).
func Abort(session, client string) *codec.Message { return serverRequest(274, session, client) }

func ReAuth(session, client string) *codec.Message {
	m := serverRequest(258, session, client)
	m.AVPs = append(m.AVPs, num(285, 0, 0)) // Re-Auth-Request-Type AUTHORIZE_ONLY
	return m
}

func serverRequest(cmd uint32, session, client string) *codec.Message {
	s := func(code uint32, v string) *codec.AVP { return codec.NewString(code, 0, codec.FlagMandatory, v) }
	return codec.NewRequest(cmd, 4).Add(s(263, session), s(264, "ocs.example.net"), s(296, "example.net"),
		s(283, "example.net"), s(293, client), num(258, 0, 4)).Build()
}

// Send sends a request to the client over the connection of Listen and
// returns the Result-Code of the answer.
func (o *OCS) Send(ctx context.Context, m *codec.Message) (uint32, error) {
	ans, err := o.peer.Request(ctx, m)
	if err != nil {
		return 0, err
	}
	return Result(ans), nil
}

// Result is the Result-Code of an answer, 0 when absent.
func Result(m *codec.Message) uint32 {
	if a := m.FindAVP(268, 0); a != nil {
		v, _ := a.Uint32()
		return v
	}
	return 0
}

// String is short: "U1 req=60 used=0".
func (r Request) String() string {
	t := map[int]string{Initial: "I", Update: "U", Termination: "T", Event: "E"}[r.Type]
	out := t + strconv.Itoa(r.Number)
	for _, f := range []struct {
		name string
		v    int
	}{{"req", r.Requested}, {"used", r.Used}, {"why", r.Reason}, {"cause", r.Cause}} {
		if f.v >= 0 {
			out += " " + f.name + "=" + strconv.Itoa(f.v)
		}
	}
	return out
}
