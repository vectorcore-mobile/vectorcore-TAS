package ro

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

// Sender sends a request and waits for its answer; diameter.Pool is one.
type Sender interface {
	Request(ctx context.Context, m *codec.Message) (*codec.Message, error)
}

// Config holds the settings; all are required.
type Config struct {
	OriginHost, OriginRealm string
	DestinationRealm        string // the OCS's realm
	// DestinationHosts are the OCSs, the preferred one first. A session stays
	// with one of them: the others are for new sessions, and for running ones
	// only when the OCS allows it (RFC 4006 §5.7).
	//
	// None: a Diameter agent chooses. RFC 6733 §6.1 — a request without
	// Destination-Host is routed by its realm and application. The rest of the
	// session then names the OCS that answered, which has its state.
	DestinationHosts []string

	// RequestTime is the time asked for in one request, in whole seconds.
	RequestTime time.Duration
	// RenewBefore is how long before the granted time ends more is asked for,
	// when the OCS sends no Time-Quota-Threshold.
	RenewBefore time.Duration

	// Tx is how long the user waits for the OCS (RFC 4006 §13; recommended
	// 10 s).
	Tx time.Duration
	// RequestTimeout is how long a late answer is still awaited once the
	// service was let through (RFC 4006 §5.7, "e.g., 120 seconds").
	RequestTimeout time.Duration
	// FailureHandling applies until the OCS sends its own.
	FailureHandling FailureHandling
}

// Validate reports every problem at once.
func (c Config) Validate() error {
	var errs []error
	bad := func(cond bool, msg string) {
		if cond {
			errs = append(errs, errors.New(msg))
		}
	}
	bad(c.OriginHost == "" || c.OriginRealm == "", "origin host and realm are required")
	bad(c.DestinationRealm == "", "destination realm is required")
	bad(slices.Contains(c.DestinationHosts, ""), "a destination host may not be empty")
	bad(c.RequestTime < time.Second || c.RequestTime%time.Second != 0 || c.RequestTime/time.Second > 1<<32-1, "request time must be whole seconds, at least 1")
	bad(c.RenewBefore <= 0 || c.RenewBefore >= c.RequestTime, "renew before must be positive and less than the request time")
	bad(c.Tx <= 0, "tx must be positive")
	bad(c.RequestTimeout < c.Tx, "request timeout must not be less than tx")
	bad(c.FailureHandling > RetryAndTerminate, "failure handling is unknown")
	return errors.Join(errs...)
}

// Client opens credit-control sessions and answers the OCS's requests.
type Client struct {
	cfg  Config
	send Sender
	log  *slog.Logger

	mu       sync.Mutex
	sessions map[string]*Session // by Session-Id, for the OCS's requests
	idle     chan struct{}       // closed when sessions becomes empty; nil: nobody waits
	health   Health
}

// New creates a Client. Attach must be called before the first session.
func New(cfg Config, log *slog.Logger) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("ro: %w", err)
	}
	return &Client{cfg: cfg, log: log, sessions: map[string]*Session{}}, nil
}

// Attach sets the way to the OCS.
func (c *Client) Attach(s Sender) { c.send = s }

// Sessions is the number of sessions not yet over.
func (c *Client) Sessions() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sessions)
}

// Health is what the requests so far tell about the OCS. There is no other
// sign of it: behind a Diameter agent only the agent's connection is seen here.
type Health struct {
	LastAnswer  time.Time // the last answer the OCS gave, whatever its result; zero: none yet
	From        string    // its Origin-Host
	LastFailure time.Time // the last request no OCS answered; zero: none
	Failures    uint64    // requests no OCS answered
	Uncharged   uint64    // services that went on without credit control because of that
}

// Health returns the state of the OCS as last seen.
func (c *Client) Health() Health {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.health
}

func (c *Client) heard(from string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.health.LastAnswer, c.health.From = time.Now(), from
}

func (c *Client) unheard(uncharged bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.health.LastFailure = time.Now()
	c.health.Failures++
	if uncharged {
		c.health.Uncharged++
	}
}

// Drain waits until every session is over: call it after ending them and
// before closing the Diameter connections, so the last requests get out.
func (c *Client) Drain(ctx context.Context) error {
	c.mu.Lock()
	if len(c.sessions) == 0 {
		c.mu.Unlock()
		return nil
	}
	if c.idle == nil {
		c.idle = make(chan struct{})
	}
	idle := c.idle
	c.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) add(s *Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessions[s.id] = s
}

func (c *Client) remove(s *Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.sessions, s.id)
	if len(c.sessions) == 0 && c.idle != nil {
		close(c.idle)
		c.idle = nil
	}
}

// Handle answers an Abort-Session-Request or a Re-Auth-Request; it is a
// diameter.RequestHandler. Other requests get nil (the peer then answers
// DIAMETER_UNABLE_TO_COMPLY).
func (c *Client) Handle(req *codec.Message) *codec.Message {
	var ask func(*Session) uint32
	switch {
	case req.Header.AppID != AppID:
		return nil
	case req.Header.CommandCode == CmdAbortSession:
		ask = (*Session).abort
	case req.Header.CommandCode == CmdReAuth:
		ask = (*Session).reAuth
	default:
		return nil
	}
	c.mu.Lock()
	s := c.sessions[text(req, codec.CodeSessionID)]
	c.mu.Unlock()
	result := ResultUnknownSession
	if s != nil {
		result = ask(s)
	}
	b := codec.NewAnswer(req)
	if a := req.FindAVP(codec.CodeSessionID, 0); a != nil {
		b.Add(a)
	}
	b.Add(u32(codec.CodeResultCode, 0, result),
		str(codec.CodeOriginHost, 0, c.cfg.OriginHost),
		str(codec.CodeOriginRealm, 0, c.cfg.OriginRealm))
	b.Add(req.FindAVPs(codec.CodeProxyInfo, 0)...)
	return b.Build()
}
