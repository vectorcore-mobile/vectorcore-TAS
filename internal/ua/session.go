package ua

import (
	"math/rand/v2"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
)

// Handler is the owner of a call. All its methods run on the call's Loop.
type Handler interface {
	// Offer gets a session description the other side offers, and returns the
	// answer, or nil to refuse the offer (488).
	Offer(s *Session, sdp []byte) []byte
	// MakeOffer returns the description to offer, for a request without one.
	MakeOffer(s *Session) []byte
	// Answer gets the answer to our offer. False ends the call.
	Answer(s *Session, sdp []byte) bool
	// Progress gets each provisional response to our INVITE but 100.
	Progress(s *Session, r *sip.Message)
	// Established is called once, when our INVITE is answered with a 2xx (and
	// Answer accepted it), or when the ACK for our 200 came.
	Established(s *Session, r *sip.Message)
	// Refer gets a REFER in the call's dialog. It must use Accept or Reject.
	Refer(r *Referral)
	// Ended is called once, when the call is over, whichever side or failure
	// ended it. code is the final response to our INVITE that refused it, else 0.
	Ended(s *Session, code int, why string)
}

// InfoHandler is a Handler that takes INFO requests (RFC 6086). The Allow
// header field of its calls lists INFO; Recv-Info is up to the Handler
// (Identity.Response).
type InfoHandler interface {
	Handler
	// Info returns the code to answer with; for 469 also the packages wanted,
	// which the response has to name (§4.2.2).
	Info(s *Session, m *sip.Message) (code int, packages string)
}

// Session is a call: an INVITE dialog usage (RFC 3261 §13 to §15).
type Session struct {
	d    *dialog
	h    Handler
	over bool // Ended was called
	up   bool // Established was called

	// Our side is the UAS of the last INVITE:
	inv       *txn.Server
	okSeq     uint32 // CSeq of the 2xx that waits for its ACK
	okOffer   bool   // that 2xx has our offer
	okTimer   *Timer
	byeAtACK  bool
	acked2xx  func() // ends the wait for that ACK (Loop.hold)
	noAckTime *Timer

	// Our side is the UAC of an INVITE:
	calling   *outgoing
	callSeq   uint32
	answered  bool // an answer to the offer came
	proceeded bool
	cancelTo  bool // CANCEL as soon as it is allowed
	retried   bool // after a 422
	early     map[string]uint32
	acked     map[string]*sip.Message // by the peer's tag

	sdp     []byte // our last description
	pending bool   // our offer in a re-INVITE has no answer yet

	// Session timer (RFC 4028)
	peerAllowsUpdate bool
	minSE            uint32
	refresh, expiry  *Timer
}

// Answer makes a call of a received INVITE and accepts it with 200. The
// handler's Offer or MakeOffer is asked at once. With an error the request
// has been answered.
func (a *Agent) Answer(loop *Loop, tx *txn.Server, id Identity, h Handler) (*Session, error) {
	d, err := a.answering(loop, tx, id)
	if err != nil {
		tx.Reply(400)
		return nil, err
	}
	s := &Session{d: d, h: h, inv: tx}
	d.session = s
	d.register()
	a.mu.Lock()
	a.invites[tx] = s
	a.mu.Unlock()
	if tx.CancelledEarly() {
		s.cancelled()
		return s, nil
	}
	s.accept(tx)
	return s, nil
}

// Contact changes our Contact for the messages that follow.
func (s *Session) Contact(v string) { s.d.id.Contact = v }

// CallID and the tags name the dialog, for Replaces and logs.
func (s *Session) CallID() string { return s.d.callID }

// Remote is the other side's From or To value, with its tag.
func (s *Session) Remote() string { return s.d.remote }

// forgetInvite: a CANCEL can no longer change anything.
func (s *Session) forgetInvite() {
	s.d.a.mu.Lock()
	delete(s.d.a.invites, s.inv)
	s.d.a.mu.Unlock()
}

// cancelled: a CANCEL came for an INVITE that has no final response yet.
func (s *Session) cancelled() {
	if s.over || s.okSeq != 0 || s.up {
		return // RFC 3261 §9.2 — already answered: no effect
	}
	s.d.reply(s.inv, 487)
	s.ended("cancelled", 0)
}

// accept answers an INVITE, the first or a later one, with 200.
func (s *Session) accept(tx *txn.Server) {
	first := !s.up && s.okSeq == 0
	refuse := func(code int) {
		s.d.reply(tx, code)
		if first {
			s.ended("the offer was refused", 0)
		}
	}
	offer := SDP(tx.Req)
	var body []byte
	if offer != nil {
		if body = s.h.Offer(s, offer); body == nil {
			refuse(488)
			return
		}
	} else if len(tx.Req.Body) > 0 && first {
		refuse(415)
		return
	} else if body = s.h.MakeOffer(s); body == nil { // RFC 3261 §13.2.1
		refuse(500)
		return
	}
	if s.over { // the handler ended the call
		s.d.reply(tx, 480)
		return
	}
	r := s.d.response(tx, 200)
	s.d.contact(r)
	s.sessionTimer(tx.Req, r)
	setBody(r, "application/sdp", body)
	s.sdp = body
	s.okOffer = offer == nil
	s.pending = s.okOffer
	s.okSeq, _, _ = tx.Req.CSeq()
	s.d.respond(tx, r)
	if first {
		s.forgetInvite()
	}
	s.awaitACK(tx, r)
}

// awaitACK repeats the 2xx until its ACK comes (RFC 3261 §13.3.1.4).
func (s *Session) awaitACK(tx *txn.Server, r *sip.Message) {
	s.okTimer.Stop()
	s.noAckTime.Stop()
	t := s.d.a.cfg.Timers
	wait := t.T1
	var again func()
	again = func() {
		tx.Respond(r)
		wait = min(2*wait, t.T2)
		s.okTimer = s.d.loop.After(wait, again)
	}
	s.okTimer = s.d.loop.After(wait, again)
	s.noAckTime = s.d.loop.After(64*t.T1, func() {
		s.okTimer.Stop()
		s.okSeq = 0
		if s.byeAtACK { // ended before: §13.3.1.4 — the BYE goes out now
			s.sendBYE()
			s.acked2xx()
			return
		}
		s.hangup("no ACK")
	})
}

// ack is an ACK received in the dialog.
func (s *Session) ack(m *sip.Message) {
	n, _, _ := m.CSeq()
	if s.okSeq == 0 || n != s.okSeq {
		return // repeated
	}
	s.okTimer.Stop()
	s.noAckTime.Stop()
	s.okSeq = 0
	if s.byeAtACK {
		s.sendBYE()
		s.acked2xx()
		return
	}
	if s.over {
		return
	}
	if s.okOffer {
		s.pending = false
		if answer := SDP(m); answer == nil || !s.h.Answer(s, answer) {
			s.hangup("no usable answer in the ACK")
			return
		}
	}
	if !s.up && !s.over {
		s.up = true
		s.h.Established(s, m)
	}
}

// busy is RFC 3261 §14.2 and RFC 3311 §5.2: 500 with a random time of 0
// to 10 seconds.
func (s *Session) busy(tx *txn.Server) {
	r := s.d.response(tx, 500)
	r.Set("Retry-After", itoa(uint32(rand.IntN(11))))
	s.d.respond(tx, r)
}

func (s *Session) reinvite(tx *txn.Server) {
	switch {
	case s.calling != nil: // RFC 3261 §14.2 — our INVITE is in progress
		s.d.reply(tx, 491)
	case s.okSeq != 0 && s.okOffer: // the offer in our 2xx has no answer yet
		s.busy(tx)
	default:
		s.inv = tx
		s.accept(tx)
	}
}

// update is RFC 3311 §5.2.
func (s *Session) update(tx *txn.Server) {
	offer := SDP(tx.Req)
	var body []byte
	if offer != nil {
		if s.pending || s.calling != nil && !s.answered {
			s.d.reply(tx, 491)
			return
		}
		if body = s.h.Offer(s, offer); body == nil {
			s.d.reply(tx, 488)
			return
		}
		s.sdp = body
	}
	r := s.d.response(tx, 200)
	s.d.contact(r)
	s.sessionTimer(tx.Req, r)
	setBody(r, "application/sdp", body)
	s.d.respond(tx, r)
}

// End ends the call, in whatever way its state asks for.
func (s *Session) End(why string) {
	if !s.over {
		s.hangup(why)
	}
}

func (s *Session) hangup(why string) {
	switch {
	case s.calling != nil && !s.up:
		// RFC 3261 §9.1 — a CANCEL only after a provisional response.
		s.cancelTo = true
		if s.proceeded {
			s.cancel()
		}
	case s.okSeq != 0:
		s.byeAtACK = true // §15 — the callee may not send BYE before the ACK
		s.acked2xx = s.d.loop.hold()
	default:
		s.sendBYE()
	}
	s.ended(why, 0)
}

func (s *Session) sendBYE() {
	s.d.send(s.d.newRequest("BYE"), func(*outgoing, *sip.Message) {})
}

// ended is the one way every call ends.
func (s *Session) ended(why string, code int) {
	if s.over {
		return
	}
	s.over = true
	s.refresh.Stop()
	s.expiry.Stop()
	if !s.byeAtACK {
		s.okTimer.Stop()
		s.noAckTime.Stop()
	}
	if s.inv != nil {
		s.forgetInvite()
	}
	s.h.Ended(s, code, why)
	// An ACK that is awaited, or a 2xx to an INVITE being cancelled, still has
	// to find the dialog.
	loop, d := s.d.loop, s.d
	gone := func() { d.session = nil; d.release() }
	if s.byeAtACK {
		loop.After(64*d.a.cfg.Timers.T1, gone)
		return
	}
	gone()
}
