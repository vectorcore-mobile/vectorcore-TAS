// Package smpp submits short messages to an SMSC: the transmitter side of SMPP
// v3.4 (SMPP Protocol Specification v3.4, 12-Oct-1999, Issue 1.2). Clause
// numbers are that document's.
package smpp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"
)

// Command identifiers, §5.1.2.1.
const (
	genericNack         uint32 = 0x80000000
	bindTransmitter     uint32 = 0x00000002
	bindTransmitterResp uint32 = 0x80000002
	submitSM            uint32 = 0x00000004
	unbind              uint32 = 0x00000006
	enquireLink         uint32 = 0x00000015
	response            uint32 = 0x80000000 // set in the identifier of every response
)

// Command statuses, §5.1.3.
const (
	StatusOK          uint32 = 0x00000000
	statusInvCmdID    uint32 = 0x00000003
	StatusSystemError uint32 = 0x00000008
	StatusQueueFull   uint32 = 0x00000014
	StatusThrottled   uint32 = 0x00000058
)

const (
	headerSize = 16
	// The largest PDU taken. Every one an SMSC sends a transmitter is far smaller.
	maxPDU = 64 << 10
	// version is interface_version for v3.4, §5.2.4.
	version = 0x34
)

// Type of number and numbering plan indicator, §5.2.5, §5.2.6.
const (
	TONUnknown       = 0
	TONInternational = 1
	TONAlphanumeric  = 5
	NPIUnknown       = 0
	NPIISDN          = 1 // E.163/E.164
)

// Address is a number or name.
type Address struct {
	TON, NPI byte
	Value    string
}

// UserData is the bit of esm_class that says the message starts with a user data
// header (UDHI), §5.2.12.
const UserData = 0x40

// Message is what a submit_sm says, §4.4.1. The rest of its fields are zero or
// empty: the SMSC's defaults, no receipt.
type Message struct {
	ServiceType string // §5.2.11
	From, To    Address
	ESMClass    byte
	DataCoding  byte
	Text        []byte
}

// Config is the connection to one SMSC.
type Config struct {
	Address    string // host:port
	SystemID   string
	Password   string
	SystemType string
	// Timers, §7.2; the values are the operator's.
	ConnectTimeout, AnswerTimeout, EnquireLink, Reconnect time.Duration
}

// Validate reports every problem at once. Lengths: §4.1.1; they are given
// there with the final NUL.
func (c Config) Validate() error {
	var errs []error
	if _, port, err := net.SplitHostPort(c.Address); err != nil || port == "" {
		errs = append(errs, fmt.Errorf("the SMSC address %q must be host:port", c.Address))
	}
	if c.SystemID == "" {
		errs = append(errs, errors.New("the system_id is required"))
	}
	for _, f := range []struct {
		name, v string
		most    int
	}{{"system_id", c.SystemID, 15}, {"password", c.Password, 8}, {"system_type", c.SystemType, 12}} {
		if err := checkString(f.name, f.v, f.most); err != nil {
			errs = append(errs, err)
		}
	}
	if c.ConnectTimeout <= 0 || c.AnswerTimeout <= 0 || c.EnquireLink <= 0 || c.Reconnect <= 0 {
		errs = append(errs, errors.New("the SMSC timers must be positive"))
	}
	return errors.Join(errs...)
}

// checkString: a C-Octet String is ASCII without NUL, §3.1.
func checkString(name, v string, most int) error {
	if len(v) > most {
		return fmt.Errorf("the %s must have at most %d characters", name, most)
	}
	for _, c := range []byte(v) {
		if c < 0x20 || c > 0x7e {
			return fmt.Errorf("the %s must have ASCII characters only", name)
		}
	}
	return nil
}

// Validate checks the lengths of §4.4.1.
func (m Message) Validate() error {
	errs := []error{checkString("service_type", m.ServiceType, 5), checkString("source address", m.From.Value, 20),
		checkString("destination address", m.To.Value, 20)}
	if m.To.Value == "" {
		errs = append(errs, errors.New("a destination address is required"))
	}
	if len(m.Text) > 254 {
		errs = append(errs, errors.New("the message must have at most 254 octets"))
	}
	return errors.Join(errs...)
}

func (m Message) body() []byte {
	var b []byte
	str := func(s string) { b = append(append(b, s...), 0) }
	str(m.ServiceType)
	b = append(b, m.From.TON, m.From.NPI)
	str(m.From.Value)
	b = append(b, m.To.TON, m.To.NPI)
	str(m.To.Value)
	b = append(b, m.ESMClass, 0, 0) // protocol_id, priority_flag
	str("")                         // schedule_delivery_time
	str("")                         // validity_period
	b = append(b, 0, 0, m.DataCoding, 0, byte(len(m.Text)))
	return append(b, m.Text...)
}

// ErrNotBound means there is no session with the SMSC now.
var ErrNotBound = errors.New("smpp: not connected to the SMSC")

// StatusError is the SMSC's refusal.
type StatusError uint32

func (e StatusError) Error() string { return fmt.Sprintf("smpp: command_status 0x%08x", uint32(e)) }

// Client keeps a session with an SMSC while Run runs.
type Client struct {
	cfg Config
	log *slog.Logger

	mu    sync.Mutex
	bound *session
}

// New checks the settings.
func New(c Config, log *slog.Logger) (*Client, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &Client{cfg: c, log: log}, nil
}

// Bound reports whether messages can be submitted now.
func (c *Client) Bound() bool { return c.current() != nil }

func (c *Client) current() *session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bound
}

// Submit hands a message to the SMSC and returns the SMSC's name for it. The
// error is a StatusError when the SMSC refused it.
func (c *Client) Submit(ctx context.Context, m Message) (id string, err error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	s := c.current()
	if s == nil {
		return "", ErrNotBound
	}
	a, err := s.request(ctx, submitSM, m.body())
	if err != nil {
		return "", err
	}
	// §4.4.2: no body when the status is not 0.
	v, _, _ := bytes.Cut(a.body, []byte{0})
	return string(v), nil
}

// Run connects, binds and connects again, until ctx ends.
func (c *Client) Run(ctx context.Context) {
	for {
		err := c.session(ctx)
		if ctx.Err() != nil {
			return
		}
		c.log.Warn("no connection to the SMSC", "smsc", c.cfg.Address, "err", err, "retry_in", c.cfg.Reconnect)
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.cfg.Reconnect):
		}
	}
}

func (c *Client) session(ctx context.Context) error {
	conn, err := (&net.Dialer{Timeout: c.cfg.ConnectTimeout}).DialContext(ctx, "tcp", c.cfg.Address)
	if err != nil {
		return err
	}
	s := &session{conn: conn, answer: c.cfg.AnswerTimeout, waiting: map[uint32]chan pdu{}, over: make(chan struct{})}
	go s.read()
	defer s.close(nil)
	// bind_transmitter, §4.1.1.
	var b []byte
	for _, v := range []string{c.cfg.SystemID, c.cfg.Password, c.cfg.SystemType} {
		b = append(append(b, v...), 0)
	}
	b = append(b, version, 0, 0, 0) // addr_ton, addr_npi, address_range
	if _, err := s.request(ctx, bindTransmitter, b); err != nil {
		return fmt.Errorf("bind: %w", err)
	}
	c.set(s)
	defer c.set(nil)
	c.log.Info("connected to the SMSC", "smsc", c.cfg.Address, "system_id", c.cfg.SystemID)
	tick := time.NewTicker(c.cfg.EnquireLink)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			// §4.2.
			c.set(nil)
			_, _ = s.request(context.Background(), unbind, nil)
			return ctx.Err()
		case <-s.over:
			return s.err
		case <-tick.C:
			if _, err := s.request(ctx, enquireLink, nil); err != nil {
				return fmt.Errorf("enquire_link: %w", err)
			}
		}
	}
}

func (c *Client) set(s *session) {
	c.mu.Lock()
	c.bound = s
	c.mu.Unlock()
}

type pdu struct {
	id, status, seq uint32
	body            []byte
}

// session is one connection.
type session struct {
	conn   net.Conn
	answer time.Duration

	mu      sync.Mutex
	seq     uint32
	waiting map[uint32]chan pdu
	closed  bool
	err     error // why, once over is closed
	over    chan struct{}
}

func (s *session) close(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed, s.err = true, err
	s.conn.Close()
	close(s.over)
}

func (s *session) write(p pdu) error {
	b := binary.BigEndian.AppendUint32(make([]byte, 0, headerSize+len(p.body)), uint32(headerSize+len(p.body)))
	for _, v := range []uint32{p.id, p.status, p.seq} {
		b = binary.BigEndian.AppendUint32(b, v)
	}
	s.conn.SetWriteDeadline(time.Now().Add(s.answer))
	_, err := s.conn.Write(append(b, p.body...)) // one Write: safe from several goroutines
	if err != nil {
		s.close(err)
	}
	return err
}

// request sends a request and waits for its response, §2.7.
func (s *session) request(ctx context.Context, id uint32, body []byte) (pdu, error) {
	got := make(chan pdu, 1)
	s.mu.Lock()
	// §5.1.4: 1 to 0x7fffffff.
	s.seq = s.seq%0x7fffffff + 1
	seq := s.seq
	s.waiting[seq] = got
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiting, seq)
		s.mu.Unlock()
	}()
	if err := s.write(pdu{id: id, seq: seq, body: body}); err != nil {
		return pdu{}, err
	}
	timer := time.NewTimer(s.answer)
	defer timer.Stop()
	select {
	case a := <-got:
		if a.status != StatusOK {
			return a, StatusError(a.status)
		}
		if a.id != id|response {
			return a, fmt.Errorf("smpp: response 0x%08x to request 0x%08x", a.id, id)
		}
		return a, nil
	case <-s.over:
		if s.err != nil {
			return pdu{}, s.err
		}
		return pdu{}, ErrNotBound
	case <-timer.C:
		return pdu{}, errors.New("smpp: no response in time")
	case <-ctx.Done():
		return pdu{}, ctx.Err()
	}
}

func (s *session) read() {
	for {
		p, err := readPDU(s.conn)
		if err != nil {
			s.close(err)
			return
		}
		switch {
		case p.id&response != 0:
			s.mu.Lock()
			if c := s.waiting[p.seq]; c != nil {
				delete(s.waiting, p.seq)
				c <- p
			}
			s.mu.Unlock()
		case p.id == enquireLink:
			err = s.write(pdu{id: p.id | response, seq: p.seq})
		case p.id == unbind:
			_ = s.write(pdu{id: p.id | response, seq: p.seq})
			s.close(errors.New("smpp: the SMSC ended the session"))
			return
		default:
			// Nothing else comes to a transmitter, §2.3. §4.3.
			err = s.write(pdu{id: genericNack, status: statusInvCmdID, seq: p.seq})
		}
		if err != nil {
			return
		}
	}
}

// readPDU reads one PDU, §3.2.
func readPDU(r io.Reader) (pdu, error) {
	var h [headerSize]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return pdu{}, err
	}
	n := binary.BigEndian.Uint32(h[:])
	if n < headerSize || n > maxPDU {
		return pdu{}, fmt.Errorf("smpp: command_length %d", n)
	}
	p := pdu{id: binary.BigEndian.Uint32(h[4:]), status: binary.BigEndian.Uint32(h[8:]), seq: binary.BigEndian.Uint32(h[12:]),
		body: make([]byte, n-headerSize)}
	_, err := io.ReadFull(r, p.body)
	return p, err
}

// ParseAddress makes an address of what an operator writes: +15550100 is an
// international number, digits alone are a short code or number of unknown type,
// anything else is a name (at most 11 characters, TS 23.040 §9.1.2.5).
func ParseAddress(v string) (Address, error) {
	digits := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	switch {
	case strings.HasPrefix(v, "+") && digits(v[1:]):
		return Address{TONInternational, NPIISDN, v[1:]}, nil
	case digits(v):
		return Address{TONUnknown, NPIISDN, v}, nil
	case v == "" || len(v) > 11 || strings.HasPrefix(v, "+"):
		return Address{}, fmt.Errorf("%q is not a number or a name of at most 11 characters", v)
	}
	return Address{TONAlphanumeric, NPIUnknown, v}, checkString("name", v, 11)
}
