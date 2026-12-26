// Package voicemail is the voicemail server: it answers calls that are
// forwarded to it and records messages, lets users listen to them by phone, and
// tells their phones about new ones (MWI, TS 24.606 V17.0.0). 3GPP has no
// voicemail service: greetings, menus and storage are our own design
// (docs/plans/m6-voicemail-server.md). To the IMS it is an AS acting as
// terminating UA (TS 24.229 §5.7.2).
package voicemail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/smpp"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
	"vectorcore-tas/roles/voicemail/mailbox"
)

// Settings configure the service. All limits are the operator's choice.
type Settings struct {
	Addresses []sip.URI      // what calls to voicemail have in the Request-URI
	Addr      netip.AddrPort // our SIP address
	Trusted   []netip.Prefix // the core
	SCSCF     []Element      // of the core, those that may say whose phone calls
	IOI       string         // for P-Charging-Vector; "" adds none
	Media     mixer.Config
	Prompts   Prompts

	// Everybody has a mailbox; else only those for whom the operator made one.
	Everybody bool
	// NationalPrefix, e.g. "+1", is not spoken, and may be left out when a
	// mailbox number is entered.
	NationalPrefix string

	MaxCalls       int
	MaxCall        time.Duration // the longest call
	KeyTime        time.Duration // the wait for a key
	SessionExpires time.Duration // RFC 4028

	MinMessage, MaxMessage time.Duration
	MaxMessages            int           // in a mailbox
	Keep                   time.Duration // then a message is deleted; 0: never
	// Silence of this length ends a recording; quieter than SilenceDB
	// (relative to the loudest possible) is silence.
	Silence   time.Duration
	SilenceDB float64

	// AlwaysPIN asks for the PIN on the user's own phone, too.
	AlwaysPIN bool
	// TrustAsserted takes a call for the user's own phone by its
	// P-Asserted-Identity alone (ownPhone).
	TrustAsserted  bool
	OtherPhones    bool // listening from other phones, with the PIN
	PINMin, PINMax int
	PINTries       int           // wrong ones before the call ends
	BlockAfter     int           // wrong ones before a mailbox or caller is blocked
	BlockTime      time.Duration // for this long

	MWI        bool
	MWIExpires time.Duration // the longest subscription
	SMS        *SMSSettings  // message waiting by SMS; nil: off
	Visual     *VisualSettings
	SMSC       *SMSCSettings // for SMS and Visual; nil when both are off
}

// Validate reports every problem at once.
func (s Settings) Validate() error {
	errs := []error{s.Media.Validate(), s.Prompts.Validate()}
	check := func(ok bool, what string) {
		if !ok {
			errs = append(errs, errors.New(what))
		}
	}
	check(len(s.Addresses) > 0, "a voicemail address is required")
	for _, u := range s.Addresses {
		check(u.IsSIP() && u.HasUser, fmt.Sprintf("the voicemail address %q must be a SIP URI like sip:voicemail@vm.ims.example.net", u.String()))
	}
	check(!s.Addr.Addr().IsUnspecified(), "the SIP address must be one address, not all") // Contact names it
	check(len(s.Trusted) > 0, "the addresses of the core are required")
	check(len(s.SCSCF) > 0, "ims.s_cscf is required: the S-CSCFs, whose word is taken for whose phone calls")
	for _, e := range s.SCSCF {
		check(slices.ContainsFunc(s.Trusted, func(p netip.Prefix) bool { return p.Bits() <= e.Net.Bits() && p.Contains(e.Net.Addr()) }),
			"ims.s_cscf: "+e.Net.String()+" is not in ims.trusted")
	}
	check(s.NationalPrefix == "" || s.NationalPrefix[0] == '+' && digits(s.NationalPrefix[1:]), "the national prefix must be + and digits, or empty")
	check(s.MaxCalls > 0, "the number of calls must be positive")
	check(s.KeyTime >= time.Second, "the wait for a key must be at least 1s")
	check(s.SessionExpires >= sip.MinSessionExpires*time.Second, "the session interval must be at least 90s (RFC 4028)")
	check(s.MinMessage >= 0 && s.MaxMessage > s.MinMessage, "the longest message must be longer than the shortest")
	check(s.MaxCall > s.MaxMessage, "the longest call must be longer than the longest message")
	check(s.MaxMessages > 0, "the messages in a mailbox must be positive")
	check(s.Keep >= 0, "the time messages are kept must not be negative")
	check(s.Silence >= time.Second && s.SilenceDB < 0, "the silence must be at least 1s, and its level negative (dB)")
	check(s.PINMin >= 4 && s.PINMax >= s.PINMin && s.PINMax <= 16, "a PIN must have 4 to 16 digits")
	check(s.PINTries > 0 && s.BlockAfter >= s.PINTries && s.BlockTime > 0, "the PIN tries, and the block after at least as many, must be positive")
	check(!s.MWI || s.MWIExpires >= time.Minute, "a message waiting subscription must last at least 1m")
	if s.SMS != nil {
		errs = append(errs, s.SMS.validate())
	}
	if s.Visual != nil {
		errs = append(errs, s.Visual.validate())
	}
	if s.SMSC != nil {
		errs = append(errs, s.SMSC.validate())
	}
	check(s.SMSC != nil || s.SMS == nil && s.Visual == nil, "SMS and visual voicemail need an SMSC")
	return errors.Join(errs...)
}

func digits(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }

// Users knows the subscribers: the HSS over Sh.
type Users interface {
	// Identities returns all public identities of the subscriber who has this
	// one, or ErrUnknownUser.
	Identities(ctx context.Context, identity string) ([]string, error)
}

// ErrUnknownUser means there is no such subscriber.
var ErrUnknownUser = errors.New("voicemail: no such user")

// Counters are totals since start.
type Counters struct {
	Calls, Refused, Recorded, TooShort, Full, NotSaved atomic.Uint64
	Logins, WrongPIN, Blocked, Subscribed, Expired     atomic.Uint64
}

// Service is the voicemail server.
type Service struct {
	Counters Counters

	set    Settings
	users  Users
	store  *mailbox.Store
	agent  *ua.Agent
	layer  ua.Layer
	mix    *mixer.Mixer
	log    *slog.Logger
	guard  guard
	mwi    *notifier
	sms    *texter      // nil: off
	visual *visual      // nil: off
	smsc   *smpp.Client // nil: neither needs it

	stop chan struct{}

	mu     sync.Mutex
	closed bool
	calls  map[*call]bool
	open   map[string]int // users in their mailbox by phone, by mailbox
	wg     sync.WaitGroup
}

// New creates the service. Give it to the transaction layer as its core, then
// call Start.
func New(set Settings, store *mailbox.Store, users Users, log *slog.Logger) (*Service, error) {
	if err := set.Validate(); err != nil {
		return nil, err
	}
	m, err := mixer.New(set.Media, log)
	if err != nil {
		return nil, err
	}
	s := &Service{set: set, users: users, store: store, mix: m, log: log, calls: map[*call]bool{}, open: map[string]int{}, stop: make(chan struct{}),
		guard: guard{after: set.BlockAfter, time: set.BlockTime, wrong: map[string]*attempts{}}}
	s.mwi = newNotifier(s)
	if set.SMSC != nil {
		if s.smsc, err = smpp.New(set.SMSC.Config, log); err != nil {
			return nil, err
		}
	}
	if set.Visual != nil {
		if s.visual, err = newVisual(s, *set.Visual); err != nil {
			return nil, err
		}
		s.smsc.OnMessage = s.visual.message
	}
	if set.SMS != nil {
		if s.sms, err = newTexter(s, *set.SMS); err != nil {
			return nil, err
		}
	}
	store.OnChange(func(identities []string) {
		s.mwi.changed(identities)
		if s.sms != nil {
			s.sms.changed(identities)
		}
		if s.visual != nil {
			s.visual.changed(identities)
		}
	})
	return s, nil
}

// Start gives the service its way to the network, before requests arrive.
func (s *Service) Start(c ua.Config, l ua.Layer, w txn.Sender) error {
	c.SessionExpires = s.set.SessionExpires
	a, err := ua.New(c, l, w, s.log)
	if err != nil {
		return err
	}
	if s.visual != nil {
		if err := s.visual.listen(); err != nil {
			return fmt.Errorf("visual voicemail: %w", err)
		}
	}
	s.agent, s.layer = a, l
	if s.set.Keep > 0 {
		s.wg.Add(1)
		go s.expire()
	}
	if s.smsc != nil {
		ctx, cancel := context.WithCancel(context.Background())
		s.wg.Go(func() { s.smsc.Run(ctx) })
		if s.sms != nil {
			s.wg.Go(func() { s.sms.run(ctx) })
		}
		if s.visual != nil {
			s.wg.Go(func() { s.visual.run(ctx) })
		}
		s.wg.Go(func() { <-s.stop; cancel() })
	}
	return nil
}

func (s *Service) expire() {
	defer s.wg.Done()
	for {
		if n := s.store.Expire(time.Now().Add(-s.set.Keep)); n > 0 {
			s.Counters.Expired.Add(uint64(n))
			s.log.Info("old voicemail messages deleted", "messages", n)
		}
		select {
		case <-s.stop:
			return
		case <-time.After(time.Hour):
		}
	}
}

// Active returns the number of calls, and of phones subscribed to message waiting.
func (s *Service) Active() (calls, subscribed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls), int(s.mwi.active.Load())
}

// SMSStatus is message waiting by SMS.
type SMSStatus struct {
	Enabled, Connected bool // Connected: with the SMSC
	Sent, Refused      uint64
	Waiting            int // users to be told
}

// SMSCConnected reports whether there is a session with the SMSC.
func (s *Service) SMSCConnected() bool { return s.smsc != nil && s.smsc.Bound() }

// SMS returns the state of message waiting by SMS.
func (s *Service) SMS() SMSStatus {
	if s.sms == nil {
		return SMSStatus{}
	}
	return SMSStatus{true, s.SMSCConnected(), s.sms.Sent.Load(), s.sms.Refused.Load(), s.sms.waiting()}
}

// Store returns the mailboxes.
func (s *Service) Store() *mailbox.Store { return s.store }

// Close ends every call and subscription and waits for that, or for ctx.
// Messages being recorded are kept.
func (s *Service) Close(ctx context.Context) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	for c := range s.calls {
		c.loop.Post(func() { c.end("the voicemail server stops") })
	}
	s.mu.Unlock()
	close(s.stop)
	s.mwi.close()
	if s.visual != nil {
		s.visual.imap.Close(ctx)
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// ACK implements txn.Core.
func (s *Service) ACK(_ transport.Source, m *sip.Message) { s.agent.ACK(m) }

// Request implements txn.Core.
func (s *Service) Request(tx *txn.Server) {
	if s.agent.Request(tx) {
		return
	}
	m := tx.Req
	if m.Method == "CANCEL" {
		// RFC 3261 §9.2. The call may not have reached the agent yet: Answer
		// then sees the mark.
		if inv := s.layer.FindInvite(m); inv != nil {
			tx.Reply(200)
			inv.CancelEarly()
			return
		}
		tx.Reply(481)
		return
	}
	refuse := func(code int, why string) {
		s.Counters.Refused.Add(1)
		s.log.Info("voicemail: request refused", "method", m.Method, "code", code, "why", why, "remote", tx.Src.Remote, "call_id", m.Get("Call-ID"))
		s.reply(tx, code, nil)
	}
	if _, method, err := m.CSeq(); err != nil || method != m.Method {
		refuse(400, "bad CSeq")
		return
	}
	if to, err := sip.ParseNameAddr(m.Get("To")); err != nil || to.Tag() != "" {
		refuse(481, "no such dialog")
		return
	}
	switch m.Method {
	case "OPTIONS":
		s.reply(tx, 200, func(r *sip.Message) { r.Set("Allow", ua.Allow) })
		return
	case "INVITE", "SUBSCRIBE":
	default:
		s.reply(tx, 405, func(r *sip.Message) { r.Set("Allow", ua.Allow) })
		return
	}
	// The identities in a request are only worth something from the core (TS
	// 24.229 §4.4: the trust domain).
	if !s.trusted(tx.Src.Remote.Addr()) {
		refuse(403, "not from the core")
		return
	}
	if list := ua.Unsupported(m); len(list) > 0 {
		s.Counters.Refused.Add(1)
		s.reply(tx, 420, func(r *sip.Message) { r.SetList("Unsupported", list) })
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		refuse(503, "stopping")
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() { // the HSS may take its time
		defer s.wg.Done()
		if m.Method == "INVITE" {
			s.invite(tx, refuse)
		} else {
			s.mwi.subscribe(tx, refuse)
		}
	}()
}

func (s *Service) trusted(a netip.Addr) bool {
	for _, p := range s.set.Trusted {
		if p.Contains(a.Unmap()) {
			return true
		}
	}
	return false
}

func (s *Service) reply(tx *txn.Server, code int, change func(*sip.Message)) {
	r := sip.NewResponse(tx.Req, code, tx.Tag)
	s.response(tx.Req, r)
	if change != nil {
		change(r)
	}
	tx.Respond(r)
}

// invite finds out what a call is for.
func (s *Service) invite(tx *txn.Server, refuse func(int, string)) {
	m := tx.Req
	if !s.mine(m.RequestURI) {
		refuse(404, "not a voicemail address")
		return
	}
	c := newCall(s, m)
	taken := false
	defer func() {
		if !taken {
			c.loop.Stop()
		}
	}()
	if box, reason, forwarded := forwardedFrom(m); forwarded {
		if box == "" {
			refuse(404, "forwarded, but neither target nor History-Info names the mailbox")
			return
		}
		b, code := s.find(box)
		if code != 0 {
			refuse(code, "no mailbox for "+box)
			return
		}
		c.box, c.to, c.reason = b, box, reason
		c.begin = c.greet
		_, list, _ := s.store.Get(b.ID)
		c.full = len(list) >= s.set.MaxMessages
		c.what = "message"
	} else if own := s.ownPhone(tx); own != "" {
		b, code := s.find(own)
		if code != 0 {
			refuse(code, "no mailbox for "+own)
			return
		}
		c.box, c.full, c.what = b, true, "own phone"
		c.begin = c.login
	} else if s.set.OtherPhones {
		c.full, c.what = true, "other phone"
		c.begin = c.askMailbox
	} else {
		refuse(403, "not the user's own phone")
		return
	}
	s.mu.Lock()
	if s.closed || len(s.calls) >= s.set.MaxCalls {
		s.mu.Unlock()
		refuse(503, "too many calls, or stopping")
		return
	}
	s.calls[c] = true
	s.wg.Add(1)
	taken = true
	c.loop.Post(func() { c.start(tx, refuse) }) // before Close can end it
	s.mu.Unlock()
}

// mine reports whether a Request-URI is one of the voicemail addresses, or its
// user part at our own address. Parameters (RFC 4458) do not count.
func (s *Service) mine(ruri string) bool {
	u, err := sip.ParseURI(ruri)
	if err != nil || !u.IsSIP() {
		return false
	}
	host, err := netip.ParseAddr(strings.Trim(u.Host, "[]"))
	us := err == nil && host.Unmap() == s.set.Addr.Addr().Unmap()
	for _, a := range s.set.Addresses {
		if u.User == a.User && (us || strings.EqualFold(u.Host, a.Host)) {
			return true
		}
	}
	return false
}

// find returns the mailbox of an identity, and makes it when everybody has
// one. code is not 0 when there is none.
func (s *Service) find(identity string) (b mailbox.Box, code int) {
	all, err := s.users.Identities(context.Background(), identity)
	switch {
	case errors.Is(err, ErrUnknownUser):
		return b, 404
	case err != nil:
		// The HSS cannot be asked: who has had a mailbox still has it.
		if b, err := s.store.Known(identity); err == nil {
			return b, 0
		}
		s.log.Warn("voicemail: the HSS could not be asked", "user", identity, "err", err)
		return b, 503
	}
	if s.set.Everybody {
		b, err = s.store.Make(identity, all)
	} else {
		b, err = s.store.Find(identity, all)
	}
	switch {
	case errors.Is(err, mailbox.ErrNotFound):
		return b, 404
	case err != nil:
		s.log.Error("voicemail: no mailbox could be made", "user", identity, "err", err)
		return b, 500
	}
	return b, 0
}

// Provision makes a mailbox by hand.
func (s *Service) Provision(ctx context.Context, identity string) (mailbox.Box, error) {
	all, err := s.users.Identities(ctx, identity)
	if err != nil {
		return mailbox.Box{}, err
	}
	return s.store.Make(identity, all)
}
