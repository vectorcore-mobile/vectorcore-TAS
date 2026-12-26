package voicemail

import (
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
)

// notifier is the message waiting service (MWI, TS 24.606 §4.7.2.5; RFC 3842).
// Everything but active is used on its loop only.
type notifier struct {
	s      *Service
	loop   *ua.Loop
	active atomic.Int64
	subs   map[string][]*watcher // by identity (sip.UserKey)
}

// watcher is one phone's subscription.
type watcher struct {
	identity string // sip.UserKey
	account  string // as in the SUBSCRIBE
	sub      *ua.Subscription
	last     time.Time
	due      *ua.Timer
	over     bool // a fetch (Expires 0) is over at once
}

const (
	eventPackage = "message-summary"                    // RFC 3842 §3.1
	summaryType  = "application/simple-message-summary" // §5
	defaultTime  = time.Hour                            // §3.4
	leastBetween = time.Second                          // §3.11
)

func newNotifier(s *Service) *notifier {
	return &notifier{s: s, loop: ua.NewLoop(), subs: map[string][]*watcher{}}
}

// subscribe takes a SUBSCRIBE from outside a dialog.
func (n *notifier) subscribe(tx *txn.Server, refuse func(int, string)) {
	m := tx.Req
	if !n.s.set.MWI || ua.Event(m) != eventPackage {
		// RFC 6665 §4.2.1.3.
		n.s.Counters.Refused.Add(1)
		n.s.reply(tx, 489, func(r *sip.Message) {
			if n.s.set.MWI {
				r.Set("Allow-Events", eventPackage)
			}
		})
		return
	}
	// TS 24.606 §4.7.2.5: identity and authorization as in TS 24.229 §5.7.1.4
	// and §5.7.1.5. The phone subscribes at one of the user's own identities
	// (TS 24.606 §4.7.2.1).
	if !n.s.set.TrustAsserted && !n.s.fromSCSCF(tx) {
		refuse(403, "a subscription not from an S-CSCF (ims.s_cscf)")
		return
	}
	who := asserted(m)
	account, ok := sip.UserKey(m.RequestURI)
	if who == "" || !ok {
		refuse(403, "no asserted identity")
		return
	}
	b, code := n.s.find(who)
	if code != 0 {
		refuse(code, "no mailbox for "+who)
		return
	}
	if account != who && !slices.Contains(b.Identities, account) {
		refuse(403, "another user's mailbox")
		return
	}
	w := &watcher{identity: who, account: accountURI(m.RequestURI)}
	longest := n.s.set.MWIExpires
	if m.Get("Expires") == "" {
		longest = min(longest, defaultTime)
	}
	id := ua.Identity{Contact: "<sip:" + n.s.set.Addresses[0].User + "@" + n.s.set.Addr.String() + ">",
		Request: n.s.requests(m), Response: n.s.response}
	if !n.loop.Post(func() {
		sub, err := n.s.agent.Subscribe(n.loop, tx, id, ua.SubscriptionOptions{Expires: longest,
			Refreshed: func(s *ua.Subscription) { w.sub = s; n.tell(w) },
			Ended:     func(_ *ua.Subscription, why string) { n.ended(w, why) }})
		if err != nil || sub == nil || w.sub == nil || w.over {
			return
		}
		n.subs[w.identity] = append(n.subs[w.identity], w)
		n.active.Add(1)
		n.s.Counters.Subscribed.Add(1)
		n.s.log.Info("voicemail: phone subscribed to message waiting", "user", who, "call_id", m.Get("Call-ID"))
	}) {
		refuse(503, "stopping")
	}
}

// accountURI is the identity without parameters and header fields: a
// Message-Account has no angle brackets (RFC 3842 §3.5).
func accountURI(v string) string {
	u, err := sip.ParseURI(v)
	if err != nil || !u.IsSIP() {
		return v
	}
	return "sip:" + u.User + "@" + u.Host
}

func (n *notifier) ended(w *watcher, why string) {
	w.due.Stop()
	w.over = true
	list := n.subs[w.identity]
	i := slices.Index(list, w)
	if i < 0 {
		return
	}
	n.active.Add(-1)
	if list = slices.Delete(list, i, i+1); len(list) == 0 {
		delete(n.subs, w.identity)
	} else {
		n.subs[w.identity] = list
	}
	n.s.log.Debug("voicemail: message waiting subscription over", "user", w.identity, "why", why)
}

// tell sends the state. TS 24.606 §4.6; RFC 3842 §5.2.
func (n *notifier) tell(w *watcher) {
	fresh, old := n.s.store.Count(w.identity)
	waiting := "no"
	if fresh > 0 {
		waiting = "yes"
	}
	w.last = time.Now()
	w.sub.Notify(summaryType, fmt.Appendf(nil, "Messages-Waiting: %s\r\nMessage-Account: %s\r\nVoice-Message: %d/%d (0/0)\r\n",
		waiting, w.account, fresh, old))
}

// subscribed reports whether one of the identities has a subscribed phone.
func (n *notifier) subscribed(identities []string) bool {
	got := make(chan bool, 1)
	if !n.loop.Post(func() {
		got <- slices.ContainsFunc(identities, func(k string) bool { return len(n.subs[k]) > 0 })
	}) {
		return false
	}
	select {
	case v := <-got:
		return v
	case <-n.s.stop:
		return false
	}
}

// changed is called when a mailbox's messages changed.
func (n *notifier) changed(identities []string) {
	n.loop.Post(func() {
		for _, k := range identities {
			for _, w := range n.subs[k] {
				if w.due != nil {
					continue // it will tell the newest state
				}
				w.due = n.loop.After(max(leastBetween-time.Since(w.last), 0), func() {
					w.due = nil
					n.tell(w)
				})
			}
		}
	})
}

// close ends all subscriptions. The phones come back later: RFC 6665 §4.1.3,
// "probation" with retry-after.
func (n *notifier) close() {
	n.s.wg.Add(1)
	n.loop.Post(func() {
		for _, list := range n.subs {
			for _, w := range slices.Clone(list) {
				w.sub.End("probation;retry-after=60")
			}
		}
		n.loop.Idle(func() {
			n.loop.Stop()
			n.s.wg.Done()
		})
	})
}
