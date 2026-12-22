package ua

import (
	"slices"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
)

// Call is an INVITE to send.
type Call struct {
	Target string // Request-URI
	From   string // From value, without tag
	To     string // To value
	Route  []string
	Header []sip.Header // further header fields
	SDP    []byte       // the offer
}

// Call sends an INVITE (RFC 3261 §13.2).
func (a *Agent) Call(loop *Loop, c Call, id Identity, h Handler) *Session {
	d := &dialog{a: a, loop: loop, id: id, callID: sip.NewTag(), local: c.From + ";tag=" + sip.NewTag(), remote: c.To,
		target: c.Target, routes: c.Route}
	s := &Session{d: d, h: h, sdp: c.SDP, early: map[string]uint32{}, acked: map[string]*sip.Message{}}
	d.session = s
	d.register()
	s.invite(c)
	return s
}

func (s *Session) invite(c Call) {
	m := s.d.newRequest("INVITE")
	s.callSeq = s.d.cseq
	s.d.contact(m)
	m.Headers = append(m.Headers, c.Header...)
	s.timerRequest(m)
	setBody(m, "application/sdp", c.SDP)
	s.calling = s.d.send(m, func(o *outgoing, r *sip.Message) { s.inviteResponse(c, o, r) })
}

func (s *Session) inviteResponse(c Call, o *outgoing, r *sip.Message) {
	switch {
	case r == nil:
		s.calling = nil
		s.ended("no answer from the network", 408) // RFC 3261 §8.1.3.1
	case r.StatusCode < 200:
		s.provisional(r)
	case r.StatusCode < 300:
		s.accepted(r)
	case r.StatusCode == 422 && !s.retried && !s.over: // RFC 4028 §7.3
		s.retried = true
		if v, err := sip.ParseMinSE(r.Get("Min-SE")); err == nil {
			s.minSE = max(s.minSE, v)
			s.proceeded = false
			s.invite(c)
			return
		}
		fallthrough
	default:
		s.calling = nil
		s.ended("refused", r.StatusCode)
	}
}

func (s *Session) provisional(r *sip.Message) {
	s.proceeded = true
	if s.cancelTo {
		s.cancel()
		return
	}
	if s.over || s.up || r.StatusCode == 100 {
		return
	}
	if has(r, "Require", "100rel") && !s.prack(r) {
		return // repeated, or out of order: not processed (RFC 3262 §4)
	}
	if sdp := SDP(r); sdp != nil && has(r, "Require", "100rel") && !s.answered {
		// RFC 3262 §5 — the answer to an offer in the INVITE. In an unreliable
		// response it is only a preview (RFC 3261 §13.2.1).
		s.answered = true
		if !s.h.Answer(s, sdp) {
			s.End("no usable answer")
			return
		}
	}
	if !s.over {
		s.h.Progress(s, r)
	}
}

// prack acknowledges a reliable provisional response (RFC 3262 §4). It
// reports false for one that must not be processed.
func (s *Session) prack(r *sip.Message) bool {
	tag := tagOf(r.Get("To"))
	seq, ok := number(r.Get("RSeq"))
	if !ok || tag == "" {
		return false
	}
	last, seen := s.early[tag]
	if seen && seq != last+1 {
		return false
	}
	s.early[tag] = seq
	d := s.branch(r)
	d.cseq = s.d.cseq
	m := d.newRequest("PRACK")
	s.d.cseq = d.cseq // one count for all early dialogs: only its order matters
	m.Set("RAck", itoa(seq)+" "+itoa(s.callSeq)+" INVITE")
	d.send(m, func(*outgoing, *sip.Message) {})
	return true
}

func number(v string) (uint32, bool) {
	if v == "" || len(v) > 10 {
		return 0, false
	}
	n := uint64(0)
	for _, c := range []byte(v) {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + uint64(c-'0')
	}
	return uint32(n), n <= 1<<31-1
}

// branch is the dialog that a response to our INVITE makes (RFC 3261 §12.1.2).
// Proxies may fork, so there can be several.
func (s *Session) branch(r *sip.Message) *dialog {
	d := *s.d
	d.remote = r.Get("To")
	if t := contactURI(r); t != "" {
		d.target = t
	}
	d.routes, _ = r.List("Record-Route")
	slices.Reverse(d.routes)
	return &d
}

// cancel sends a CANCEL (RFC 3261 §9.1), to where the INVITE went.
func (s *Session) cancel() {
	s.cancelTo = false
	if s.calling == nil || s.calling.cl == nil {
		return
	}
	cl := s.calling.cl
	m := txn.CancelFor(cl.Request())
	if s.d.id.Request != nil {
		s.d.id.Request(m)
	}
	t := s.d.a.cfg.Timers
	_, err := s.d.a.layer.Send(m, cl.Dest(), t, txn.Callbacks{Response: func(*sip.Message) {}, Failed: func(error) {}})
	if err != nil {
		s.d.a.log.Info("CANCEL not sent", "call_id", s.d.callID, "err", err)
	}
	// §9.1 — with no final response 64*T1 later, the INVITE is given up.
	o := s.calling
	s.d.loop.After(64*t.T1, func() {
		cl.Destroy()
		o.done()
	})
}

// accepted is a 2xx to our INVITE. Each one is acknowledged, repeated ones too
// (RFC 3261 §13.2.2.4).
func (s *Session) accepted(r *sip.Message) {
	tag := tagOf(r.Get("To"))
	if m := s.acked[tag]; m != nil {
		s.d.sendACK(m)
		return
	}
	d := s.branch(r)
	if s.up || s.over { // another branch of a fork, or the CANCEL came too late
		s.acked[tag] = d.ack(s.callSeq, nil)
		d.send(d.newRequest("BYE"), func(*outgoing, *sip.Message) {})
		return
	}
	s.d.remote, s.d.target, s.d.routes = d.remote, d.target, d.routes
	s.calling = nil
	s.acked[tag] = s.d.ack(s.callSeq, nil)
	if !s.answered {
		s.answered = true
		if sdp := SDP(r); sdp == nil || !s.h.Answer(s, sdp) {
			s.hangup("no usable answer")
			return
		}
	}
	if s.over {
		return
	}
	s.up = true
	s.timerResponse(r)
	s.h.Established(s, r)
}
