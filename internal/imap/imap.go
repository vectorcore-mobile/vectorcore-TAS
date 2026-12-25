// Package imap is an IMAP4rev1 server (RFC 3501) for visual voicemail: the
// commands and answers GSMA TS.46 V3.0 §2.1.1 asks for, one folder (INBOX),
// and messages that come from somewhere else (Backend). It has DIGEST-MD5 (RFC
// 2831), QUOTA (RFC 2087) and METADATA (RFC 5464) as far as TS.46 uses them.
package imap

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// No is a refusal whose text goes to the client after "NO".
type No string

func (n No) Error() string { return string(n) }

// The answers to a login that is refused, TS.46 §2.1.1 table 5.
const (
	UnknownUser      = No("unknown user")
	InvalidPassword  = No("invalid password")
	NotActivated     = No("service is not activated")
	ApplicationError = No("application error")
	// NotAllowed is for a command that is not supported, TS.46 §2.1.1.
	NotAllowed = No("command not allowed")
)

// Backend knows the users.
type Backend interface {
	// Account returns a user's password and mailbox. An error of type No is told
	// to the client.
	Account(user string) (password string, box Mailbox, err error)
}

// Mailbox is one user's. Its methods may be called at the same time.
type Mailbox interface {
	// Key is the same for every session of the user.
	Key() string
	Folder() (Folder, error)
	// Raw returns a whole message (RFC 5322), always the same octets for a UID.
	Raw(uid uint32) ([]byte, error)
	SetFlags(uid uint32, seen, deleted bool) error
	Expunge(uids []uint32) error
	Quota() ([]Resource, error)
	// Metadata and SetMetadata are server annotations, RFC 5464. ok is false for
	// names not known.
	Metadata(name string) (value string, ok bool)
	SetMetadata(name, value string) (ok bool)
	// Command runs a command that is not IMAP's, or returns NotAllowed.
	Command(name, arguments string) (string, error)
}

// Folder is the state of INBOX.
type Folder struct {
	Validity, Next uint32    // RFC 3501 §2.3.1.1
	Messages       []Message // by UID
}

// Message is what is known without reading the message.
type Message struct {
	UID           uint32
	Received      time.Time
	Seen, Deleted bool
}

// Resource is a line of the quota, RFC 2087 §3.
type Resource struct {
	Name        string
	Used, Limit int
}

// Config is the server's.
type Config struct {
	Listen    string // host:port, STARTTLS when there is a certificate; "" for none
	ListenTLS string // host:port, TLS from the start; "" for none
	TLS       *tls.Config
	// RequireTLS refuses a login without TLS.
	RequireTLS     bool
	Realm          string // for DIGEST-MD5
	MaxConnections int
	MaxPerUser     int           // sessions
	LoginTimeout   time.Duration // to be logged in
	IdleTimeout    time.Duration // between commands; RFC 3501 §5.4: at least 30 minutes
	WriteTimeout   time.Duration // without the client reading
}

// Validate reports every problem at once.
func (c Config) Validate() error {
	var errs []error
	check := func(ok bool, what string) {
		if !ok {
			errs = append(errs, errors.New(what))
		}
	}
	check(c.Listen != "" || c.ListenTLS != "", "an IMAP address is required")
	for _, a := range []string{c.Listen, c.ListenTLS} {
		_, port, err := net.SplitHostPort(a)
		check(a == "" || err == nil && port != "", "the IMAP address "+a+" must be host:port")
	}
	check(c.TLS != nil || c.ListenTLS == "" && !c.RequireTLS, "TLS for IMAP needs a certificate")
	check(c.Realm != "", "an IMAP realm is required")
	check(c.MaxConnections > 0 && c.MaxPerUser > 0, "the IMAP connections, and those of a user, must be positive")
	check(c.LoginTimeout > 0 && c.IdleTimeout > 0 && c.WriteTimeout > 0, "the IMAP timeouts must be positive")
	return errors.Join(errs...)
}

// Counters are totals since start.
type Counters struct {
	Logins, Refused, TooMany atomic.Uint64
}

// Server is the IMAP server.
type Server struct {
	Counters Counters

	cfg       Config
	backend   Backend
	log       *slog.Logger
	listeners []net.Listener
	wg        sync.WaitGroup

	mu     sync.Mutex
	closed bool
	conns  map[*conn]bool
	users  map[string]int
}

// Listen opens the addresses; Start then serves them.
func Listen(cfg Config, b Backend, log *slog.Logger) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, backend: b, log: log, conns: map[*conn]bool{}, users: map[string]int{}}
	for i, a := range []string{cfg.Listen, cfg.ListenTLS} {
		if a == "" {
			continue
		}
		l, err := net.Listen("tcp", a)
		if err != nil {
			for _, l := range s.listeners {
				l.Close()
			}
			return nil, err
		}
		if i == 1 {
			l = tlsListener{l}
		}
		s.listeners = append(s.listeners, l)
	}
	return s, nil
}

// tlsListener marks the address where TLS comes first.
type tlsListener struct{ net.Listener }

// Addr returns the first address in use.
func (s *Server) Addr() string { return s.listeners[0].Addr().String() }

// Open returns the number of connections.
func (s *Server) Open() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// Start serves until Close.
func (s *Server) Start() {
	for _, l := range s.listeners {
		_, first := l.(tlsListener)
		s.wg.Go(func() { s.accept(l, first) })
	}
}

func (s *Server) accept(l net.Listener, tlsFirst bool) {
	for {
		c, err := l.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed || errors.Is(err, net.ErrClosed) {
				return
			}
			s.log.Warn("imap: accept", "err", err)
			time.Sleep(100 * time.Millisecond) // such as too many open files
			continue
		}
		x := &conn{s: s, net: c, remote: c.RemoteAddr().String()}
		x.use(c)
		s.mu.Lock()
		full := len(s.conns) >= s.cfg.MaxConnections
		if s.closed || full {
			s.mu.Unlock()
			if full {
				s.Counters.TooMany.Add(1)
			}
			c.Close()
			continue
		}
		s.conns[x] = true
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			x.run(tlsFirst)
			c.Close()
			s.mu.Lock()
			delete(s.conns, x)
			if x.key != "" {
				if s.users[x.key]--; s.users[x.key] == 0 {
					delete(s.users, x.key)
				}
			}
			s.mu.Unlock()
		}()
	}
}

// enter counts a user's session, if there may be one more.
func (s *Server) enter(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.users[key] >= s.cfg.MaxPerUser {
		return false
	}
	s.users[key]++
	return true
}

// Close ends every connection.
func (s *Server) Close(ctx context.Context) {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		c.net.Close()
	}
	s.mu.Unlock()
	for _, l := range s.listeners {
		l.Close()
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// use sets the connection commands come from: at first the bare one, then TLS.
func (c *conn) use(n net.Conn) {
	c.io = n
	c.r = bufio.NewReaderSize(n, 4096)
	c.w = bufio.NewWriterSize(&writer{n, c.s.cfg.WriteTimeout}, 1<<15)
}

// writer gives each piece of what is written its own time: a message takes as long
// as it needs, as long as the client reads.
type writer struct {
	net.Conn
	timeout time.Duration
}

func (w *writer) Write(b []byte) (n int, err error) {
	const piece = 1 << 14
	for len(b) > 0 && err == nil {
		var m int
		w.SetWriteDeadline(time.Now().Add(w.timeout))
		m, err = w.Conn.Write(b[:min(piece, len(b))])
		n, b = n+m, b[m:]
	}
	return n, err
}
