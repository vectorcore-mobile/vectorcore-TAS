package tas

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"vectorcore-tas/internal/multipart"
	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/sdp"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

// mmtel runs the MMTel module (TS 24.173): communication barring (TS 24.611,
// barring.go), communication waiting (TS 24.615, cw.go) and communication diversion (CDIV, TS 24.604 V17.0.0): the AS of the diverting user
// (§4.5.2.6) and of the diverted-to user (§4.5.2.7), both as a SIP proxy
// (TS 24.229 §5.7.4), which §4.5.2.6.0 allows "otherwise" than when the To
// header field must change.
//
// Not done in M2.1 (docs/plans/m2.md §4):
//   - OPEN: TS 24.604 §4.5.2.6.0 — the To header field change for a served
//     user who hides their identity (reveal-identity-to-target false, OIR)
//     needs a routeing B2BUA (TS 24.229 §5.7.5); planned with OIR (M2.3).
//   - Communication deflection (302 from the served user, §4.5.2.6.3 items 5
//     and 6) is not offered (not in GSMA IR.92 17.0 table 2.1): a 302 is passed
//     on.
//   - Announcements (§4.5.2.6.0 "may"), the indication to the diverting user
//     by MESSAGE (§4.5.2.6.5, subscription option notify-served-user) and the
//     retained-communication variant of CFNR (§4.5.2.6.3 item 3, network
//     provider option) are not done.
//   - Calls to an unregistered user come with P-Served-User regstate=unreg
//     (vectorcore-IMS 5b3975d runs the TERMINATING_UNREGISTERED filters): CFNL
//     only, never CFNRc (simservs: not-reachable is false for them).
func (t *TAS) mmtel(req *proxy.Request, set *Settings) proxy.Decision {
	m := req.Msg
	if m.Method == "ACK" || m.Method == "CANCEL" || inDialog(m) {
		return t.forward(m, set)
	}
	orig, icid := requestIOI(m, set.IOI)
	served, sescase := servedUser(m)
	if m.Method == "INVITE" && sescase == "orig" {
		// The served user's own call: outgoing barring (TS 24.611
		// §4.5.2.4.1). A diverted call comes with orig-cdiv instead of a
		// sescase (RFC 8498 §6) and is passed on below: divert has applied the
		// barring already.
		return t.outgoing(m, set, served, orig, icid)
	}
	if m.Method != "INVITE" || sescase != "term" {
		// CDIV acts on the initial INVITE to the served user (TS 24.604
		// §4.5.2.6.1: "When receiving an initial INVITE request").
		return responseIOI(t.forward(m, set), orig, icid, set.IOI)
	}
	c := &divCall{t: t, set: set, ms: set.MMTel, served: served, origIOI: orig, icid: icid,
		log: t.log.With("call_id", m.Get("Call-ID"))}
	c.servedKey, _ = store.Key(served)
	var u userSettings
	c.cd, u = t.effectiveCDIV(served, set.MMTel, c.log)
	c.maxDiversions, c.noReplyDefault = u.limits(set.MMTel)
	c.ocb = u.ocb
	c.cwNotify = set.MMTel.CWNotifyCaller
	if u.cwNotify != nil {
		c.cwNotify = *u.cwNotify
	}
	c.info = callInfo(m)
	c.supports199 = supports(m, "199")
	c.orig = m.Clone()
	rr, _ := m.List("Record-Route")
	c.rrCount = len(rr)
	c.hist, _ = m.List("History-Info")

	if d, barred := c.barIncoming(m, u.icb); barred {
		return d
	}
	if psapCallback(m) {
		// TS 24.604 §4.5.2.6.0 — "The AS shall based on local policy on how to
		// handle PSAP callbacks suppress diversion when the received initial
		// INVITE request towards the served user is identified as a PSAP
		// callback", here by the RFC 7090 indicator.
		c.log.Info("cdiv: PSAP callback; no diversion")
		c.cd = nil
	}
	if r := c.cd.Select(c.info); r != nil && r.Forward != nil && r.Forward.Target != "" {
		cause := causeOf(simservs.Setup, c.info.Unregistered, r)
		// The proxy sends m itself: it is changed in place (divert changes
		// nothing when it fails).
		_, reject, ok := c.divert(m, r, cause, "")
		if reject != 0 {
			return c.decision(nil, reject)
		}
		if ok {
			c.pending181 = r
		}
	}
	return c.decision(m, 0)
}

// userSettings is what the HSS holds for a user's CDIV.
type userSettings struct {
	own      *simservs.CDIV    // the user's own settings; nil when none or unreadable
	operator simservs.Operator // the operator part (TS 29.364 §7.2.8.2)
	allowed  bool              // CDIV authorized (decision 1a)
	found    bool              // the HSS has the user's MMTEL data
	// icb, ocb: the user's barring, nil when none or not authorized
	// (barringSettings).
	icb, ocb *simservs.Barring
	// cwNotify: callers are told their call is waiting (TS 24.615 §4.3.1);
	// nil: the HSS does not say.
	cwNotify *bool
}

// limits are the diversion limit and the default no reply timer for the user
// (decision 1b): the operator's per-user values in the HSS, else
// mmtel.cdiv. The user's own NoReplyTimer still comes first (startNoReply).
func (u userSettings) limits(ms *MMTelSettings) (int, time.Duration) {
	max, nr := ms.CDIV.MaxDiversions, ms.CDIV.NoReplyTimer
	if v := u.operator.MaxDiversions; v >= cdiv.MinDiversions && v <= cdiv.MaxDiversions {
		max = v
	}
	// OPEN: TS 29.364 §7.2.8.2.2 allows communication-forwarding-on-no-reply-timer
	// 0; what 0 means is not said. It is taken as "not set".
	if v := u.operator.NoReplyTimer; v > 0 {
		nr = time.Duration(v) * time.Second
	}
	return max, nr
}

// cdivOf reads a user's CDIV settings from the HSS (roles/tas/store). With
// no data, unreadable data, or the HSS out of reach, the user is taken as
// having no settings of their own (decision 2: calls go on, with the
// operator's defaults); the reason is logged.
func (t *TAS) cdivOf(user string, ms *MMTelSettings, log *slog.Logger) userSettings {
	absent := userSettings{allowed: t.store.AuthorizeAbsent()}
	if user == "" {
		return absent
	}
	ctx, cancel := context.WithTimeout(context.Background(), ms.Sh.CallTimeout)
	defer cancel()
	d, err := t.store.Get(ctx, user)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return absent
	case errors.Is(err, store.ErrUnavailable):
		t.Counters.HSSUnavailable.Add(1)
		log.Warn("cdiv: the HSS cannot be reached; handled as no settings", "user", user, "err", err)
		return absent
	case err != nil:
		log.Warn("cdiv: settings not read; handled as no settings", "user", user, "err", err)
		return absent
	}
	u := userSettings{operator: d.Operator, found: true, allowed: absent.allowed}
	if d.Operator.Present {
		u.allowed = d.Operator.Authorized
	}
	u.icb, u.ocb = t.barringSettings(d, user, log)
	u.cwNotify = d.CWNotifyCaller
	if d.XML == nil {
		return u
	}
	if u.own, err = simservs.ParseCDIV(d.XML); err != nil {
		log.Warn("cdiv: settings not readable", "user", user, "err", err)
		u.own = nil
	}
	return u
}

// effectiveCDIV is a user's CDIV settings with the operator's voicemail
// defaults added (simservs.WithDefaults; docs/plans/m2-voicemail.md T2): the
// user's own rules first, then voicemail for each default condition they have
// no rule for. Settings that cannot be read count as none, so such a user gets
// the defaults (cdivOf logs why). A user the operator has not authorized gets
// nothing (TS 29.364 §7.2.8.2.1).
func (t *TAS) effectiveCDIV(user string, ms *MMTelSettings, log *slog.Logger) (*simservs.CDIV, userSettings) {
	u := t.cdivOf(user, ms, log)
	if !u.allowed {
		log.Info("cdiv: not authorized for this user", "user", user)
		return nil, u
	}
	if user == "" {
		return u.own, u
	}
	return u.own.WithDefaults(ms.Voicemail.URI, ms.Voicemail.Defaults), u
}

// divCall is the state of one initial INVITE in the MMTel module: everything
// about the request lives here (CLAUDE.md §7).
type divCall struct {
	t                    *TAS
	set                  *Settings
	ms                   *MMTelSettings
	log                  *slog.Logger
	served, servedKey    string
	cd                   *simservs.CDIV
	ocb                  *simservs.Barring // the served user's outgoing barring, for the target
	maxDiversions        int               // the user's limit (decision 1b)
	noReplyDefault       time.Duration     // the user's default no reply timer (decision 1b)
	cwNotify             bool              // the caller is told that the call is waiting (cw.go)
	info                 simservs.Call
	orig                 *sip.Message // as Route left it, before any diversion
	origIOI, icid        string
	rrCount              int // Record-Route entries in what we send
	supports199          bool
	pending181           *simservs.Rule // a diversion at setup, notified once Control comes
	hist                 []string       // History-Info of the request now being tried
	rejectCode           int
	sentWarning, sent199 bool
	mu                   sync.Mutex
	ctl                  proxy.Control
	diverted, noAnswer   bool
	ended                bool
	timer                *time.Timer
	servedTag            string // To tag of the served user's early dialog
	byeOnce              map[string]bool
	afterNoReply         bool // diverted by the no reply timer
}

// decision makes the proxy decision for msg (nil: reject with code).
func (c *divCall) decision(msg *sip.Message, code int) proxy.Decision {
	var d proxy.Decision
	if msg == nil {
		why := "too many diversions"
		if code == codeBarred {
			why = "forwarding target barred (outgoing communication barring)"
		}
		d = proxy.Decision{Reject: code, Why: why}
	} else {
		d = c.t.forward(msg, c.set)
	}
	d.OnResponse = c.onResponse
	d.Recover = c.recover
	d.Abandoned = c.abandoned
	d.Control = c.control
	d.OnDone = c.end
	return responseIOI(d, c.origIOI, c.icid, c.set.IOI)
}

// control receives the proxy's Control, and sends the 181 of a diversion
// made at setup.
func (c *divCall) control(ctl proxy.Control) {
	c.mu.Lock()
	c.ctl = ctl
	r := c.pending181
	c.pending181 = nil
	c.mu.Unlock()
	if r != nil {
		c.notify(r)
	}
}

// end is the cleanup, however the request ended.
func (c *divCall) end() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ended = true
	if c.timer != nil {
		c.timer.Stop()
	}
}

// onResponse sees every response passed back to the S-CSCF.
func (c *divCall) onResponse(r *sip.Message, local bool) {
	code := r.StatusCode
	c.mu.Lock()
	if local && code == c.rejectCode && !c.sentWarning {
		// §4.5.2.6.1 — "include in the response a Warning header field
		// indicating that the communication is released due to the extension
		// of diversion hops (e.g. "Too many diversions appeared")"; RFC 3261
		// §20.43: code 399 (miscellaneous), our host name as warn-agent.
		c.sentWarning = true
		r.Set("Warning", `399 `+c.warnAgent()+` "Too many diversions appeared"`)
	}
	start := !local && !c.diverted && code == 180 && c.timer == nil && !c.ended
	if !local && !c.diverted && code > 100 && code < 200 {
		if to, err := sip.ParseNameAddr(r.Get("To")); err == nil && to.Tag() != "" && c.servedTag == "" {
			c.servedTag = to.Tag()
		}
	}
	early := !local && c.diverted && c.afterNoReply && code > 100 && code < 200 &&
		r.Get("P-Early-Media") == "" && !c.sent199 && c.servedTag != ""
	if early {
		c.sent199 = true
	}
	hist := c.hist
	ctl, tag := c.ctl, c.servedTag
	fromServed := !local && !c.diverted
	c.mu.Unlock()

	if fromServed && code == 180 {
		c.callWaiting(r)
	}

	// TS 24.604 §4.5.2.7 — the AS of the diverted-to user: "If a 180
	// (Ringing), 181 (Call Is Being Forwarded) or 200 (OK) response does not
	// contain a History-Info header field, the AS shall include the stored
	// History-Info header field." Applied when the request carries a
	// diversion. OPEN: the TIR part of the same paragraph waits for M2.3.
	if !local && (code == 180 || code == 181 || code == 200) && r.Count("History-Info") == 0 && cdiv.Count(hist) > 0 {
		r.SetList("History-Info", hist)
	}
	if start && c.cd.Waits(simservs.NoAnswer) {
		c.startNoReply()
	}
	if early {
		c.earlyDialogEnded(ctl, tag)
	}
}

// earlyDialogEnded is §4.5.2.6.3 item 2: "If the diverting AS receives a SIP
// 18x response from the diverted-to user and the SIP 18x response does not
// contain a P-Early-Media header field, the diverting AS shall: a) ... include
// a P-Early-Media header field with value "inactive"; or b) send a SIP 199
// (Early Dialog Terminated) response towards calling party on the existing
// early dialog". As a proxy the AS sends nothing else on that dialog, so a) is
// not possible; b) "can only be sent if the calling party has indicated
// support of it" (NOTE; RFC 6228 §8).
func (c *divCall) earlyDialogEnded(ctl proxy.Control, tag string) {
	if !c.supports199 || ctl.Respond == nil {
		// OPEN: TS 24.604 §4.5.2.6.3 item 2 gives no procedure for a proxy AS
		// whose caller does not support 199.
		c.log.Info("cdiv: caller does not support 199; earlier early dialog not ended")
		return
	}
	ctl.Respond(199, tag, func(m *sip.Message) {
		m.Reason = "Early Dialog Terminated" // RFC 6228 §4
		// RFC 6228 §8: a Reason with the response that ended the dialog;
		// here the CANCEL's cause.
		m.Set("Reason", `SIP;cause=408`)
	})
}

// startNoReply starts the no reply timer (§4.5.2.6.3 item 2: "After receiving
// the first 180 (Ringing) response the no reply timer ... shall be started.
// If forking is provided by the S-CSCF a further received 180 (Ringing)
// response does not refresh the timer.").
func (c *divCall) startNoReply() {
	d := c.noReplyDefault // §4.8.1: the service provider's default (per user, decision 1b)
	if c.cd.NoReplyTimer != 0 {
		d = time.Duration(c.cd.NoReplyTimer) * time.Second // the user's value
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil || c.ended || c.diverted {
		return
	}
	c.timer = time.AfterFunc(d, c.noReply)
	c.log.Info("cdiv: ringing; no-reply timer started", "user", c.servedKey, "seconds", d.Seconds())
}

// noReply is the no reply timer firing: "The dialog(s) to the diverting user
// shall be terminated e.g. by sending a CANCEL request ... including a Reason
// header field ... with the protocol set to "SIP" and the cause set to "408""
// (§4.5.2.6.3 item 2); then Recover diverts.
func (c *divCall) noReply() {
	r := c.cd.Select(simservs.Call{Event: simservs.NoAnswer, Unregistered: c.info.Unregistered,
		Media: c.info.Media, Anonymous: c.info.Anonymous})
	if r == nil || r.Forward == nil || r.Forward.Target == "" {
		return // nothing to divert to: the served user keeps ringing
	}
	c.mu.Lock()
	if c.ended || c.diverted {
		c.mu.Unlock()
		return
	}
	c.noAnswer = true
	ctl := c.ctl
	c.mu.Unlock()
	if ctl.GiveUp == nil || !ctl.GiveUp("SIP;cause=408") {
		c.mu.Lock()
		c.noAnswer = false
		c.mu.Unlock()
	}
}

// recover is asked when the served user's branch fails, or is given up by the
// no reply timer. It decides whether a CDIV rule diverts the call.
func (c *divCall) recover(last *sip.Message, heard bool) (*sip.Message, proxy.Decision, bool) {
	c.mu.Lock()
	if c.diverted {
		c.mu.Unlock()
		return nil, proxy.Decision{}, false
	}
	noAnswer := c.noAnswer
	c.mu.Unlock()
	code := 0
	if last != nil {
		code = last.StatusCode
	}
	var event simservs.Event
	var reason string
	switch {
	case noAnswer:
		event = simservs.NoAnswer
	case code == 486:
		// §4.9.1.3 busy: "Receipt of a SIP 486 (Busy Here) response is a busy
		// indication"; §4.5.2.6.3 item 4 (user determined user busy).
		event = simservs.Busy
	case code == 480 && q850Cause(last) == "19":
		// §4.5.2.6.6: a 480 with Reason Q.850 cause 19 "is used as a no reply
		// indication (for CFNR)"; §4.9.1.3 no-answer: "or when a no answer
		// indication is received".
		// OPEN: §4.5.2.6.3 item 2 says only that this 480 does not "refresh"
		// the no reply timer; diverting at once is taken from §4.9.1.3.
		event = simservs.NoAnswer
	case !heard && (last == nil || code == 408 || code == 500 || code == 503):
		// §4.5.2.6.6 — 408, 503, 500 "and no provisional response, different
		// than a 100 (Trying) response, has been received"; no response at
		// all (a timeout) is taken as the same outage (§4.9.1.3
		// not-reachable: "a signalling channel outage").
		event = simservs.NotReachable
	default:
		return nil, proxy.Decision{}, false
	}
	if last != nil {
		// §4.5.2.6.2.2 b) 1) — "If the diversion is based on a SIP response
		// from the served user, a Reason header in escaped form shall be
		// included in accordance with IETF RFC 7044".
		// OPEN: a 503 from the served user reaches Recover as the 500 the
		// proxy core makes of it (RFC 3261 §16.7 item 6), so the Reason then
		// says 500, not 503.
		reason = "SIP;cause=" + strconv.Itoa(code)
	}
	call := c.info
	call.Event = event
	r := c.cd.Select(call)
	if r == nil || r.Forward == nil || r.Forward.Target == "" {
		return nil, proxy.Decision{}, false
	}
	msg, reject, ok := c.divert(c.orig.Clone(), r, causeOf(event, call.Unregistered, r), reason)
	if reject != 0 {
		return c.orig.Clone(), c.decision(nil, reject), true
	}
	if !ok {
		return nil, proxy.Decision{}, false
	}
	c.mu.Lock()
	c.afterNoReply = noAnswer
	c.mu.Unlock()
	c.notify(r)
	return msg, c.decision(msg, 0), true
}

// divert changes msg into the diverted request (§4.5.2.6.1, §4.5.2.6.2). It
// returns a code to answer with when the diversion limit is reached or the
// served user's outgoing barring bars the target, or false when the diversion cannot be made (the call then goes on undiverted).
func (c *divCall) divert(msg *sip.Message, r *simservs.Rule, cause, reason string) (*sip.Message, int, bool) {
	hist, _ := msg.List("History-Info")
	sipTarget, err := divertTarget(c.set, r.Forward.Target, c.served, cause)
	over := cdiv.Count(hist) >= c.maxDiversions
	if over && err == nil && c.ms.Voicemail.OverLimit && c.ms.Voicemail.Is(sipTarget) {
		// §4.5.2.6.1 — "if the diverted-to destination is known to be a
		// non-retargeting destination (e.g. Voicemail), then it is based on
		// operator policy to allow the communication diversion to be executed"
		// (mmtel.voicemail.over_limit: allow).
		c.log.Info("cdiv: diversion limit reached; allowed to voicemail", "diversions", cdiv.Count(hist), "rule", r.ID)
		over = false
	}
	if over {
		// §4.5.2.6.1 — "AS behaviour when the maximum number of diversions
		// for a communication is reached" set to "Reject the communication"
		// (operator decision 2026-12-11): 486 for forwarding busy, 480 for the
		// others.
		code := 480
		if cause == cdiv.CauseCFB {
			code = 486
		}
		c.mu.Lock()
		c.rejectCode = code
		c.mu.Unlock()
		c.t.Counters.DivertRefused.Add(1)
		c.log.Info("cdiv: diversion limit reached", "diversions", len(hist), "rule", r.ID, "code", code)
		return nil, code, false
	}
	if err == nil {
		// RFC 4458 §2.1 — the mailbox in the target parameter, for voicemail
		// systems that read it there (mmtel.voicemail.target).
		sipTarget, err = c.ms.Voicemail.WithTarget(sipTarget, c.servedKey)
	}
	if err != nil {
		c.log.Warn("cdiv: target not usable; not diverted", "rule", r.ID, "err", err)
		return nil, 0, false
	}
	if rule, barred := c.ms.targetBarred(c.ocb, offeredMedia(msg), sipTarget); barred {
		c.t.Counters.OCBRejected.Add(1)
		c.log.Info("barring: forwarding target barred", "user", c.servedKey, "rule", rule, "cdiv_rule", r.ID,
			"to", sipTarget, "code", codeBarred)
		return nil, codeBarred, false
	}
	fw := r.Forward
	edit := func(u string) string { return c.servedEntry(u, reason, fw.RevealIdentityToTarget) }
	if !divertHistory(msg, c.servedKey, sipTarget, edit) {
		c.log.Warn("cdiv: received History-Info unreadable; no entries added")
	}
	msg.RequestURI = sipTarget
	if fw.RevealIdentityToTarget != simservs.RevealTrue {
		c.log.Warn("cdiv: reveal-identity-to-target is off but the To header field is not changed (needs a B2BUA, M2.3)",
			"rule", r.ID)
	}
	list, _ := msg.List("History-Info")
	c.mu.Lock()
	c.diverted = true
	c.hist = list
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
	c.t.Counters.Diverted.Add(1)
	c.log.Info("cdiv: diverted", "user", c.servedKey, "rule", r.ID, "operator_default", r.Default, "cause", cause,
		"to", sipTarget)
	return msg, 0, true
}

// servedEntry is the hi-targeted-to-uri of the served user in the diverted
// request (§4.5.2.6.2.2 b) 1), §4.5.2.6.2.3 b) 1)).
func (c *divCall) servedEntry(u, reason string, reveal simservs.Reveal) string {
	if reveal == simservs.RevealNotGRUU && hasParam(u, "gr") {
		// "if the first entry contains the "gr" parameter and the subscription
		// option ... is set to "not-reveal-as-GRUU", then the AS shall ...
		// replace the first entry with the public user identity of the served
		// user."
		u = c.served
	}
	privacy := reveal == simservs.RevealFalse && !cdiv.HasHeader(u, "Privacy", "history")
	if reason == "" && !privacy {
		return u
	}
	// "When a Reason header field or a Privacy header field needs to be
	// included in the hi-targeted-to-uri, the hi-targeted-to-uri shall be a
	// SIP URI."
	s, err := cdiv.ToSIP(u, c.ms.HomeDomain)
	if err != nil {
		return u
	}
	if privacy {
		// "The AS shall include the privacy header "history" within the
		// hi-targeted-to-uri in the escaped form, if ... the served user has
		// the subscription option "Served user allows the presentation of
		// his/her URI to diverted-to user" set to "no"."
		// OPEN: the other condition, "the served user wishes privacy (e.g.
		// the served user is subscribed to the OIR Service)", waits for M2.3.
		s, _ = cdiv.WithHeader(s, "Privacy", "history")
	}
	if reason != "" {
		s, _ = cdiv.WithHeader(s, "Reason", reason)
	}
	return s
}

// notify is §4.5.2.6.4: "When Communication Diversion occurs and if served
// user has the subscription option "Originating user receives notification
// that his communication has been diverted (forwarded or deflected)." set to
// "yes" then a 181 (Call Is Being Forwarded) response shall be sent towards
// the originating user." (default yes: §4.9.2 notify-caller default true;
// operator decision 2026-12-11.)
func (c *divCall) notify(r *simservs.Rule) {
	if !r.Forward.NotifyCaller {
		return
	}
	c.mu.Lock()
	ctl, hist := c.ctl, slices.Clone(c.hist)
	if ctl.Respond == nil {
		c.pending181 = r // at setup: sent when Control comes
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	fw := r.Forward
	ctl.Respond(181, "", func(m *sip.Message) {
		// a) "The P-Asserted-Identity includes the URI of the diverting user."
		m.Set("P-Asserted-Identity", "<"+c.served+">")
		// b) Privacy "id" when "Served user allows the presentation of his/her
		// URI to originating user in diversion notification" is "no".
		// OPEN: or "the served user wishes privacy (e.g. ... TIR)": M2.3.
		if fw.RevealServedUserIdentityToCaller == simservs.RevealFalse {
			m.Set("Privacy", "id")
		}
		// c) the History-Info entries of the diversion.
		if len(hist) > 0 {
			m.SetList("History-Info", c.notifyHistory(hist, fw))
		}
	})
}

// notifyHistory is §4.5.2.6.4 c): the request's entries, with privacy for the
// caller applied to the served user's entry and the diverted-to entry.
func (c *divCall) notifyHistory(hist []string, fw *simservs.ForwardTo) []string {
	out := slices.Clone(hist)
	last, err := sip.ParseNameAddr(out[len(out)-1])
	if err != nil {
		return out
	}
	mp, _ := last.Params.Get("mp")
	for i, e := range out {
		n, err := sip.ParseNameAddr(e)
		if err != nil {
			continue
		}
		idx, _ := n.Params.Get("index")
		switch {
		case idx == mp && fw.RevealServedUserIdentityToCaller == simservs.RevealFalse:
			// 2) "the privacy header with value "history" shall be escaped
			// within the hi-targeted-to-uri, if ... "Served user allows the
			// presentation of his/her URI to originating user in diversion
			// notification." set to "no"."
			if !cdiv.HasHeader(n.URI, "Privacy", "history") {
				if s, err := cdiv.ToSIP(n.URI, c.ms.HomeDomain); err == nil {
					n.URI, _ = cdiv.WithHeader(s, "Privacy", "history")
				}
			}
			out[i] = n.String()
		case i == len(out)-1 && fw.RevealIdentityToCaller == simservs.RevealFalse:
			// 3) 2) "the privacy header with value "history" shall be escaped
			// within the hi-targeted-to-uri or the hi-targeted-to-uri shall be
			// set to an anonymous value."
			// OPEN: §4.5.2.6.4 c) 3) 2) is written without a condition; it is
			// applied only when "Served user allows the presentation of
			// diverted to URI to originating user in diversion notification"
			// (reveal-identity-to-caller) is "no", whose default is "yes"
			// (table 4.3.1.1).
			n.URI, _ = cdiv.WithHeader(n.URI, "Privacy", "history")
			out[i] = n.String()
		}
	}
	return out
}

func (c *divCall) warnAgent() string { return c.set.warnAgent() }

// warnAgent is our name in a Warning header field (RFC 3261 §20.43).
func (set *Settings) warnAgent() string {
	if len(set.Names) > 0 {
		return set.Names[0]
	}
	return set.Addr.String()
}

// abandoned ends a dialog with the served user whose 2xx crossed the CANCEL of
// the no reply timer: "the dialog(s) to the diverting user shall be terminated
// e.g. by sending a CANCEL request or BYE request" (§4.5.2.6.3 item 2). RFC 3261
// §13.2.2.4: every 2xx is acknowledged; then BYE (§15), once per dialog.
//
// The route set is the Record-Route entries added after the TAS forwarded the
// request (those before them in the response), in reverse order (RFC 3261
// §12.1.2), and the remote target is the Contact.
func (c *divCall) abandoned(r *sip.Message) {
	if c.t.layer == nil {
		return
	}
	n, _, err := r.CSeq()
	contact, err2 := sip.ParseNameAddr(r.Get("Contact"))
	to, err3 := sip.ParseNameAddr(r.Get("To"))
	if err != nil || err2 != nil || err3 != nil {
		return
	}
	rr, _ := r.List("Record-Route")
	var routes []string
	if k := len(rr) - c.rrCount; k > 0 {
		for i := k - 1; i >= 0; i-- {
			routes = append(routes, rr[i])
		}
	}
	bye := &sip.Message{Method: "BYE", RequestURI: contact.URI}
	bye.Add("Max-Forwards", "70") // RFC 3261 §8.1.1.6
	bye.Add("From", r.Get("From"))
	bye.Add("To", r.Get("To"))
	bye.Add("Call-ID", r.Get("Call-ID"))
	bye.Add("CSeq", strconv.FormatUint(uint64(n)+1, 10)+" BYE")
	if len(routes) > 0 {
		// OPEN: RFC 3261 §12.2.1.1 — a strict router first in the route set is
		// not handled; IMS elements are loose routers (TS 24.229 §5.4.1.2 etc).
		bye.SetList("Route", routes)
	}
	bye.Add("Content-Length", "0")
	hops, code, why := c.t.nextHops(bye, c.set)
	if code != 0 {
		c.log.Warn("cdiv: dialog of a late 2xx not ended", "why", why)
		return
	}
	ack := bye.Clone()
	ack.Method = "ACK"
	ack.Set("CSeq", strconv.FormatUint(uint64(n), 10)+" ACK")
	ack.Prepend("Via", c.t.layer.Via(hops[0].Dest, sip.NewBranch()).String())
	c.t.wire.Send(hops[0].Dest, ack.Bytes(), func(err error) { c.log.Warn("cdiv: ACK not sent", "err", err) })

	c.mu.Lock()
	if c.byeOnce == nil {
		c.byeOnce = map[string]bool{}
	}
	again := c.byeOnce[to.Tag()]
	c.byeOnce[to.Tag()] = true
	c.mu.Unlock()
	if again {
		return
	}
	bye.Add("Reason", "SIP;cause=408") // §4.5.2.6.3 item 2
	bye.Prepend("Via", c.t.layer.Via(hops[0].Dest, sip.NewBranch()).String())
	if _, err := c.t.layer.Send(bye, hops[0].Dest, c.set.Timers,
		txn.Callbacks{Response: func(*sip.Message) {}, Failed: func(error) {}}); err != nil {
		c.log.Warn("cdiv: BYE not sent", "err", err)
	}
}

// callInfo is what CDIV conditions are evaluated against at setup.
// causeOf is the diversion cause for a rule chosen at an event (TS 24.604
// §4.5.2.6.2.2 a) 1), table 4.5.2.6.2.2-1).
func causeOf(e simservs.Event, unregistered bool, r *simservs.Rule) string {
	switch e {
	case simservs.Busy:
		return cdiv.CauseCFB
	case simservs.NoAnswer:
		return cdiv.CauseCFNR
	case simservs.NotReachable:
		return cdiv.CauseCFNRc
	}
	if unregistered && r.HasCondition("not-registered") {
		return cdiv.CauseCFNL
	}
	return cdiv.CauseCFU
}

// divertTarget is the Request-URI of the diverted request: the rule's target,
// translated, as a SIP URI with the cause (TS 24.604 §4.5.2.6.2.2 a) 1)).
func divertTarget(set *Settings, target, served, cause string) (string, error) {
	if n := set.Numbering; n != nil {
		// A target in non-international format (TS 24.604 §4.9.1.4 allows one,
		// with phone-context) is translated as the local numbering AS would on
		// the originating side (TS 24.229 §5.7.1.7, TS 23.228 §4.2.2), with the
		// served user as the one whose area applies. The S-CSCF may run the
		// forwarding user's ORIGINATING_CDIV filters on the diverted request
		// (TS 24.229 §5.4.3.3 step 3 b)), but the numbering module serves only
		// sescase=orig (TS 23.228 §4.2.2 item 2), so the translation is made here.
		if res := n.Translate(target, served); res.URI != "" {
			target = res.URI
		}
	}
	u, err := cdiv.ToSIP(target, set.MMTel.HomeDomain)
	if err != nil {
		return "", err
	}
	return cdiv.WithCause(u, cause)
}

// Trial is what TryCDIV found.
type Trial struct {
	Found        bool   // the user has readable settings
	Active       bool   // the service is on
	Rule         string // the rule that applies; "" for none
	Default      bool   // Rule is an operator default (mmtel.voicemail.defaults), not the user's own
	Target       string // its target as stored
	RequestURI   string // the diverted request's Request-URI
	Cause        string
	NoReplyTimer int    // seconds the TAS waits before CFNR; 0 when it does not wait
	Note         string // why nothing is diverted, or a problem with the target
}

// TryCDIV says what the call forwarding module would do for a terminating
// call to user at the given moment, without a call: for testing settings.
// It uses the same rule selection, cause and target as a real call.
func (t *TAS) TryCDIV(user string, call simservs.Call) (Trial, error) {
	set := t.cfg()
	if set.MMTel == nil || t.store == nil {
		return Trial{}, errors.New("the mmtel module is off")
	}
	key, ok := store.Key(user)
	if !ok {
		return Trial{}, errors.New("not a SIP, SIPS or tel URI")
	}
	var tr Trial
	cd, u := t.effectiveCDIV(user, set.MMTel, t.log)
	tr.Found = u.own != nil
	_, noReply := u.limits(set.MMTel)
	if !u.allowed {
		tr.Note = "call forwarding is not authorized for this user (operator part in the HSS, or mmtel.cdiv.authorized_when_absent)"
		return tr, nil
	}
	if cd == nil {
		tr.Note = "no readable settings for this user and no voicemail defaults: calls are not forwarded"
		return tr, nil
	}
	tr.Active = cd.Active
	if cd.Waits(simservs.NoAnswer) && call.Event == simservs.Setup {
		tr.NoReplyTimer = int(noReply.Seconds())
		if cd.NoReplyTimer > 0 {
			tr.NoReplyTimer = cd.NoReplyTimer
		}
	}
	r := cd.Select(call)
	switch {
	case r == nil && !cd.Active:
		tr.Note = "call forwarding is switched off (active=false)"
		return tr, nil
	case r == nil:
		tr.Note = "no rule applies at this moment"
		return tr, nil
	}
	tr.Rule, tr.Default = r.ID, r.Default
	if r.Forward == nil || r.Forward.Target == "" {
		tr.Note = "the rule has no target: the call goes on to the user"
		return tr, nil
	}
	tr.Target = r.Forward.Target
	tr.Cause = causeOf(call.Event, call.Unregistered, r)
	ruri, err := divertTarget(set, r.Forward.Target, user, tr.Cause)
	if err == nil {
		ruri, err = set.MMTel.Voicemail.WithTarget(ruri, key)
	}
	if err != nil {
		tr.Note = "target not usable, so the call is not forwarded: " + err.Error()
		return tr, nil
	}
	if rule, barred := set.MMTel.targetBarred(u.ocb, call.Media, ruri); barred {
		tr.Note = "the user's outgoing barring (rule " + rule + ") bars the target: the caller gets 603"
		return tr, nil
	}
	tr.RequestURI = ruri
	tr.NoReplyTimer = 0 // forwarded at once: no ringing to time
	return tr, nil
}

func callInfo(m *sip.Message) simservs.Call {
	ps := m.Get("P-Served-User")
	unreg := false
	if n, err := sip.ParseNameAddr(ps); err == nil {
		v, _ := n.Params.Get("regstate")
		unreg = strings.EqualFold(v, "unreg") // RFC 5502 §6
	}
	return simservs.Call{Unregistered: unreg, Media: offeredMedia(m), Anonymous: anonymous(m)}
}

// anonymous: TS 24.604 §4.9.1.3 "when the P-Asserted-Identity of the calling
// user is not provided or privacy restricted" (Privacy "id", RFC 3325 §7).
func anonymous(m *sip.Message) bool {
	if m.Get("P-Asserted-Identity") == "" {
		return true
	}
	p, _ := m.List("Privacy")
	for _, v := range p {
		for x := range strings.SplitSeq(v, ";") {
			if strings.EqualFold(strings.TrimSpace(x), "id") {
				return true
			}
		}
	}
	return false
}

// offeredMedia returns the media fields of the "m=" lines of the SDP offer
// (§4.9.1.3 media), in an application/sdp body or a part of a multipart body.
func offeredMedia(m *sip.Message) []string {
	body := m.Body
	ct := m.Get("Content-Type")
	if multipart.IsMultipart(ct) {
		b, err := multipart.Parse(ct, body)
		if err != nil {
			return nil
		}
		body = nil
		for _, p := range b.Parts {
			if p.ContentType() == "application/sdp" {
				body = p.Content
				break
			}
		}
	} else if t, _, _ := strings.Cut(ct, ";"); !strings.EqualFold(strings.TrimSpace(t), "application/sdp") {
		return nil
	}
	if len(body) == 0 {
		return nil
	}
	media, err := sdp.Parse(body)
	if err != nil {
		return nil
	}
	var out []string
	for _, x := range media {
		out = append(out, x.Type)
	}
	return out
}

// psapCallback: the RFC 7090 §5 indicator, "Priority: psap-callback".
func psapCallback(m *sip.Message) bool {
	return strings.EqualFold(strings.TrimSpace(m.Get("Priority")), "psap-callback")
}

// supports reports an option tag in Supported (RFC 3261 §20.37).
func supports(m *sip.Message, tag string) bool {
	l, _ := m.List("Supported")
	for _, v := range l {
		if strings.EqualFold(strings.TrimSpace(v), tag) {
			return true
		}
	}
	return false
}

// q850Cause returns the cause of a Reason header field with protocol Q.850
// (RFC 3326 §2), or "".
func q850Cause(m *sip.Message) string {
	l, _ := m.List("Reason")
	for _, v := range l {
		proto, params, _ := strings.Cut(v, ";")
		if !strings.EqualFold(strings.TrimSpace(proto), "Q.850") {
			continue
		}
		for p := range strings.SplitSeq(params, ";") {
			if n, val, _ := strings.Cut(strings.TrimSpace(p), "="); strings.EqualFold(strings.TrimSpace(n), "cause") {
				return strings.TrimSpace(val)
			}
		}
	}
	return ""
}

func hasParam(uri, name string) bool {
	u, err := sip.ParseURI(uri)
	if err != nil {
		return false
	}
	_, ok := u.Params.Get(name)
	return ok
}
