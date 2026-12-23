package ua

import (
	"strings"
	"time"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
)

// Subscription is one subscriber to a state we have: from a SUBSCRIBE
// (RFC 6665 §4.2) or from a REFER (RFC 3515 §2.4.4).
type Subscription struct {
	d       *dialog
	event   string // Event value of our NOTIFYs
	o       SubscriptionOptions
	expires time.Time
	timer   *Timer
	busy    bool // a NOTIFY waits for its response
	hold    bool // Notify only keeps the state, for the last NOTIFY
	next    *notification
	over    bool
}

// SubscriptionOptions belong to an event package.
type SubscriptionOptions struct {
	// Expires is the longest a subscription lasts without a refresh, and what
	// it lasts when the subscriber names no time.
	Expires time.Duration
	// Refreshed is called for each SUBSCRIBE of the subscriber: it must send
	// the state with Notify.
	Refreshed func(s *Subscription)
	// Ended is called once, when the subscription is over.
	Ended func(s *Subscription, why string)
}

type notification struct {
	contentType string
	body        []byte
	reason      string // of a last one
}

// Subscriber is the subscriber's From value, with its tag.
func (s *Subscription) Subscriber() string { return s.d.remote }

// eventName is the package and its id, for comparing (RFC 6665 §8.2.1).
func eventName(v string) string {
	parts := strings.Split(v, ";")
	name := strings.ToLower(strings.TrimSpace(parts[0]))
	for _, p := range parts[1:] {
		if k, id, _ := strings.Cut(p, "="); strings.EqualFold(strings.TrimSpace(k), "id") {
			name += ";id=" + strings.TrimSpace(id)
		}
	}
	return name
}

// Event returns the event package a request names, in lower case.
func Event(m *sip.Message) string {
	name, _, _ := strings.Cut(eventName(m.Get("Event")), ";")
	return name
}

// Subscribe makes a subscription of a received SUBSCRIBE and answers it: a new
// one when the request has no To tag. The caller has checked the event package
// and the user. o.Refreshed is called at once.
func (a *Agent) Subscribe(loop *Loop, tx *txn.Server, id Identity, o SubscriptionOptions) (*Subscription, error) {
	d, err := a.answering(loop, tx, id)
	if err != nil {
		tx.Reply(400)
		return nil, err
	}
	d.register()
	return d.newSubscription(tx, o), nil
}

// OnSubscribe, set in a Session's handler, takes a SUBSCRIBE inside the call's
// dialog. It returns the options for the event, or a code to refuse with.
type OnSubscribe interface {
	Subscribe(s *Session, m *sip.Message) (o SubscriptionOptions, code int)
}

func (d *dialog) subscribe(tx *txn.Server) {
	name := eventName(tx.Req.Get("Event"))
	for _, s := range d.subs {
		if eventName(s.event) == name {
			s.refresh(tx)
			return
		}
	}
	if d.session != nil {
		if h, ok := d.session.h.(OnSubscribe); ok {
			o, code := h.Subscribe(d.session, tx.Req)
			if code != 0 {
				d.reply(tx, code)
				return
			}
			d.newSubscription(tx, o)
			return
		}
	}
	d.reply(tx, 489)
}

func (d *dialog) newSubscription(tx *txn.Server, o SubscriptionOptions) *Subscription {
	s := &Subscription{d: d, event: tx.Req.Get("Event"), o: o}
	d.subs = append(d.subs, s)
	if !s.refresh(tx) {
		s.close("bad SUBSCRIBE")
	}
	return s
}

// refresh is any SUBSCRIBE of the subscription, the first one included
// (§4.2.1.1, §4.2.1.4). It reports false for one that is not readable.
func (s *Subscription) refresh(tx *txn.Server) bool {
	left := s.o.Expires
	if v := tx.Req.Get("Expires"); v != "" {
		n, ok := number(v)
		if !ok && len(v) < 10 {
			s.d.reply(tx, 400)
			return false
		}
		if ok { // more than 2^31-1 is longer than we allow anyway
			left = min(left, time.Duration(n)*time.Second)
		}
	}
	r := s.d.response(tx, 200)
	s.d.contact(r)
	r.Set("Expires", itoa(uint32(left/time.Second)))
	s.d.respond(tx, r)
	s.expire(left)
	if left <= 0 {
		// The state once more, in the last NOTIFY (§4.2.1.4, §4.4.3).
		s.hold = true
		s.o.Refreshed(s)
		s.hold = false
		s.End("timeout")
		return true
	}
	s.o.Refreshed(s)
	return true
}

func (s *Subscription) expire(left time.Duration) {
	s.expires = time.Now().Add(left)
	s.timer.Stop()
	if left > 0 {
		s.timer = s.d.loop.After(left, func() { s.End("timeout") })
	}
}

// Notify sends the state. When a NOTIFY is still under way, this one follows
// it, and replaces another that was waiting: each carries the whole state.
func (s *Subscription) Notify(contentType string, body []byte) {
	n := notification{contentType: contentType, body: body}
	switch {
	case s.over:
	case s.hold:
		s.next = &n
	default:
		s.queue(n)
	}
}

// End ends the subscription with a last NOTIFY, with the state if one was
// waiting (§4.2.2).
func (s *Subscription) End(reason string) { s.EndWith(reason, "", nil) }

// EndWith is End with a last state.
func (s *Subscription) EndWith(reason, contentType string, body []byte) {
	if s.over {
		return
	}
	n := notification{contentType: contentType, body: body, reason: reason}
	if body == nil && s.next != nil {
		n.contentType, n.body = s.next.contentType, s.next.body
	}
	s.next = nil
	s.queue(n)
	s.close(reason)
}

func (s *Subscription) close(why string) {
	if s.over {
		return
	}
	s.over = true
	s.timer.Stop()
	for i, o := range s.d.subs {
		if o == s {
			s.d.subs = append(s.d.subs[:i:i], s.d.subs[i+1:]...)
			break
		}
	}
	s.d.release()
	if s.o.Ended != nil {
		s.o.Ended(s, why)
	}
}

func (s *Subscription) queue(n notification) {
	if s.busy {
		s.next = &n
		return
	}
	s.busy = true
	m := s.d.newRequest("NOTIFY")
	s.d.contact(m)
	m.Set("Event", s.event)
	if n.reason != "" {
		m.Set("Subscription-State", "terminated;reason="+n.reason)
	} else {
		m.Set("Subscription-State", "active;expires="+itoa(uint32(max(time.Until(s.expires).Round(time.Second), 0)/time.Second)))
	}
	setBody(m, n.contentType, n.body)
	s.d.send(m, func(_ *outgoing, r *sip.Message) {
		if r != nil && r.StatusCode < 200 {
			return
		}
		s.busy = false
		if r == nil || gone(r.StatusCode) {
			s.next = nil
			s.close("the NOTIFY failed")
			return
		}
		if next := s.next; next != nil {
			s.next = nil
			s.queue(*next)
		}
	})
}

// gone: §4.2.2 — these responses remove the subscription.
func gone(code int) bool {
	switch code {
	case 404, 405, 410, 416, 480, 481, 482, 483, 484, 485, 489, 501, 604:
		return true
	}
	return false
}

// Referral is a received REFER.
type Referral struct {
	Msg *sip.Message
	tx  *txn.Server
	d   *dialog
}

// Referral makes a referral of a REFER that comes outside a dialog.
func (a *Agent) Referral(loop *Loop, tx *txn.Server, id Identity) (*Referral, error) {
	d, err := a.answering(loop, tx, id)
	if err != nil {
		tx.Reply(400)
		return nil, err
	}
	return &Referral{Msg: tx.Req, tx: tx, d: d}, nil
}

// Reject refuses the REFER.
func (r *Referral) Reject(code int) { r.d.reply(r.tx, code) }

// Accept answers with 202 (RFC 3515 §2.4.2) and reports "100 Trying". The
// subscription tells the outcome with Report. expires bounds how long.
func (r *Referral) Accept(expires time.Duration) *Subscription {
	res := r.d.response(r.tx, 202)
	r.d.contact(res)
	r.d.respond(r.tx, res)
	r.d.register()
	n, _, _ := r.tx.Req.CSeq()
	// §2.4.6 — the id tells the REFERs of one dialog apart. It "MAY" be there
	// for the first one too.
	s := &Subscription{d: r.d, event: "refer;id=" + itoa(n)}
	s.o = SubscriptionOptions{Expires: expires, Refreshed: func(s *Subscription) { s.Report(100, "Trying") }}
	r.d.subs = append(r.d.subs, s)
	s.expire(expires)
	s.Report(100, "Trying")
	return s
}

// Report tells how the reference goes on (RFC 3515 §2.4.5). A final code ends
// the subscription with "noresource" (§2.4.7).
func (s *Subscription) Report(code int, reason string) {
	const sipfrag = "message/sipfrag;version=2.0"
	body := []byte("SIP/2.0 " + itoa(uint32(code)) + " " + reason + "\r\n")
	if code < 200 {
		s.Notify(sipfrag, body)
		return
	}
	s.EndWith("noresource", sipfrag, body)
}
