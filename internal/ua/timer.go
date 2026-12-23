package ua

import (
	"math/rand/v2"
	"time"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
)

// Session timers, RFC 4028. They end a call whose other side has gone without
// a BYE.

// timerRequest adds the header fields of a request that sets the timer (§7.1,
// §7.4). The other side chooses who refreshes.
func (s *Session) timerRequest(m *sip.Message) {
	want := uint32(s.d.a.cfg.SessionExpires / time.Second)
	m.Set("Session-Expires", itoa(max(want, s.minSE)))
	if s.minSE > 0 {
		m.Set("Min-SE", itoa(s.minSE))
	}
}

// sessionTimer is the UAS side (§9), for a 2xx to INVITE or UPDATE.
func (s *Session) sessionTimer(req, r *sip.Message) {
	s.peerAllowsUpdate = has(req, "Allow", "UPDATE")
	if v, err := sip.ParseMinSE(req.Get("Min-SE")); err == nil {
		s.minSE = max(s.minSE, v)
	}
	theirs := has(req, "Supported", "timer")
	se, err := sip.ParseSessionExpires(req.Get("Session-Expires"))
	switch {
	case err == nil && se.Seconds >= sip.MinSessionExpires:
	case theirs:
		se = sip.SessionExpires{Seconds: max(uint32(s.d.a.cfg.SessionExpires/time.Second), s.minSE)}
	default:
		s.setTimer(0, false)
		return
	}
	// Table 2. Where the choice is ours, the other side refreshes: its silence
	// is what the timer is for.
	who := se.Refresher
	if !theirs {
		who = "uas"
	} else if who == "" {
		who = "uac"
	}
	r.Set("Session-Expires", itoa(se.Seconds)+";refresher="+who)
	if theirs {
		r.Set("Require", "timer")
	}
	s.setTimer(se.Seconds, who == "uas")
}

// timerResponse is the UAC side (§7.2), for a 2xx we received.
func (s *Session) timerResponse(r *sip.Message) {
	if r.Get("Allow") != "" {
		s.peerAllowsUpdate = has(r, "Allow", "UPDATE")
	}
	se, err := sip.ParseSessionExpires(r.Get("Session-Expires"))
	if err != nil || se.Seconds == 0 {
		// The other side has no session timer: we refresh, for our own benefit.
		s.setTimer(max(uint32(s.d.a.cfg.SessionExpires/time.Second), s.minSE), true)
		return
	}
	s.setTimer(se.Seconds, se.Refresher != "uas")
}

// setTimer starts the timer again: the refresher refreshes after half of the
// interval, and the other side ends the call shortly before its end (§10).
func (s *Session) setTimer(seconds uint32, ours bool) {
	s.refresh.Stop()
	s.expiry.Stop()
	if seconds == 0 || s.over {
		return
	}
	all := time.Duration(seconds) * time.Second
	s.expiry = s.d.loop.After(all-min(32*time.Second, all/3), func() { s.hangup("the session expired") })
	if ours {
		s.refresh = s.d.loop.After(all/2, s.sendRefresh)
	}
}

// sendRefresh uses UPDATE when the other side has it, which needs no
// description (§7.4), else a re-INVITE.
func (s *Session) sendRefresh() {
	if s.over || s.calling != nil || s.okSeq != 0 {
		s.refresh = s.d.loop.After(s.glare(), s.sendRefresh)
		return
	}
	method := "INVITE"
	if s.peerAllowsUpdate {
		method = "UPDATE"
	}
	m := s.d.newRequest(method)
	seq := s.d.cseq
	s.d.contact(m)
	s.timerRequest(m)
	if se := m.Get("Session-Expires"); se != "" {
		m.Set("Session-Expires", se+";refresher=uac")
	}
	if method == "INVITE" {
		s.pending = true
		setBody(m, "application/sdp", s.sdp)
	}
	o := s.d.send(m, func(_ *outgoing, r *sip.Message) { s.refreshed(method, seq, r) })
	if method == "INVITE" {
		s.calling = o
	}
}

func (s *Session) refreshed(method string, seq uint32, r *sip.Message) {
	if r != nil && r.StatusCode < 200 {
		return
	}
	if r != nil && method == "INVITE" && r.StatusCode < 300 {
		s.d.ack(seq, nil)
	}
	s.calling, s.pending = nil, false
	if s.over {
		return
	}
	switch {
	case r == nil || r.StatusCode == 408 || r.StatusCode == 481:
		s.hangup("no answer to a session refresh") // §10
	case r.StatusCode < 300:
		if t := contactURI(r); t != "" {
			s.d.target = t
		}
		s.timerResponse(r)
		if method == "INVITE" {
			if sdp := SDP(r); sdp == nil || !s.h.Answer(s, sdp) {
				s.hangup("no usable answer")
			}
		}
	case r.StatusCode == 491:
		s.refresh = s.d.loop.After(s.glare(), s.sendRefresh)
	case r.StatusCode == 422:
		if v, err := sip.ParseMinSE(r.Get("Min-SE")); err == nil && v > s.minSE {
			s.minSE = v
			s.sendRefresh()
		}
	default:
		// Not repeated (§10): the call ends when the interval does.
		s.d.a.log.Info("session refresh refused", "code", r.StatusCode, "call_id", s.d.callID)
	}
}

// glare is the wait before trying again after a 491 (RFC 3261 §14.1).
func (s *Session) glare() time.Duration {
	ms := rand.IntN(201) * 10 // not the owner of the Call-ID: 0 to 2 s
	if s.acked != nil {       // the owner: 2.1 to 4 s
		ms = 2100 + rand.IntN(191)*10
	}
	return time.Duration(ms) * time.Millisecond
}

var _ Layer = (*txn.Layer)(nil)
