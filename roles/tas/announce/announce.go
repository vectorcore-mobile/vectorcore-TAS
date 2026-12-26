// Package announce plays a message to a caller whose call has failed, before
// the call is answered with the error (TS 24.628 §4.2.4;
// docs/plans/m5-announcements.md).
//
// The message is early media in an early dialog of its own between the caller
// and the TAS (Annex D): a reliable 183 with a P-Early-Media header field, then
// the audio, then the error with a Reason header field. The call is never
// answered, so nothing is charged for it.
package announce

import (
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sdp"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
)

// Message is one announcement and when it is played. TS 24.628 §4.2.1 NOTE:
// what triggers an announcement is outside its scope, so this is the operator's
// table.
type Message struct {
	Name string
	// Codes are SIP codes, Causes Q.850 causes. A failure with a Q.850 cause in
	// Reason (RFC 6432) is judged by that, when the message lists causes: it says
	// more than the code. Any other failure is judged by its code.
	Codes, Causes []int
	// When is instead of both: a failure that a module of ours caused (Mark).
	When string
	// NotAfterRinging: not when the called phone rang.
	NotAfterRinging bool
	Clips           []mixer.Clip // played one after the other
	Times           int
}

// Failures that only the TAS can tell from others with the same code: a 603 is
// also what a phone sends when its user declines the call.
const (
	OutgoingBarred = "outgoing-barred" // OCB, TS 24.611 §4.5.2.4.1
	NoCredit       = "no-credit"       // the caller's credit is used up (TS 32.260 §5.3.2.3.2)
)

// Mark notes in our error response r why a module of ours refused the call. The
// module that plays the announcements is an earlier one in the same chain of
// iFCs, so the S-CSCF carries the note: a Warning header field with code 399
// (RFC 3261 §20.43, "miscellaneous warning", text of our own). agent is our name.
func Mark(r *sip.Message, agent, when string) { r.Add("Warning", mark(agent, when)) }

func mark(agent, when string) string { return "399 " + agent + ` "` + when + `"` }

// Unmark takes the note out and returns it, or "": it is not for the phone.
func Unmark(r *sip.Message, agent string) (when string) {
	l, _ := r.List("Warning")
	var rest []string
	for _, v := range l {
		switch strings.TrimSpace(v) {
		case mark(agent, OutgoingBarred):
			when = OutgoingBarred
		case mark(agent, NoCredit):
			when = NoCredit
		default:
			rest = append(rest, v)
		}
	}
	if when == "" {
		return ""
	}
	r.Del("Warning")
	if len(rest) > 0 {
		r.SetList("Warning", rest)
	}
	return when
}

// matches reports whether the message is for this failure. cause 0: none.
func (m *Message) matches(code, cause int, when string, rang bool) bool {
	if rang && m.NotAfterRinging {
		return false
	}
	if m.When != "" {
		return m.When == when
	}
	if cause != 0 && len(m.Causes) > 0 {
		return slices.Contains(m.Causes, cause)
	}
	return slices.Contains(m.Codes, code)
}

// Settings configure the service.
type Settings struct {
	Media mixer.Config
	// Contact is our address for the requests in the early dialog.
	Contact string
	Agent   string // our name in Mark
	Timers  txn.Timers
	// SetupTime is the longest wait for the caller to be ready to listen: its
	// PRACK, and the reservation in its network.
	SetupTime time.Duration
	// MaxTime is the longest a message plays.
	MaxTime  time.Duration
	Messages []Message // the first that matches is played
}

// Validate reports every problem at once.
func (s *Settings) Validate() error {
	errs := []error{s.Media.Validate()}
	if s.SetupTime <= 0 || s.MaxTime <= 0 {
		errs = append(errs, errors.New("setup_time and max_time must be positive"))
	}
	// RFC 3261 §16.6 step 11: Timer C, after which proxies give a call up, is
	// more than 3 minutes; the 183 starts it again.
	if s.SetupTime+s.MaxTime > 3*time.Minute {
		errs = append(errs, errors.New("setup_time and max_time together must be at most 3m: proxies then give the call up (RFC 3261 16.6)"))
	}
	names := map[string]bool{}
	for i, m := range s.Messages {
		bad := func(what string) { errs = append(errs, fmt.Errorf("messages[%d] %q: %s", i, m.Name, what)) }
		if m.Name == "" || names[m.Name] {
			bad("needs a name of its own")
		}
		names[m.Name] = true
		switch {
		case m.When == "" && len(m.Codes) == 0 && len(m.Causes) == 0:
			bad("needs codes, causes or when")
		case m.When != "" && len(m.Codes)+len(m.Causes) > 0:
			bad("has when: codes and causes must be empty")
		case m.When != "" && m.When != OutgoingBarred && m.When != NoCredit:
			bad("when must be " + OutgoingBarred + " or " + NoCredit)
		}
		for _, c := range m.Codes {
			if c < 300 || c > 699 || c == 487 {
				bad(fmt.Sprintf("code %d is not that of a failed call", c)) // 487: the caller hung up
			}
		}
		for _, c := range m.Causes {
			if c < 1 || c > 127 {
				bad(fmt.Sprintf("%d is not a Q.850 cause", c))
			}
		}
		if len(m.Clips) == 0 || m.Times < 1 {
			bad("needs at least one file and one time to play it")
		}
		var d time.Duration
		for _, c := range m.Clips {
			d += c.Duration()
		}
		if d > s.MaxTime {
			bad(fmt.Sprintf("is %s long, over max_time", d.Round(time.Second/10)))
		}
	}
	return errors.Join(errs...)
}

// Counters are totals since start.
type Counters struct {
	Played   atomic.Uint64 // played to the end, or to max_time
	Stopped  atomic.Uint64 // the caller hung up, or was not ready to listen
	Skipped  atomic.Uint64 // a message matched but could not be played, or the other side had played its own
	ByName   map[string]*atomic.Uint64
	NoMedia  atomic.Uint64 // of Skipped: no port
	NotReady atomic.Uint64 // of Stopped: no PRACK, or no bearer, in time
}

// Service plays the announcements.
type Service struct {
	set      Settings
	mix      *mixer.Mixer
	log      *slog.Logger
	Counters Counters

	mu     sync.Mutex
	calls  map[string]*Call // those with an early dialog, by our tag
	closed bool
}

// New creates the service.
func New(set Settings, log *slog.Logger) (*Service, error) {
	if err := set.Validate(); err != nil {
		return nil, err
	}
	m, err := mixer.New(set.Media, log)
	if err != nil {
		return nil, err
	}
	s := &Service{set: set, mix: m, log: log, calls: map[string]*Call{}, Counters: Counters{ByName: map[string]*atomic.Uint64{}}}
	for _, m := range set.Messages {
		s.Counters.ByName[m.Name] = new(atomic.Uint64)
	}
	return s, nil
}

// Active counts the announcements in progress.
func (s *Service) Active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// Messages are the names of the messages, in the order of the table.
func (s *Service) Messages() (out []string) {
	for _, m := range s.set.Messages {
		out = append(out, m.Name)
	}
	return out
}

// Close ends every announcement; the calls get their error.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	calls := make([]*Call, 0, len(s.calls))
	for _, c := range s.calls {
		calls = append(calls, c)
	}
	s.mu.Unlock()
	for _, c := range calls {
		c.finish("the TAS stops", &s.Counters.Stopped, true)
	}
}

// Respond sends a provisional response to the caller's INVITE with this To tag,
// after edit. It reports false once the INVITE has its final response.
type Respond func(code int, toTag string, edit func(*sip.Message)) bool

// tagPrefix marks the To tags of our early dialogs.
const tagPrefix = "ann-"

// Call is one initial INVITE that passes the TAS. It holds all that belongs to
// its announcement.
type Call struct {
	s   *Service
	req *sip.Message // as received
	log *slog.Logger

	mu           sync.Mutex
	rang, played bool // the called side rang; sent early media of its own
	tag          string
	respond      Respond
	pass         func()
	msg          *Message
	out          *sip.Message
	rseq, cseq   uint32 // of our 183
	remoteSeq    uint32 // the caller's last CSeq in the early dialog
	qos          bool   // preconditions are in use (RFC 3312)
	acked        bool   // PRACK came
	reserved     bool   // the caller's network is ready, or it need not be
	mandatory    bool   // nothing may be sent before that
	playing      bool
	over         bool
	desc         mixer.Description
	stream       mixer.Stream // what the caller negotiated
	room         *mixer.Room
	party        *mixer.Party
	setup, limit *time.Timer
	again        *time.Timer // the 183 once more
}

// Call follows an initial INVITE.
func (s *Service) Call(req *sip.Message) *Call {
	n, _, _ := req.CSeq()
	return &Call{s: s, req: req, cseq: n, remoteSeq: n, log: s.log.With("call_id", req.Get("Call-ID"))}
}

// Seen looks at a response of the called side.
func (c *Call) Seen(r *sip.Message) {
	if r.StatusCode <= 100 || r.StatusCode >= 200 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rang = c.rang || r.StatusCode == 180
	c.played = c.played || authorized(r)
}

// authorized: RFC 5009 §8 — "sendrecv" or "sendonly" in a response authorizes
// media from the called side.
func authorized(r *sip.Message) bool {
	l, _ := r.List("P-Early-Media")
	for _, v := range l {
		for p := range strings.SplitSeq(v, ";") {
			if p = strings.ToLower(strings.TrimSpace(p)); p == "sendrecv" || p == "sendonly" {
				return true
			}
		}
	}
	return false
}

// Failed is told that the call has failed with out. With true a message is
// being played: out waits until pass is called, and has a Reason then. Stop must
// be called when it is not needed any more.
func (c *Call) Failed(out *sip.Message, respond Respond, pass func()) bool {
	s := c.s
	code, cause, when := out.StatusCode, causeIn(out), Unmark(out, s.set.Agent)
	c.mu.Lock()
	defer c.mu.Unlock()
	i := slices.IndexFunc(s.set.Messages, func(m Message) bool { return m.matches(code, cause, when, c.rang) })
	if i < 0 || respond == nil {
		return false
	}
	c.msg = &s.set.Messages[i]
	c.log = c.log.With("message", c.msg.Name, "code", code, "cause", cause, "when", when)
	skip := func(why string, err error) bool {
		s.Counters.Skipped.Add(1)
		c.log.Info("announcement: not played", "why", why, "err", err)
		c.close()
		return false
	}
	if c.played {
		// Annex D: only one side may send early media, and it had its turn.
		return skip("the called side sent early media of its own", nil)
	}
	// RFC 3262 §3 — a reliable response only for a caller that supports it.
	if !lists(c.req, "Supported", "100rel") && !lists(c.req, "Require", "100rel") {
		return skip("the caller does not support reliable provisional responses", nil)
	}
	offer := ua.SDP(c.req)
	if offer == nil {
		return skip("the INVITE has no offer", nil)
	}
	c.room = s.mix.NewRoom()
	var err error
	if c.party, err = c.room.Add(func() {}); err != nil {
		s.Counters.NoMedia.Add(1)
		return skip("no media port", err)
	}
	// TS 24.229 §5.1.4.1 a), as for a terminating UE that needs no reservation
	// itself: preconditions are used when the INVITE names them.
	c.qos = lists(c.req, "Supported", "precondition") || lists(c.req, "Require", "precondition")
	body, err := c.answer(offer)
	if err != nil {
		return skip("the offer cannot be answered", err)
	}
	c.tag = tagPrefix + sip.NewTag()
	c.rseq = 1 + rand.Uint32N(1<<31-1) // RFC 3262 §3: 1 to 2**31 - 1, chosen uniformly
	s.mu.Lock()
	if !s.closed {
		s.calls[c.tag] = c
	}
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return skip("the TAS stops", nil)
	}
	c.out, c.respond, c.pass = out, respond, pass
	c.setup = time.AfterFunc(s.set.SetupTime, c.notReady)
	send := func() bool { return respond(183, c.tag, func(r *sip.Message) { c.progress(r, body) }) }
	// RFC 3262 §3 — sent again after T1, then twice as long each time, until the
	// PRACK. SetupTime ends it, instead of 64*T1 with a 5xx: here the call has its
	// own error already.
	wait := s.set.Timers.T1
	c.again = time.AfterFunc(wait, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.acked || c.over {
			return
		}
		send()
		wait *= 2
		c.again.Reset(wait)
	})
	if !send() {
		return skip("the INVITE has its answer already", nil)
	}
	c.log.Info("announcement: 183 sent")
	return true
}

// answer answers an offer of the caller. Caller holds mu.
func (c *Call) answer(offer []byte) ([]byte, error) {
	reserved, mandatory := true, false
	stream, body, err := c.desc.Answer(offer, c.s.set.Media.Address, c.party.Port(), func(m sdp.Media) []string {
		q, ok := sdp.ParseQoS(m)
		if !ok || !c.qos {
			return nil
		}
		reserved, mandatory = q.Met(), q.Mandatory()
		return q.Answer()
	})
	if err != nil {
		return nil, err
	}
	stream.Receive = false // nobody listens to what the caller says
	c.stream, c.reserved, c.mandatory = stream, c.reserved || reserved, mandatory
	if c.playing {
		err = c.party.Set(stream)
	}
	return body, err
}

// progress makes the 183 (TS 24.628 Annex D; RFC 3262 §3, RFC 5009 §8).
func (c *Call) progress(r *sip.Message, body []byte) {
	// RFC 3261 §12.1.1 — the response that makes a dialog has the Record-Route
	// of the request, and a Contact.
	if rr, _ := c.req.List("Record-Route"); len(rr) > 0 {
		r.SetList("Record-Route", rr)
	}
	r.Set("Contact", "<"+c.s.set.Contact+">")
	r.Set("Require", "100rel")
	c.require(r)
	r.Set("RSeq", strconv.FormatUint(uint64(c.rseq), 10))
	r.Set("Allow", allow)
	r.Set("P-Early-Media", "sendonly")
	r.Set("Content-Type", "application/sdp")
	r.Body = body
}

// require: TS 24.229 §5.1.4.1 — a response with SDP has Require: precondition
// when the mechanism is used.
func (c *Call) require(r *sip.Message) {
	if c.qos {
		l, _ := r.List("Require")
		r.Set("Require", strings.Join(append(l, "precondition"), ", "))
	}
}

const allow = "INVITE, ACK, CANCEL, BYE, PRACK, UPDATE"

// Request takes a request in one of our early dialogs. It reports false for any
// other.
func (s *Service) Request(tx *txn.Server) bool {
	to, err := sip.ParseNameAddr(tx.Req.Get("To"))
	if err != nil || !strings.HasPrefix(to.Tag(), tagPrefix) || tx.Req.Method == "CANCEL" {
		return false // a CANCEL has the To of the INVITE: no tag
	}
	s.mu.Lock()
	c := s.calls[to.Tag()]
	s.mu.Unlock()
	from, err := sip.ParseNameAddr(tx.Req.Get("From"))
	if c == nil || err != nil || tx.Req.Get("Call-ID") != c.req.Get("Call-ID") || from.Tag() != tagOf(c.req) {
		tx.Reply(481) // RFC 3261 §12.2.2; the announcement may have ended
		return true
	}
	c.request(tx)
	return true
}

func tagOf(m *sip.Message) string {
	n, _ := sip.ParseNameAddr(m.Get("From"))
	return n.Tag()
}

func (c *Call) request(tx *txn.Server) {
	m := tx.Req
	n, method, err := m.CSeq()
	if err != nil || method != m.Method {
		tx.Reply(400)
		return
	}
	c.mu.Lock()
	if c.over || n <= c.remoteSeq {
		code := 500 // RFC 3261 §12.2.2: out of order
		if c.over {
			code = 481
		}
		c.mu.Unlock()
		tx.Reply(code)
		return
	}
	c.remoteSeq = n
	r := sip.NewResponse(m, 200, c.tag)
	if m.Method == "BYE" {
		// RFC 3261 §15 — a caller may end an early dialog alone. The call itself
		// has failed already, so its error goes out now.
		c.mu.Unlock()
		tx.Respond(r)
		c.finish("the caller ended the early dialog", &c.s.Counters.Stopped, true)
		return
	}
	defer c.mu.Unlock()
	switch m.Method {
	case "PRACK":
		// RFC 3262 §3 — RAck names the RSeq and the CSeq of the 183.
		want := fmt.Sprintf("%d %d INVITE", c.rseq, c.cseq)
		if c.acked || strings.Join(strings.Fields(m.Get("RAck")), " ") != want {
			tx.Reply(481)
			return
		}
	case "UPDATE":
	case "INVITE":
		tx.Reply(491) // RFC 3261 §14.2: the first INVITE is not finished
		return
	default:
		r = sip.NewResponse(m, 405, c.tag)
		r.Set("Allow", allow)
		tx.Respond(r)
		return
	}
	if offer := ua.SDP(m); offer != nil {
		// An offer in the UPDATE, or in the PRACK (RFC 3262 §5): the
		// reservation is done, or the codec changes.
		body, err := c.answer(offer)
		if err != nil {
			c.log.Info("announcement: offer refused", "method", m.Method, "err", err)
			tx.Reply(488)
			return
		}
		c.require(r)
		r.Set("Content-Type", "application/sdp")
		r.Body = body
	}
	if m.Method == "UPDATE" {
		r.Set("Contact", "<"+c.s.set.Contact+">") // RFC 3311 §5.2: a target refresh
	} else {
		c.acked = true
		c.again.Stop()
	}
	tx.Respond(r)
	if c.acked && c.reserved {
		c.play()
	}
}

// notReady: SetupTime is over.
func (c *Call) notReady() {
	c.mu.Lock()
	if c.over || c.playing {
		c.mu.Unlock()
		return
	}
	if c.acked && !c.mandatory {
		// RFC 3312 §5.1 — with "optional" the session can go on without the
		// reservation.
		c.log.Info("announcement: the caller did not say that its bearer is ready; played without")
		c.play()
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.s.Counters.NotReady.Add(1)
	c.finish("the caller was not ready in time", &c.s.Counters.Stopped, true)
}

// play starts the message. Caller holds mu.
func (c *Call) play() {
	if c.playing || c.over {
		return
	}
	c.playing = true
	c.setup.Stop()
	if err := c.party.Set(c.stream); err != nil {
		go c.finish("no audio: "+err.Error(), &c.s.Counters.Stopped, true)
		return
	}
	c.log.Info("announcement: playing", "codec", c.stream.Codec.Name())
	end := func(why string) func() { return func() { c.finish(why, &c.s.Counters.Played, true) } }
	c.limit = time.AfterFunc(c.s.set.MaxTime, end("max_time"))
	c.room.Play(c.msg.Clips, c.msg.Times, end("played"))
}

// Stop ends the announcement: the caller hung up, or the call was answered
// after all.
func (c *Call) Stop() { c.finish("the call is over", &c.s.Counters.Stopped, false) }

// finish is the one end of an announcement. send: the error goes to the caller
// now.
func (c *Call) finish(why string, count *atomic.Uint64, send bool) {
	c.mu.Lock()
	if c.over {
		c.mu.Unlock()
		return
	}
	c.close()
	count.Add(1)
	if count == &c.s.Counters.Played {
		c.s.Counters.ByName[c.msg.Name].Add(1)
	}
	c.log.Info("announcement: ended", "why", why)
	if send {
		reason(c.out)
	}
	pass := c.pass
	c.mu.Unlock()
	if send {
		pass()
	}
}

// close frees everything. Caller holds mu.
func (c *Call) close() {
	c.over = true
	for _, t := range []*time.Timer{c.setup, c.limit, c.again} {
		if t != nil {
			t.Stop()
		}
	}
	if c.room != nil {
		c.room.Close()
	}
	c.s.mu.Lock()
	delete(c.s.calls, c.tag)
	c.s.mu.Unlock()
}

// reason: TS 24.628 §4.2.4 — the error has a Reason header field "with the
// proper cause value". One that came with it stays.
func reason(r *sip.Message) {
	if causeIn(r) != 0 {
		return
	}
	if v := causeOf(r.StatusCode); v != 0 {
		r.Add("Reason", "Q.850;cause="+strconv.Itoa(v))
	}
}

// causeIn is the Q.850 cause in Reason (RFC 6432), or 0.
func causeIn(r *sip.Message) int {
	l, _ := r.List("Reason")
	for _, v := range l {
		proto, params, _ := strings.Cut(v, ";")
		if !strings.EqualFold(strings.TrimSpace(proto), "Q.850") {
			continue
		}
		for p := range strings.SplitSeq(params, ";") {
			if n, val, _ := strings.Cut(p, "="); strings.EqualFold(strings.TrimSpace(n), "cause") {
				if i, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && i > 0 {
					return i
				}
			}
		}
	}
	return 0
}

// causeOf is the Q.850 cause for a SIP code: TS 29.163 table 18, as in
// vectorcore-IMS roles/mgcf/release.go. 0: the table has none.
//
// OPEN: TS 24.628 §4.2.4 does not say which value is the proper one; the table
// is the mapping 3GPP uses toward the telephone network.
func causeOf(code int) int {
	switch code {
	case 404, 485:
		return 1
	case 604:
		return 2
	case 486, 600:
		return 17
	case 480:
		return 20
	case 603, 607:
		return 21
	case 410:
		return 22
	case 433:
		return 24
	case 483:
		return 25
	case 502:
		return 27
	case 484:
		return 28
	case 422:
		return 31
	case 503:
		return 41
	case 488:
		return 50
	case 403, 417, 501:
		return 79
	case 606:
		return 88
	case 513:
		return 95
	case 408, 504:
		return 102
	case 400, 414, 416, 420, 421:
		return 111
	case 401, 402, 405, 406, 407, 413, 415, 423, 428, 436, 437, 438, 440, 481, 482, 487, 493, 500, 505, 580:
		return 127
	}
	if code < 400 {
		return 127 // TS 29.163 §7.2.3.2.19
	}
	return 0
}

func lists(m *sip.Message, header, tag string) bool {
	l, _ := m.List(header)
	return slices.ContainsFunc(l, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), tag) })
}
