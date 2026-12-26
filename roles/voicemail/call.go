package voicemail

import (
	"errors"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
	"vectorcore-tas/roles/voicemail/mailbox"
)

// call is one call to the voicemail server, and the handler of its dialog.
// Everything but the recorder is used on its loop only.
type call struct {
	s     *Service
	loop  *ua.Loop
	log   *slog.Logger
	what  string // for the log
	begin func() // what happens once the call is up

	dialog *ua.Session
	room   *mixer.Room
	audio  *mixer.Party
	sdp    mixer.Description
	limit  *ua.Timer
	up     bool
	opened string // the mailbox the user listens to
	over   bool

	from     string // the caller, "" when withheld or not asserted
	caller   string // the same, for guard: also when withheld
	withheld bool
	to       string // the identity whose mailbox a forwarded call is for
	reason   string
	full     bool // no message can be taken
	box      mailbox.Box

	// What is going on: gen changes with every new step, so that the end of an
	// old one is known.
	gen   int
	keys  func(k byte)
	timer *ua.Timer
	rec   *recorder

	list  []mailbox.Message
	at    int
	tries int
}

func newCall(s *Service, m *sip.Message) *call {
	c := &call{s: s, loop: ua.NewLoop(), caller: asserted(m), withheld: withheld(m)}
	if !c.withheld {
		c.from = c.caller
	}
	c.log = s.log.With("call_id", m.Get("Call-ID"))
	return c
}

func (c *call) start(tx *txn.Server, refuse func(int, string)) {
	c.room = c.s.mix.NewRoom()
	var err error
	c.audio, err = c.room.Add(func() { c.loop.Post(func() { c.end("no audio from the caller") }) })
	if err != nil {
		c.log.Warn("voicemail: no media port", "err", err)
		refuse(503, "no media port")
		c.finish("no media port")
		return
	}
	c.audio.Keys(func(k byte) {
		c.loop.Post(func() {
			if c.keys != nil && !c.over {
				c.keys(k)
			}
		})
	})
	// TS 24.628 §4.7.2.9.8 — automata, and actor="msg-taker" when a message can
	// be recorded (RFC 3840 §10.17).
	contact := "<sip:" + c.s.set.Addresses[0].User + "@" + c.s.set.Addr.String() + ">;automata"
	if !c.full {
		contact += `;actor="msg-taker"`
	}
	c.s.Counters.Calls.Add(1)
	d, err := c.s.agent.Answer(c.loop, tx, ua.Identity{Contact: contact, Request: c.s.requests(tx.Req), Response: c.s.response}, c)
	if err != nil {
		c.finish(err.Error())
		return
	}
	c.dialog = d
	if c.over {
		return
	}
	c.limit = c.loop.After(c.s.set.MaxCall, func() { c.end("the longest call") })
	c.log.Info("voicemail: call answered", "for", c.what, "mailbox", c.box.ID, "from", c.from, "to", c.to, "reason", c.reason)
}

// Offer implements ua.Handler.
func (c *call) Offer(_ *ua.Session, offer []byte) []byte {
	s, body, err := c.sdp.Answer(offer, c.s.set.Media.Address, c.audio.Port(), nil)
	if err == nil {
		err = c.audio.Set(s)
	}
	if err != nil {
		c.log.Info("voicemail: offer refused", "err", err)
		return nil
	}
	return body
}

// MakeOffer implements ua.Handler.
func (c *call) MakeOffer(*ua.Session) []byte {
	return c.sdp.Offer(c.s.set.Media.Address, c.audio.Port())
}

// Answer implements ua.Handler.
func (c *call) Answer(_ *ua.Session, body []byte) bool {
	s, err := mixer.ReadAnswer(body)
	if err == nil {
		err = c.audio.Set(s)
	}
	if err != nil {
		c.log.Info("voicemail: answer not usable", "err", err)
	}
	return err == nil
}

// Progress implements ua.Handler: there are no calls of ours.
func (c *call) Progress(*ua.Session, *sip.Message) {}

// Refer implements ua.Handler.
func (c *call) Refer(r *ua.Referral) { r.Reject(603) }

// Established implements ua.Handler.
func (c *call) Established(*ua.Session, *sip.Message) {
	c.up = true
	c.begin()
}

// Ended implements ua.Handler.
func (c *call) Ended(_ *ua.Session, _ int, why string) { c.finish(why) }

// end hangs up.
func (c *call) end(why string) {
	if c.dialog != nil {
		c.dialog.End(why)
	} else {
		c.finish(why)
	}
}

// finish is the one way a call ends.
func (c *call) finish(why string) {
	if c.over {
		return
	}
	c.over = true
	if c.opened != "" {
		c.s.enter(c.opened, -1)
	}
	c.next()
	c.limit.Stop()
	if r := c.rec; r != nil { // hung up while speaking: the usual end of a message
		c.rec = nil
		c.audio.Hear(nil)
		r.done(r, true)
	}
	c.room.Close()
	c.log.Info("voicemail: call ended", "why", why, "audio", c.audioStats())
	c.loop.Idle(func() {
		c.loop.Stop()
		c.s.mu.Lock()
		delete(c.s.calls, c)
		c.s.mu.Unlock()
		c.s.wg.Done()
	})
}

func (c *call) audioStats() uint64 {
	if c.audio == nil {
		return 0
	}
	return c.audio.Stats().Received
}

// next begins a step: whatever went on before is over.
func (c *call) next() int {
	c.gen++
	c.keys = nil
	c.timer.Stop()
	c.room.Play(nil, 0, nil)
	return c.gen
}

// say plays recordings, then goes on with then. Keys do nothing meanwhile.
func (c *call) say(clips []mixer.Clip, then func()) { c.hear(clips, nil, then) }

// hear plays recordings; keys gets the keys pressed meanwhile and after it.
func (c *call) hear(clips []mixer.Clip, keys func(byte), then func()) {
	n := c.next()
	c.keys = keys
	c.room.Play(clips, 1, func() {
		c.loop.Post(func() {
			if n == c.gen && !c.over {
				then()
			}
		})
	})
}

func (c *call) prompt(names ...string) []mixer.Clip { return c.s.set.Prompts.clips(names...) }

// choose plays a menu and takes a key; choices are what each key does, others do
// nothing. The menu is played twice, then the call ends.
func (c *call) choose(clips []mixer.Clip, choices map[byte]func()) {
	keys := func(k byte) {
		if f := choices[k]; f != nil {
			f()
		}
	}
	wait := func(then func()) func() {
		return func() { c.timer = c.loop.After(c.s.set.KeyTime, then) }
	}
	c.hear(clips, keys, wait(func() { c.hear(clips, keys, wait(c.goodbye)) }))
}

func (c *call) goodbye() { c.say(c.prompt("goodbye"), func() { c.end("done") }) }

// enter plays a prompt and takes a number, which "#" or a pause ends.
func (c *call) enter(clips []mixer.Clip, then func(string)) {
	number := ""
	var keys func(byte)
	wait := func() {
		c.timer.Stop()
		c.timer = c.loop.After(c.s.set.KeyTime, func() { then(number) })
	}
	keys = func(k byte) {
		if k == '#' {
			then(number)
			return
		}
		if k < '0' || k > '9' || len(number) == 32 {
			return
		}
		number += string(k)
		if len(number) == 1 { // the prompt has done its work
			c.next()
			c.keys = keys
		}
		wait()
	}
	c.hear(clips, keys, wait)
}

// recorder is a recording under way.
type recorder struct {
	*mailbox.Recording
	done func(r *recorder, hungUp bool)

	mu     sync.Mutex
	pieces int // of 20 ms
	silent int // at the end
}

const piece = 20 * time.Millisecond

// length returns how much was recorded, and how much silence to cut off its
// end: all but half a second.
func (r *recorder) length() (length, cut time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cut = max(time.Duration(r.silent)*piece-500*time.Millisecond, 0)
	return time.Duration(r.pieces) * piece, cut
}

// record records after the tone until "#", silence or the longest time, or until the
// user hangs up. done gets it, and must keep or discard it.
func (c *call) record(done func(r *recorder, hungUp bool)) {
	c.say([]mixer.Clip{tone}, func() {
		n := c.next()
		f, err := c.s.store.Record(c.box.ID)
		if err != nil {
			c.s.Counters.NotSaved.Add(1)
			c.log.Error("voicemail: no recording", "mailbox", c.box.ID, "err", err)
			c.say(c.prompt("error"), func() { c.end("no recording") })
			return
		}
		r := &recorder{Recording: f, done: done}
		c.rec = r
		stop := func() {
			if n == c.gen && c.rec == r {
				c.rec = nil
				c.audio.Hear(nil)
				c.next()
				done(r, false)
			}
		}
		quiet := 32768 * math.Pow(10, c.s.set.SilenceDB/20)
		var ended sync.Once
		c.audio.Hear(func(a []int16) {
			r.Write(a)
			var sum float64
			for _, v := range a {
				sum += float64(v) * float64(v)
			}
			r.mu.Lock()
			r.pieces++
			r.silent++
			if math.Sqrt(sum/float64(len(a))) >= quiet {
				r.silent = 0
			}
			over := time.Duration(r.silent)*piece >= c.s.set.Silence || time.Duration(r.pieces)*piece >= c.s.set.MaxMessage
			r.mu.Unlock()
			if over {
				ended.Do(func() { c.loop.Post(stop) })
			}
		})
		c.keys = func(k byte) {
			if k == '#' {
				stop()
			}
		}
	})
}

// greet is a forwarded call: the greeting, then the message.
func (c *call) greet() {
	if c.full {
		c.s.Counters.Full.Add(1)
		c.log.Info("voicemail: mailbox full", "mailbox", c.box.ID)
		c.say(c.prompt("mailbox-full"), func() { c.end("mailbox full") })
		return
	}
	greeting := c.prompt("greeting")
	if own, err := c.s.store.Greeting(c.box.ID); err == nil {
		greeting = []mixer.Clip{own}
	} else if !errors.Is(err, mailbox.ErrNotFound) {
		c.log.Error("voicemail: the user's greeting could not be read", "mailbox", c.box.ID, "err", err)
	}
	record := func() { c.record(c.keep) }
	c.hear(greeting, func(k byte) {
		if k == '#' { // who knows it need not hear it
			record()
		}
	}, record)
}

// keep stores a caller's message.
func (c *call) keep(r *recorder, hungUp bool) {
	length, cut := r.length()
	bye := func(prompt string) {
		if !hungUp {
			c.say(c.prompt(prompt), func() { c.end("done") })
		}
	}
	if length-cut < c.s.set.MinMessage {
		r.Discard()
		c.s.Counters.TooShort.Add(1)
		c.log.Info("voicemail: nothing recorded", "mailbox", c.box.ID, "length", length-cut)
		bye("message-too-short")
		return
	}
	m, err := r.Keep(mailbox.Message{From: c.from, Withheld: c.withheld, To: c.to, Reason: c.reason, Received: time.Now()}, cut)
	if err != nil {
		c.s.Counters.NotSaved.Add(1)
		c.log.Error("voicemail: message not saved", "mailbox", c.box.ID, "err", err)
		bye("error")
		return
	}
	c.s.Counters.Recorded.Add(1)
	c.log.Info("voicemail: message recorded", "mailbox", c.box.ID, "message", m.ID, "length", m.Length)
	bye("message-saved")
}

// login is a call from the user's own phone.
func (c *call) login() {
	switch {
	case !c.s.set.AlwaysPIN:
		c.open()
	case !c.box.HasPIN():
		c.setPIN(c.open)
	default:
		// Apart from other phones, so that nobody else can block it.
		c.askPIN("own "+c.box.ID, func(pin string) bool { return c.s.store.CheckPIN(c.box.ID, pin) })
	}
}

// askMailbox is a call from another phone.
func (c *call) askMailbox() {
	c.enter(c.prompt("enter-mailbox"), func(number string) {
		// An unknown number, or a mailbox without a PIN, is not told apart from a wrong PIN.
		b, _ := c.number(number)
		c.box = b
		c.askPIN(other(b, number), func(pin string) bool { return c.s.store.CheckPIN(b.ID, pin) })
	})
}

// other names a mailbox for guard, for calls from other phones.
// A number can be entered in more than one way; one without a mailbox is itself.
func other(b mailbox.Box, number string) string {
	if b.ID != "" {
		number = b.ID
	}
	return "other " + number
}

// number finds a mailbox by a number as entered: international, or without the
// national prefix.
func (c *call) number(v string) (mailbox.Box, error) {
	b, err := c.s.store.Known("tel:+" + v)
	if err != nil && c.s.set.NationalPrefix != "" {
		b, err = c.s.store.Known("tel:" + c.s.set.NationalPrefix + v)
	}
	return b, err
}

func (c *call) askPIN(who string, right func(string) bool) {
	caller := ""
	if c.caller != "" {
		caller = "caller " + c.caller
	}
	c.enter(c.prompt("enter-pin"), func(pin string) {
		// Blocked, the right one is refused as well.
		if !c.s.guard.blocked(who, caller) && right(pin) {
			c.s.guard.passed(who, caller)
			c.open()
			return
		}
		c.s.guard.failed(who, caller)
		c.s.Counters.WrongPIN.Add(1)
		blocked := c.s.guard.blocked(who, caller)
		if blocked {
			c.s.Counters.Blocked.Add(1)
		}
		c.tries++
		c.log.Warn("voicemail: wrong PIN", "for", c.what, "mailbox", c.box.ID, "from", c.caller, "try", c.tries, "blocked", blocked)
		if c.tries >= c.s.set.PINTries {
			c.say(c.prompt("wrong-pin", "goodbye"), func() { c.end("wrong PIN") })
			return
		}
		again := func() { c.askPIN(who, right) }
		if c.what == "other phone" {
			again = c.askMailbox
		}
		c.say(c.prompt("wrong-pin"), again)
	})
}

// open is the mailbox, from the main menu.
func (c *call) open() {
	c.s.Counters.Logins.Add(1)
	c.s.enter(c.box.ID, 1)
	c.opened = c.box.ID
	c.tries = 0
	c.mainMenu()
}

// mainMenu says how many messages there are, after the prompts named, and what
// the keys do.
func (c *call) mainMenu(first ...string) {
	_, list, err := c.s.store.Get(c.box.ID)
	if err != nil {
		c.say(c.prompt("error"), func() { c.end("the mailbox is gone") })
		return
	}
	var fresh, saved []mailbox.Message // each in the order they came
	for _, m := range list {
		if m.New {
			fresh = append(fresh, m)
		} else {
			saved = append(saved, m)
		}
	}
	names := append(first, "you-have")
	if len(list) == 0 {
		names = append(first, "no-messages")
	}
	choices := map[byte]func(){'0': c.settings}
	var menu []string
	add := func(l []mailbox.Message, one, more, listen string, key byte) {
		if len(l) == 0 {
			return
		}
		if menu != nil {
			names = append(names, "and")
		}
		names = append(names, spokenCount(len(l))...)
		if len(l) == 1 {
			names = append(names, one)
		} else {
			names = append(names, more)
		}
		menu = append(menu, listen)
		choices[key] = func() { c.list, c.at = l, 0; c.message() }
	}
	add(fresh, "new-message", "new-messages", "listen-new", '1')
	add(saved, "saved-message", "saved-messages", "listen-saved", '2')
	c.choose(c.prompt(append(append(names, menu...), "main-menu")...), choices)
}

// message plays the message at c.at, after the prompts named. After the last one comes
// the main menu.
func (c *call) message(first ...string) {
	if c.at >= len(c.list) {
		c.mainMenu(append(first, "no-more-messages")...)
		return
	}
	m := c.list[c.at]
	audio, err := c.s.store.Audio(c.box.ID, m.ID)
	if err != nil {
		if !errors.Is(err, mailbox.ErrNotFound) { // else deleted meanwhile
			c.log.Error("voicemail: message not readable", "mailbox", c.box.ID, "message", m.ID, "err", err)
		}
		c.at++
		c.message(first...)
		return
	}
	heard := func() {
		if err := c.s.store.Heard(c.box.ID, m.ID); err != nil && !errors.Is(err, mailbox.ErrNotFound) {
			c.log.Error("voicemail: message not marked as heard", "mailbox", c.box.ID, "message", m.ID, "err", err)
		}
	}
	choices := map[byte]func(){
		'0': c.settings,
		'1': func() { c.message() },
		'2': func() { heard(); c.at++; c.message() },
		'3': func() {
			if err := c.s.store.Delete(c.box.ID, m.ID); err != nil && !errors.Is(err, mailbox.ErrNotFound) {
				c.log.Error("voicemail: message not deleted", "mailbox", c.box.ID, "message", m.ID, "err", err)
			}
			c.at++
			c.message("message-deleted")
		},
		'*': func() { c.at = max(c.at-1, 0); c.message() },
	}
	keys := func(k byte) {
		if f := choices[k]; f != nil {
			f()
		}
	}
	intro := append(c.prompt(first...), c.prompt("message-from")...)
	c.hear(append(append(intro, c.prompt(c.spoken(m.From)...)...), audio), keys, func() {
		heard()
		c.choose(c.prompt("message-menu"), choices)
	})
}

// spoken is a caller's number, digit by digit.
func (c *call) spoken(identity string) (out []string) {
	n, ok := strings.CutPrefix(identity, "tel:+")
	if !ok || !digits(n) {
		return []string{"unknown-caller"}
	}
	if p := c.s.set.NationalPrefix; p != "" {
		n = strings.TrimPrefix(n, p[1:])
	}
	for _, d := range n {
		out = append(out, string(d))
	}
	return out
}

// settings is the menu for the greeting and the PIN.
func (c *call) settings() { c.settingsAfter() }

func (c *call) settingsAfter(first ...string) {
	c.choose(c.prompt(append(first, "settings-menu")...), map[byte]func(){
		'1': func() {
			greeting, err := c.s.store.Greeting(c.box.ID)
			if err != nil {
				greeting = c.s.set.Prompts["greeting"]
			}
			c.hear([]mixer.Clip{greeting}, func(byte) { c.settings() }, c.settings)
		},
		'2': func() { c.say(c.prompt("record-greeting"), func() { c.record(c.keepGreeting) }) },
		'3': func() {
			if err := c.s.store.DeleteGreeting(c.box.ID); err != nil {
				c.log.Error("voicemail: greeting not deleted", "mailbox", c.box.ID, "err", err)
				c.settingsAfter("error")
				return
			}
			c.settingsAfter("greeting-standard")
		},
		'4': func() { c.setPIN(c.settings) },
		'*': func() { c.mainMenu() },
	})
}

func (c *call) keepGreeting(r *recorder, hungUp bool) {
	length, cut := r.length()
	if hungUp || length-cut < c.s.set.MinMessage { // only "#" or silence says that it is good
		r.Discard()
		if !hungUp {
			c.settingsAfter("greeting-not-saved")
		}
		return
	}
	if err := r.KeepGreeting(cut); err != nil {
		c.s.Counters.NotSaved.Add(1)
		c.log.Error("voicemail: greeting not saved", "mailbox", c.box.ID, "err", err)
		c.settingsAfter("greeting-not-saved")
		return
	}
	c.log.Info("voicemail: greeting recorded", "mailbox", c.box.ID)
	c.settingsAfter("greeting-saved")
}

// setPIN takes a new PIN, twice, and goes on with then.
func (c *call) setPIN(then func()) {
	c.enter(c.prompt("new-pin"), func(a string) {
		c.enter(c.prompt("repeat-pin"), func(b string) {
			ok := a == b && len(a) >= c.s.set.PINMin && len(a) <= c.s.set.PINMax
			if ok {
				if err := c.s.store.SetPIN(c.box.ID, a); err != nil {
					c.log.Error("voicemail: PIN not saved", "mailbox", c.box.ID, "err", err)
					ok = false
				}
			}
			if ok {
				c.tries = 0
				if b, _, err := c.s.store.Get(c.box.ID); err == nil {
					c.box = b
				}
				c.log.Info("voicemail: PIN set", "mailbox", c.box.ID)
				c.say(c.prompt("pin-saved"), then)
				return
			}
			c.tries++
			if c.tries >= c.s.set.PINTries {
				c.say(c.prompt("pin-not-saved", "goodbye"), func() { c.end("no PIN set") })
				return
			}
			if c.s.set.AlwaysPIN && !c.box.HasPIN() {
				c.say(c.prompt("pin-not-saved"), func() { c.setPIN(then) })
				return
			}
			c.say(c.prompt("pin-not-saved"), then)
		})
	})
}
