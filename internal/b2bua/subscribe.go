package b2bua

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"vectorcore-tas/internal/sip"
)

// Subscriptions: a SUBSCRIBE (RFC 6665) or REFER (RFC 3515 §2.4.4, an
// implicit subscription to the "refer" event) outside a dialog makes a
// subscription call. Its dialog is made by the 2xx, or by a NOTIFY that comes
// first (RFC 6665 §4.1.2.4); requests inside it (NOTIFY, refreshing SUBSCRIBE,
// more REFERs) are relayed as in any dialog. It ends with no BYE when its last
// subscription ends: a NOTIFY with Subscription-State "terminated", a NOTIFY
// that fails (RFC 6665 §4.2.2), or no refresh by the time it expires.
//
// SUBSCRIBE, NOTIFY and REFER inside an INVITE dialog are relayed too; they
// do not change when that call ends (RFC 5057: the dialog lasts while any
// usage does, and the INVITE usage ends with BYE).
//
// OPEN: RFC 6665 §4.1.2.4 — a forked SUBSCRIBE may get NOTIFYs from several
// notifiers, each a dialog; only the first is kept, later ones get 481 (as
// the RFC asks after Timer N).

// subscribe handles a SUBSCRIBE or REFER outside a dialog.
func (c *Call) subscribe() {
	c.sub = true
	c.usages = map[string]time.Time{}
	c.firstRequest()
}

// creating reports a method whose request outside a dialog makes one, so it
// and its 2xx carry a Contact (RFC 3261 §12.1, RFC 6665 §4.1.2.1, RFC 3515
// §2.4.4).
func creating(method string) bool {
	return method == "INVITE" || method == "SUBSCRIBE" || method == "REFER"
}

// targetRefresh reports a method that refreshes the remote target (RFC 3261
// §12.2, RFC 3311 §5.1, RFC 6665 §4.1.2.1 and §4.1.3).
func targetRefresh(method string) bool {
	return method == "INVITE" || method == "UPDATE" || method == "SUBSCRIBE" || method == "NOTIFY"
}

// grace is how long past its expiry a subscription is kept, and how long a
// REFER waits for its first NOTIFY: Timer N, 64*T1 (RFC 6665 §4.1.2.4).
func (c *Call) grace() time.Duration { return 64 * c.aSide.Timers.T1 }

// subAnswer is a 2xx to the first SUBSCRIBE or REFER: the dialog is
// confirmed (it may exist already, made by a NOTIFY).
func (c *Call) subAnswer(r *sip.Message) {
	p := c.pairFor(r)
	if p == nil {
		c.relayFinal(r) // no To tag: no dialog
		return
	}
	if t := remote(r); t != "" {
		p.b.target = t
	}
	if rr := routeSet(p.b.Side, r); len(rr) > 0 {
		p.b.routeSet = reversed(rr)
	}
	p.b.localSeq, _, _ = c.sentReq.CSeq()
	c.mu.Lock()
	c.confirmed, c.answered = p, time.Now()
	c.mu.Unlock()
	c.tried(r.StatusCode)
	c.final = true
	out := c.responseToA(p, r)
	c.e.h.Relay(c, r, out, p.a)
	c.tx.Respond(out)
	c.subscribed(c.tx.Req, r)
}

// notifyPair makes the dialog of a NOTIFY that came before the 2xx to our
// SUBSCRIBE or REFER (RFC 6665 §4.1.2.4): the notifier's From tag is the
// dialog's remote tag, its Contact the target, its Record-Route the route set
// (RFC 3261 §12.1.1, as a UAS). Only the first such dialog is made.
func (c *Call) notifyPair(s *Side, m *sip.Message) *pair {
	if !c.sub || m.Method != "NOTIFY" || s != c.d.Side || c.bLeg == nil || len(c.pairs) > 0 ||
		m.Get("Call-ID") != c.bLeg.CallID || tagOf(m.Get("To")) != c.bLeg.LocalTag {
		return nil
	}
	// pairFor reads a response: the notifier's tag is in the NOTIFY's From.
	as := m.Clone()
	as.Set("To", m.Get("From"))
	p := c.pairFor(as)
	if p == nil {
		return nil
	}
	// As a UAS the route set is the Record-Route in order (RFC 3261
	// §12.1.1), not reversed as pairFor does for a response.
	p.b.routeSet, _ = m.List("Record-Route")
	c.mu.Lock()
	c.confirmed = p
	c.mu.Unlock()
	return p
}

// eventKey names a subscription of a dialog by its Event header field: the
// package and "id" (RFC 6665 §4.4.1, §8.2.1). For "refer" the id is left
// out: the first NOTIFY of a REFER may carry it or not (RFC 3515 §2.4.6), and
// one REFER subscription per dialog is what is tracked.
func eventKey(v string) string {
	parts := strings.Split(v, ";")
	pkg := strings.ToLower(strings.TrimSpace(parts[0]))
	if pkg == "refer" {
		return pkg
	}
	id := ""
	for _, p := range parts[1:] {
		if k, val, _ := strings.Cut(strings.TrimSpace(p), "="); strings.EqualFold(k, "id") {
			id = val
		}
	}
	return pkg + ";" + id
}

// subscribed records a subscription after a 2xx to a SUBSCRIBE (its Expires,
// RFC 6665 §4.2.1.1) or a REFER (the first NOTIFY is due at once, RFC 3515
// §2.4.4).
func (c *Call) subscribed(req, r *sip.Message) {
	if !c.sub {
		return
	}
	key, until := "refer", time.Now()
	if req.Method == "SUBSCRIBE" {
		key = eventKey(req.Get("Event"))
		v := r.Get("Expires")
		if v == "" {
			v = req.Get("Expires")
		}
		if n, err := atoi(v); err == nil && n > 0 {
			until = until.Add(time.Duration(n) * time.Second)
		}
	}
	c.usages[key] = until
	c.armExpiry()
}

// notified applies a NOTIFY's outcome (RFC 6665 §4.1.3, §4.2.2): a 2xx with
// Subscription-State "active" or "pending" sets the expiry; "terminated", or
// a NOTIFY that failed, ends that subscription.
func (c *Call) notified(req *sip.Message, code int) {
	if !c.sub {
		return
	}
	key := eventKey(req.Get("Event"))
	state := strings.Split(req.Get("Subscription-State"), ";")
	value := strings.ToLower(strings.TrimSpace(state[0]))
	if code >= 300 || code == 0 || value == "terminated" {
		delete(c.usages, key)
		c.armExpiry()
		return
	}
	until := time.Now()
	for _, p := range state[1:] {
		if k, v, _ := strings.Cut(strings.TrimSpace(p), "="); strings.EqualFold(k, "expires") {
			if n, err := atoi(v); err == nil {
				until = until.Add(time.Duration(n) * time.Second)
			}
		}
	}
	c.usages[key] = until
	c.armExpiry()
}

// armExpiry ends the call when no subscription is left, else waits for the
// earliest to expire (plus grace).
func (c *Call) armExpiry() {
	if !c.sub || c.ended {
		return
	}
	if c.expT != nil {
		c.expT.Stop()
	}
	if len(c.usages) == 0 {
		if c.final {
			c.end("subscription ended")
		}
		return
	}
	var first time.Time
	for _, t := range c.usages {
		if first.IsZero() || t.Before(first) {
			first = t
		}
	}
	c.expT = c.after(time.Until(first)+c.grace(), func() {
		now := time.Now()
		for k, t := range c.usages {
			if !now.Before(t.Add(c.grace())) {
				delete(c.usages, k)
			}
		}
		c.armExpiry()
	})
}

// Dialog IDs across the B2BUA, for Replaces (RFC 3891) and Target-Dialog
// (RFC 4538): both name a dialog by Call-ID and tags as the recipient sees
// it. One that passes through us is seen with other IDs on each side, so
// they are translated when a request carrying one crosses (operator decision
// 2026-12-13). The legs' IDs never change once a pair exists.

type dialogKey struct{ side, callID, local, remote string }

type dialogRef struct {
	c         *Call
	dialogKey // the other leg's
}

// register records both legs of a pair. Called from the call's goroutine.
func (e *Engine) register(c *Call, p *pair) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.dialogs[dialogKey{p.a.Side.Name, p.a.CallID, p.a.LocalTag, p.a.RemoteTag}] = dialogRef{c, dialogKey{p.b.Side.Name, p.b.CallID, p.b.LocalTag, p.b.RemoteTag}}
	e.dialogs[dialogKey{p.b.Side.Name, p.b.CallID, p.b.LocalTag, p.b.RemoteTag}] = dialogRef{c, dialogKey{p.a.Side.Name, p.a.CallID, p.a.LocalTag, p.a.RemoteTag}}
}

// farSide maps a dialog as a UA on side s sees it to the IDs its far end
// knows. RFC 3891 §3, RFC 4538 §7 — both header fields give the tags as the
// recipient of the request has them: to-tag (local-tag) is the recipient's
// own. On the leg toward the sender we stand in for the recipient, so that
// tag is ours there, and on the other leg it is the far end's.
//
// A call may pass here more than once (the caller's and a forwarding user's
// charging), so this goes on until the far end is reached. It does nothing
// for IDs that are the far end's already.
func (e *Engine) farSide(s *Side, callID, to, from string) (id, t, f string, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	k := dialogKey{s.Name, callID, to, from}
	for range len(e.dialogs) {
		r, found := e.dialogs[k]
		if !found {
			break
		}
		k, ok = dialogKey{r.side, r.callID, r.remote, r.local}, true
	}
	return k.callID, k.local, k.remote, ok
}

// Translate is translateDialogs for a request made by another part of the
// program, which does not cross a call here.
func (e *Engine) Translate(s *Side, out *sip.Message) { e.translateDialogs(s, out) }

// translateDialogs rewrites, in a request about to leave toward the other
// side of s, the dialog IDs of a Replaces or Target-Dialog header field and
// of a Replaces header inside the Refer-To URI. IDs of a dialog that does
// not pass through us are left as they are.
func (e *Engine) translateDialogs(s *Side, out *sip.Message) {
	for _, h := range []struct{ name, a, b string }{{"Replaces", "to-tag", "from-tag"}, {"Target-Dialog", "local-tag", "remote-tag"}} {
		if v := out.Get(h.name); v != "" {
			if nv, ok := e.translateValue(s, v, h.a, h.b); ok {
				out.Set(h.name, nv)
			}
		}
	}
	v := out.Get("Refer-To")
	if v == "" {
		return
	}
	n, err := sip.ParseNameAddr(v)
	if err != nil {
		return
	}
	u, err := sip.ParseURI(n.URI)
	if err != nil || u.Headers == "" {
		return
	}
	parts := strings.Split(u.Headers, "&")
	changed := false
	for i, p := range parts {
		k, raw, _ := strings.Cut(p, "=")
		if !strings.EqualFold(k, "Replaces") {
			continue
		}
		val, err := url.PathUnescape(raw)
		if err != nil {
			continue
		}
		if nv, ok := e.translateValue(s, val, "to-tag", "from-tag"); ok {
			parts[i] = k + "=" + hEscape(nv)
			changed = true
		}
	}
	if !changed {
		return
	}
	u.Headers = strings.Join(parts, "&")
	n.URI = u.String()
	out.Set("Refer-To", n.String())
}

// translateValue rewrites a value of the form callid;a=tag;b=tag.
func (e *Engine) translateValue(s *Side, v, a, b string) (string, bool) {
	parts := strings.Split(v, ";")
	callID := strings.TrimSpace(parts[0])
	ia, ib := -1, -1
	var ta, tb string
	for i, p := range parts[1:] {
		k, val, _ := strings.Cut(strings.TrimSpace(p), "=")
		switch {
		case strings.EqualFold(k, a):
			ia, ta = i+1, val
		case strings.EqualFold(k, b):
			ib, tb = i+1, val
		}
	}
	if ia < 0 || ib < 0 {
		return "", false
	}
	id, na, nb, ok := e.farSide(s, callID, ta, tb)
	if !ok {
		return "", false
	}
	parts[0] = id
	parts[ia] = a + "=" + na
	parts[ib] = b + "=" + nb
	return strings.Join(parts, ";"), true
}

// hEscape escapes a URI header value (RFC 3261 §25.1: hvalue is
// hnv-unreserved, unreserved or escaped).
func hEscape(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		ch := v[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9',
			strings.IndexByte("-_.!~*'()[]/?:+$", ch) >= 0:
			b.WriteByte(ch)
		default:
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}
