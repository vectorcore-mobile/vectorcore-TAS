// Package ua is a SIP user agent core: calls and subscriptions that end here
// (RFC 3261 §12 to §15, RFC 3262, RFC 3311, RFC 3515, RFC 4028, RFC 6665). It
// knows nothing about what the calls are for: its user gives each one a
// handler, and a Loop on which all of its code runs.
package ua

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"vectorcore-tas/internal/multipart"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
)

// Allow lists the methods taken inside a dialog (RFC 3261 §20.5).
const Allow = "INVITE, ACK, CANCEL, BYE, OPTIONS, UPDATE, REFER, SUBSCRIBE"

// supported are the extensions a request may require (RFC 3261 §8.2.2.3), and
// what we say we support. 100rel: we acknowledge reliable provisional
// responses, and send no provisional responses ourselves, so an INVITE that
// requires it is served too.
var supported = []string{"100rel", "timer"}

// Config configures an Agent. Every field is required.
type Config struct {
	Timers txn.Timers
	// Resolve finds where to send a request (RFC 3263). It may block.
	Resolve func(u sip.URI) ([]transport.Dest, error)
	// SessionExpires is the session interval asked for (RFC 4028).
	SessionExpires time.Duration
}

// Layer is the transaction layer.
type Layer interface {
	Send(req *sip.Message, dest transport.Dest, timers txn.Timers, cb txn.Callbacks) (*txn.Client, error)
	Via(d transport.Dest, branch string) sip.Via
	FindInvite(cancel *sip.Message) *txn.Server
}

// Agent finds the dialog for a request.
type Agent struct {
	cfg   Config
	layer Layer
	wire  txn.Sender
	log   *slog.Logger

	mu      sync.Mutex
	dialogs map[string]*dialog
	invites map[*txn.Server]*Session
}

// New creates an Agent.
func New(cfg Config, layer Layer, wire txn.Sender, log *slog.Logger) (*Agent, error) {
	if err := cfg.Timers.Validate(); err != nil {
		return nil, err
	}
	if cfg.Resolve == nil || cfg.SessionExpires < sip.MinSessionExpires*time.Second {
		return nil, errors.New("ua: a resolver and a session interval of at least 90s are required")
	}
	return &Agent{cfg: cfg, layer: layer, wire: wire, log: log,
		dialogs: map[string]*dialog{}, invites: map[*txn.Server]*Session{}}, nil
}

// Dialogs returns the number of dialogs.
func (a *Agent) Dialogs() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.dialogs)
}

func tagOf(v string) string {
	n, err := sip.ParseNameAddr(v)
	if err != nil {
		return ""
	}
	return n.Tag()
}

func (a *Agent) find(m *sip.Message) *dialog {
	tag := tagOf(m.Get("To"))
	if tag == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dialogs[m.Get("Call-ID")+"\n"+tag]
}

// Request takes a request that belongs to a dialog here, or a CANCEL for a
// call here. It reports false for any other.
func (a *Agent) Request(tx *txn.Server) bool {
	if tx.Req.Method == "CANCEL" {
		inv := a.layer.FindInvite(tx.Req)
		a.mu.Lock()
		s := a.invites[inv]
		a.mu.Unlock()
		if inv == nil || s == nil {
			return false
		}
		tx.Reply(200)
		s.d.loop.Post(s.cancelled)
		return true
	}
	d := a.find(tx.Req)
	if d == nil {
		return false
	}
	if !d.loop.Post(func() { d.request(tx) }) {
		tx.Reply(481)
	}
	return true
}

// ACK takes an ACK for a call here. It reports false for any other.
func (a *Agent) ACK(m *sip.Message) bool {
	d := a.find(m)
	if d == nil {
		return false
	}
	d.loop.Post(func() {
		if d.session != nil {
			d.session.ack(m)
		}
	})
	return true
}

// Unsupported returns the extensions that a request requires and the agent
// does not have, for a 420 (RFC 3261 §8.2.2.3).
func Unsupported(m *sip.Message) []string {
	var out []string
	list, _ := m.List("Require")
	for _, v := range list {
		if !hasToken(supported, v) {
			out = append(out, v)
		}
	}
	return out
}

func hasToken(list []string, v string) bool {
	for _, s := range list {
		if strings.EqualFold(s, v) {
			return true
		}
	}
	return false
}

// has reports whether a header field lists a token.
func has(m *sip.Message, header, token string) bool {
	list, _ := m.List(header)
	return hasToken(list, token)
}

// SDP returns the session description of a message, or nil. It may be one part
// of several (RFC 5621 §3.1).
func SDP(m *sip.Message) []byte {
	ct := m.Get("Content-Type")
	if multipart.IsMultipart(ct) {
		b, err := multipart.Parse(ct, m.Body)
		if err != nil {
			return nil
		}
		for _, p := range b.Parts {
			if isSDP(p.ContentType()) {
				return p.Content
			}
		}
		return nil
	}
	if len(m.Body) == 0 || !isSDP(ct) {
		return nil
	}
	return m.Body
}

func isSDP(ct string) bool {
	t, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(t), "application/sdp")
}

func setBody(m *sip.Message, contentType string, body []byte) {
	m.Del("Content-Type")
	m.Body = body
	if len(body) > 0 {
		m.Set("Content-Type", contentType)
	}
}

func itoa(n uint32) string { return strconv.FormatUint(uint64(n), 10) }
