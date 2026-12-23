package ro

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

// ErrEnded means End was called before the OCS had decided.
var ErrEnded = errors.New("ro: ended before the OCS answered")

// StopReason says why the service must not start or go on.
type StopReason int

const (
	StopCredit    StopReason = iota // the credit is used up
	StopRefused                     // the OCS refused for another reason
	StopNoAnswer                    // no OCS answered
	StopBadAnswer                   // the OCS's answer was not understood
	StopAborted                     // Abort-Session-Request
)

func (r StopReason) String() string {
	return [...]string{"no credit left", "refused by the OCS", "no answer from the OCS",
		"answer of the OCS not understood", "aborted by the OCS"}[r]
}

// Stop is the decision that the service must not start or go on.
type Stop struct {
	Reason StopReason
	Result uint32 // the OCS's result code, 0 when it sent none
}

func (s *Stop) Error() string {
	if s.Result == 0 {
		return "ro: " + s.Reason.String()
	}
	return fmt.Sprintf("ro: %s (%d)", s.Reason, s.Result)
}

// Session is one charged service: one user paying for one call. It is the
// client of RFC 4006 §7 (first interrogation with CCR, then intermediate and
// final interrogations), charged by time.
//
// Use: Client.Start, then Granted before the service goes on, Answered when
// it becomes active, and End when it is over. End must be called for every
// session, however it went; more than once does no harm.
//
// One goroutine (run) owns the state below the line; the methods send it
// events. It never blocks, so neither do they.
type Session struct {
	c      *Client
	id     string
	sv     Service
	onStop func(*Stop)
	log    *slog.Logger

	events  chan func()
	done    chan struct{} // closed when the session is over for us and the OCS
	decided chan struct{} // closed when verdict is set
	verdict error
	allowed atomic.Pointer[Allowance]

	// Owned by run.

	info     *codec.AVP // sent in renewals and, unless End has its own, at the end
	number   uint32     // next CC-Request-Number
	host     int        // index in Config.DestinationHosts
	peer     string     // without those: the OCS that answered; "" before
	open     bool       // the OCS holds a session
	over     bool       // run must return
	stopped  bool       // Stop was reported
	stopWith TerminationCause
	failure  FailureHandling // Config's until the OCS sends its own
	failover bool            // the OCS allows a backup OCS

	pending  *exchange // the request being answered, nil: none
	answered *event    // Answered waits for pending
	reauth   bool      // Re-Auth-Request waits for pending
	ended    *event    // End was called

	activeAt time.Time // zero: not answered yet
	reported uint32    // seconds told to the OCS so far

	// The last grant.
	unlimited bool          // no grant to watch
	exempt    bool          // the OCS wants no more reports until the end
	total     uint32        // seconds of service allowed since activeAt
	final     bool          // Final-Unit-Indication
	margin    time.Duration // renew this long before total is reached
	validTo   time.Time     // zero: no Validity-Time
}

type event struct {
	at    time.Time
	info  *codec.AVP
	cause TerminationCause
}

// exchange is one request and the wait for its answer.
type exchange struct {
	req    ccr
	cancel context.CancelFunc
	answer chan reply // one value
	sentAt time.Time
	txAt   time.Time
	late   bool // Tx passed and the service was let through
}

type reply struct {
	m   *codec.Message
	err error
}

// Start opens a session and asks for the first time (INITIAL_REQUEST).
// onStop is called, once and on its own goroutine, when a service that was
// granted must end; the owner ends the service and then calls End. info is
// Service-Information, or nil.
func (c *Client) Start(sv Service, info *codec.AVP, onStop func(*Stop)) (*Session, error) {
	if err := sv.validate(); err != nil {
		return nil, err
	}
	if c.send == nil {
		return nil, errors.New("ro: not attached")
	}
	id := codec.NewSessionID(c.cfg.OriginHost)
	s := &Session{c: c, id: id, sv: sv, onStop: onStop, log: c.log.With("ro_session", id), info: info,
		events: make(chan func()), done: make(chan struct{}), decided: make(chan struct{}),
		failure: c.cfg.FailureHandling, unlimited: true}
	c.add(s)
	go s.run(time.Now())
	return s, nil
}

// ID is the Session-Id.
func (s *Session) ID() string { return s.id }

// Allowance is what the OCS allowed so far.
type Allowance struct {
	Seconds uint32 // of service, from the answer on, all grants together
	Final   bool   // no more will come (Final-Unit-Indication)
}

// Allowance returns false while no time was granted, and when the service goes
// on without credit control.
func (s *Session) Allowance() (Allowance, bool) {
	if a := s.allowed.Load(); a != nil {
		return *a, true
	}
	return Allowance{}, false
}

// Granted waits for the decision on the first request: nil lets the service
// go on, a *Stop does not. It waits no longer than Tx for each OCS tried.
func (s *Session) Granted(ctx context.Context) error {
	select {
	case <-s.decided:
		return s.verdict
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Answered tells that the service became active: time counts from now. info
// replaces the Service-Information, unless nil.
func (s *Session) Answered(info *codec.AVP) {
	ev := &event{at: time.Now(), info: info}
	s.post(func() {
		if !s.activeAt.IsZero() || s.ended != nil {
			return
		}
		s.activeAt = ev.at
		if info != nil {
			s.info = info
		}
		s.answered = ev
	})
}

// End tells that the service is over, or never came to be. cause is used
// unless the OCS made the service end. info replaces the
// Service-Information, unless nil.
func (s *Session) End(cause TerminationCause, info *codec.AVP) {
	ev := &event{at: time.Now(), info: info, cause: cause}
	s.post(func() {
		if s.ended == nil {
			s.ended = ev
			s.decide(ErrEnded)
		}
	})
}

// Done is closed when the last request was answered or given up.
func (s *Session) Done() <-chan struct{} { return s.done }

// post gives f to run, unless the session is over.
func (s *Session) post(f func()) {
	select {
	case s.events <- f:
	case <-s.done:
	}
}

// ask is post for a result code.
func (s *Session) ask(f func() uint32) uint32 {
	ch := make(chan uint32, 1)
	s.post(func() { ch <- f() })
	select {
	case r := <-ch:
		return r
	case <-s.done:
		select {
		case r := <-ch:
			return r
		default:
			return ResultUnknownSession
		}
	}
}

// abort is an Abort-Session-Request. TS 32.260 §5.3.2.3.1 — it ends the
// service; TS 32.299 §6.5.5 — the session is then closed with
// CCR [Terminate], which End sends.
func (s *Session) abort() uint32 {
	return s.ask(func() uint32 {
		s.stop(&Stop{Reason: StopAborted}, CauseAdministrative)
		return codec.DiameterSuccess
	})
}

// reAuth is a Re-Auth-Request (RFC 4006 §5.5). The update may overtake the
// answer to it: "the server SHOULD process the Credit-Control-Request as if
// it was received in answer to the server initiated credit re-authorization".
func (s *Session) reAuth() uint32 {
	return s.ask(func() uint32 {
		switch {
		case s.stopped || s.ended != nil:
			return ResultUnknownSession
		case s.pending != nil && s.pending.req.typ == Update:
			// An update is already on its way: DIAMETER_SUCCESS.
			return codec.DiameterSuccess
		}
		s.reauth = true
		return resultLimitedSuccess
	})
}

// decide sets the answer to Granted; only the first one counts.
func (s *Session) decide(err error) (first bool) {
	select {
	case <-s.decided:
		return false
	default:
		s.verdict = err
		close(s.decided)
		return true
	}
}

// stop ends the service. cause goes in the final request.
func (s *Session) stop(st *Stop, cause TerminationCause) {
	if s.stopped || s.ended != nil {
		return
	}
	s.stopped, s.stopWith = true, cause
	s.log.Info("ro service stopped", "reason", st.Reason, "result", st.Result)
	if !s.decide(st) && s.onStop != nil {
		go s.onStop(st)
	}
}

func (s *Session) run(at time.Time) {
	defer s.c.remove(s)
	defer close(s.done)
	defer func() {
		if s.pending != nil {
			s.pending.cancel()
		}
	}()
	s.request(ccr{typ: Initial, at: at})
	timer := time.NewTimer(0)
	defer timer.Stop()
	for !s.over {
		var wake <-chan time.Time
		if t, ok := s.deadline(); ok {
			timer.Reset(time.Until(t))
			wake = timer.C
		} else {
			timer.Stop()
		}
		var answer chan reply
		if s.pending != nil {
			answer = s.pending.answer
		}
		select {
		case f := <-s.events:
			f()
		case r := <-answer:
			s.received(r)
		case <-wake:
			s.elapsed(time.Now())
		}
		s.next()
	}
}

// next sends the request that waited for the one before it, the end first.
func (s *Session) next() {
	if s.over || s.pending != nil {
		return
	}
	switch {
	case s.ended != nil && !s.open:
		// RFC 4006 §7 — Idle: nothing to close.
		s.over = true
	case s.ended != nil:
		e := s.ended
		if e.info != nil {
			s.info = e.info
		}
		cause := e.cause
		if s.stopped {
			cause = s.stopWith
		}
		s.usage(ccr{typ: Termination, at: e.at, cause: cause}, new(reasonFinal))
	case s.stopped:
		// With a session at the OCS, wait for End; without one it is over.
		s.over = !s.open
	case s.answered != nil && s.exempt:
		s.answered = nil
	case s.answered != nil:
		at := s.answered.at
		s.answered, s.reauth = nil, false
		s.report(at, nil)
	case s.reauth:
		s.reauth = false
		s.report(time.Now(), new(reasonForced))
	}
}

// used is the seconds of service up to t.
//
// RFC 4006 §8.21 — CC-Time is in whole seconds; no clause found says how a
// part of a second is counted. It is dropped (operator decision 2026-12-23,
// docs/plans/m4-ro.md §1), and only once per call: each report is the
// difference of two totals.
func (s *Session) used(t time.Time) uint32 {
	if s.activeAt.IsZero() || t.Before(s.activeAt) {
		return 0
	}
	return max(uint32(t.Sub(s.activeAt)/time.Second), s.reported)
}

func (s *Session) report(at time.Time, why *reason) {
	s.usage(ccr{typ: Update, at: at, requested: new(uint32(s.c.cfg.RequestTime / time.Second))}, why)
}

// usage sends r with the time used since the last report (RFC 4006 §8.19).
//
// TS 32.299 §7.2.175 — Reporting-Reason "shall always and shall only be sent
// when usage is being reported". OPEN: none of its values fits the update at
// the answer, which reports 0 s; it is sent without one.
func (s *Session) usage(r ccr, why *reason) {
	total := s.used(r.at)
	r.used, r.reason = new(total-s.reported), why
	s.reported = total
	s.request(r)
}

// request sends r as a new request.
func (s *Session) request(r ccr) {
	if r.typ == Initial {
		r.requested = new(uint32(s.c.cfg.RequestTime / time.Second))
	}
	r.sessionID, r.number, r.information = s.id, s.number, s.info
	s.number++
	s.transmit(r, false, false)
}

// destination is the OCS the next request names, or "".
func (s *Session) destination() string {
	if h := s.c.cfg.DestinationHosts; len(h) > 0 {
		return h[s.host]
	}
	return s.peer
}

// nextOCS goes over to another OCS; false when there is none to try. Without
// configured hosts the request is sent once more without Destination-Host, so
// that the agent can choose another.
func (s *Session) nextOCS() bool {
	if len(s.c.cfg.DestinationHosts) == 0 {
		named := s.peer != ""
		s.peer = ""
		return named
	}
	if s.host+1 >= len(s.c.cfg.DestinationHosts) {
		return false
	}
	s.host++
	return true
}

// transmit sends r to the current OCS. again means it may have reached
// another one before. RFC 4006 §5.7 — with TERMINATE nothing is awaited
// beyond Tx; otherwise the answer may come later.
func (s *Session) transmit(r ccr, again, late bool) {
	m := r.message(s.c.cfg, s.destination(), s.sv)
	if again {
		// RFC 6733 §3 — T: a possible duplicate, sent again after a failure.
		m.Header.Flags |= codec.FlagRetransmit
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.c.cfg.RequestTimeout)
	now := time.Now()
	x := &exchange{req: r, cancel: cancel, answer: make(chan reply, 1), sentAt: now, txAt: now.Add(s.c.cfg.Tx), late: late}
	s.pending = x
	send := s.c.send
	go func() {
		ans, err := send.Request(ctx, m)
		x.answer <- reply{ans, err}
	}()
	s.log.Debug("ro request", "type", r.typ, "number", r.number, "ocs", s.destination())
}

// quotaEnd is when the granted time is used up; ok is false while no time
// is running or none was granted.
func (s *Session) quotaEnd() (t time.Time, ok bool) {
	if s.unlimited || s.activeAt.IsZero() {
		return time.Time{}, false
	}
	return s.activeAt.Add(time.Duration(s.total) * time.Second), true
}

// deadline is the next time something is due.
func (s *Session) deadline() (time.Time, bool) {
	var t time.Time
	sooner := func(x time.Time) {
		if t.IsZero() || x.Before(t) {
			t = x
		}
	}
	end, running := s.quotaEnd()
	switch p := s.pending; {
	case p != nil && p.req.typ == Termination:
		// RFC 4006 §7 — PendingT has no Tx: no user waits for this answer.
		// RequestTimeout ends the wait.
	case p != nil && !p.late:
		sooner(p.txAt)
		// A request sent when the time was already used up has until Tx.
		if running && p.sentAt.Before(end) && !s.stopped && s.ended == nil {
			sooner(end)
		}
	case p != nil || s.stopped || s.ended != nil:
	default:
		if running && s.final {
			sooner(end)
		} else if running {
			sooner(end.Add(-s.margin))
		}
		if !s.validTo.IsZero() {
			sooner(s.validTo)
		}
	}
	return t, !t.IsZero()
}

// elapsed acts on a deadline.
func (s *Session) elapsed(now time.Time) {
	if t, ok := s.deadline(); !ok || now.Before(t) {
		return
	}
	if s.pending != nil {
		s.overdue()
		return
	}
	end, running := s.quotaEnd()
	switch {
	case running && s.final && !now.Before(end):
		// RFC 4006 §5.6.1 — when the final units are used the service ends.
		s.stop(&Stop{Reason: StopCredit}, CauseAdministrative)
	case running && !s.final && !now.Before(end):
		s.report(now, new(reasonExhausted))
	case running && !s.final && !now.Before(end.Add(-s.margin)):
		// TS 32.299 §6.5.2 — the service goes on meanwhile.
		s.report(now, new(reasonThreshold))
	default:
		// RFC 4006 §8.33 — the grant was not used within its Validity-Time.
		s.report(now, new(reasonValidityTime))
	}
}

// overdue: Tx passed without an answer, or the granted time is used up while
// more was asked for. TS 32.299 §6.5.2 — the service goes on "until the
// original quota had been consumed", so the second is treated as the first.
func (s *Session) overdue() {
	p := s.pending
	if s.failure == Terminate {
		p.cancel()
		s.pending = nil
		s.log.Warn("ro no answer within Tx", "type", p.req.typ, "number", p.req.number)
		s.failed(p.req.typ, false)
		return
	}
	// RFC 4006 §5.7 — CONTINUE and RETRY_AND_TERMINATE: "the service will be
	// granted to the end user when the timer Tx expires"; the usage is
	// counted and the late answer awaited.
	p.late = true
	s.log.Warn("ro answer late, service goes on", "type", p.req.typ, "number", p.req.number)
	s.decide(nil)
}

// failed: the request could not be delivered to any OCS we may use. The
// session is over on both sides (RFC 4006 §7, new state Idle). mayGrant is
// whether CONTINUE applies.
func (s *Session) failed(typ RequestType, mayGrant bool) {
	s.open = false
	goesOn := typ != Termination && mayGrant && s.failure == Continue
	s.c.unheard(goesOn)
	if typ == Termination {
		s.over = true
		return
	}
	if goesOn {
		s.uncharged("no OCS answered")
		return
	}
	s.stop(&Stop{Reason: StopNoAnswer}, CauseAdministrative)
}

// uncharged lets the service go on with no more credit control.
func (s *Session) uncharged(why string) {
	s.log.Warn("ro service goes on without credit control", "why", why)
	s.allowed.Store(nil)
	s.decide(nil)
	s.over = true
}

// received acts on an answer, or on the news that there will be none.
func (s *Session) received(r reply) {
	p := s.pending
	p.cancel()
	s.pending = nil
	typ := p.req.typ

	var a Answer
	var bad error
	if r.err == nil {
		a, bad = ReadAnswer(r.m)
	}
	// RFC 4006 §7 — "failure to send" and "temporary error".
	switch {
	case r.err != nil,
		a.Result == codec.DiameterTooBusy, a.Result == codec.DiameterUnableToDeliver, a.Result == ResultLoopDetected:
		s.log.Warn("ro request failed", "type", typ, "number", p.req.number, "result", a.Result, "err", r.err)
		// RFC 4006 §5.7 — a new session may go to another OCS; a running one
		// only when the OCS allows it.
		if (typ == Initial || s.failover) && s.nextOCS() {
			s.transmit(p.req, r.err != nil, p.late)
			return
		}
		s.failed(typ, true)
		return
	}
	s.c.heard(text(r.m, codec.CodeOriginHost))
	switch {
	case typ == Termination:
		if bad != nil || !success(a.Result) {
			s.log.Warn("ro final request not accepted", "result", a.Result, "err", bad)
		}
		s.over = true
		return
	case bad != nil:
		// RFC 4006 §8.17 — "the client MUST terminate the credit-control
		// session and indicate ... DIAMETER_BAD_ANSWER."
		s.log.Warn("ro answer not understood", "number", p.req.number, "err", bad)
		s.open = true
		s.stop(&Stop{Reason: StopBadAnswer}, CauseBadAnswer)
		return
	}
	if len(s.c.cfg.DestinationHosts) == 0 {
		s.peer = text(r.m, codec.CodeOriginHost)
	}
	// TS 32.299 §6.3.9 — the OCS's value overrides ours.
	if a.Failure != nil {
		s.failure = *a.Failure
	}
	s.failover = a.Failover
	switch {
	case a.Result == ResultNotApplicable:
		s.open = false
		s.uncharged("the OCS wants none (4011)")
		return
	case !success(a.Result):
		// TS 32.260 §5.3.2.3.1 — any other unsuccessful result ends the
		// service. RFC 4006 §7 — the session is closed on both sides.
		s.open = false
		s.stop(refusal(a.Result), CauseAdministrative)
		return
	}
	s.open = true
	switch {
	case a.ServiceResult == ResultNotApplicable:
		// The OCS still holds the session, so it is closed at the end.
		s.unlimited, s.exempt, s.final, s.validTo = true, true, false, time.Time{}
		s.allowed.Store(nil)
		s.decide(nil)
	case a.ServiceResult != 0 && !success(a.ServiceResult):
		s.stop(refusal(a.ServiceResult), CauseAdministrative)
	case a.Granted == nil || *a.Granted == 0:
		// TS 32.299 §6.5.3 — "When zero quota has been granted by the OCS,
		// the termination action shall be enforced at the reception of the
		// CCA message."
		s.stop(&Stop{Reason: StopCredit}, CauseAdministrative)
	default:
		s.grant(a)
		s.decide(nil)
	}
}

func refusal(result uint32) *Stop {
	if result == ResultCreditLimit {
		return &Stop{Reason: StopCredit, Result: result}
	}
	return &Stop{Reason: StopRefused, Result: result}
}

// grant starts a new quota. RFC 4006 §5.3 — new units "apply from the point
// where the measurement of the reported used units stopped".
func (s *Session) grant(a Answer) {
	s.unlimited, s.exempt, s.final = false, false, a.Final
	s.total = uint32(min(uint64(s.reported)+uint64(*a.Granted), 1<<32-1))
	s.margin = s.c.cfg.RenewBefore
	if a.Threshold > 0 {
		s.margin = a.Threshold
	}
	// A grant no longer than the margin would be renewed the moment it
	// arrives, again and again. Whole seconds, as used counts them.
	s.margin = min(s.margin, time.Duration(*a.Granted/2)*time.Second)
	s.validTo = time.Time{}
	if a.Validity > 0 {
		s.validTo = time.Now().Add(a.Validity)
	}
	s.allowed.Store(&Allowance{Seconds: s.total, Final: s.final})
	s.log.Debug("ro time granted", "seconds", *a.Granted, "final", a.Final)
}
