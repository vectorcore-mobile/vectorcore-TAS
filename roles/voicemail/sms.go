package voicemail

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/smpp"
	"vectorcore-tas/roles/voicemail/mailbox"
)

// SMSSettings configure message waiting by SMS, for phones that do not subscribe
// (TS 24.606). All are the operator's choice.
type SMSSettings struct {
	SMSC        smpp.Config
	From        string // smpp.ParseAddress
	ServiceType string // SMPP §5.2.11
	// Always sends an SMS to users with a subscribed phone, too.
	Always bool
	// Count tells the number of messages, not only that there are some.
	Count bool
	// Delay collects changes: one SMS tells the last state.
	Delay time.Duration
	Retry time.Duration // when the SMSC is not reached or has no room
	Tries int           // refusals of that kind before giving up
}

func (s SMSSettings) validate() error {
	errs := []error{s.SMSC.Validate()}
	from, err := smpp.ParseAddress(s.From)
	if err != nil {
		errs = append(errs, fmt.Errorf("the SMS sender: %w", err))
	} else {
		errs = append(errs, smpp.Message{ServiceType: s.ServiceType, From: from, To: smpp.Address{Value: "1"}}.Validate())
	}
	if s.Delay < 0 || s.Retry < time.Second || s.Tries < 1 {
		errs = append(errs, errors.New("the SMS delay must not be negative, the retry interval at least 1s, the tries at least 1"))
	}
	return errors.Join(errs...)
}

// Data coding scheme: TS 23.038 §4, group 1100 (message waiting indication,
// discard message): bit 3 is the indication sense, bits 1 and 0 are 00 for
// voicemail. SMPP v3.4 §5.2.19 passes these values on.
const (
	dcsVoicemailInactive = 0xC0
	dcsVoicemailActive   = 0xC8
)

// waitingSMS is the message for fresh new messages. It has no text: the phone
// shows its voicemail sign, or removes it.
func waitingSMS(fresh int, count bool) smpp.Message {
	m := smpp.Message{DataCoding: dcsVoicemailInactive}
	if fresh > 0 {
		m.DataCoding = dcsVoicemailActive
	}
	if count {
		// TS 23.040 §9.2.3.24.2: a header of 4 octets with element 01 (Special SMS
		// Message Indication) of 2 octets: 00 (voice, profile 1, discard), and the
		// count, where 255 is 255 or more.
		m.ESMClass = smpp.UserData
		m.Text = []byte{4, 0x01, 2, 0x00, byte(min(fresh, 255))}
	}
	return m
}

// texter tells users of waiting messages by SMS. mailbox.Box.Told remembers what
// they know, so that nothing is lost or said twice when the program restarts.
type texter struct {
	s    *Service
	set  SMSSettings
	link *smpp.Client
	from smpp.Address

	mu   sync.Mutex
	due  map[string]*notice // by the first identity of the mailbox
	wake chan struct{}

	Sent, Refused atomic.Uint64
}

type notice struct {
	at         time.Time
	identities []string
	tries      int
}

func newTexter(s *Service, set SMSSettings) (*texter, error) {
	link, err := smpp.New(set.SMSC, s.log)
	if err != nil {
		return nil, err
	}
	from, err := smpp.ParseAddress(set.From)
	if err != nil {
		return nil, err
	}
	return &texter{s: s, set: set, link: link, from: from, due: map[string]*notice{}, wake: make(chan struct{}, 1)}, nil
}

// changed is called when a mailbox's messages changed. The store's lock is
// held: it only takes a note.
func (t *texter) changed(identities []string) {
	if len(identities) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := t.due[identities[0]]; n != nil {
		n.identities = identities
		return // it will tell the newest state
	}
	t.put(&notice{at: time.Now().Add(t.set.Delay), identities: identities})
}

// put runs with the lock held.
func (t *texter) put(n *notice) {
	t.due[n.identities[0]] = n
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// next takes the notice that is due, or tells how long until there is one.
func (t *texter) next() (*notice, time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var first *notice
	for _, n := range t.due {
		if first == nil || n.at.Before(first.at) {
			first = n
		}
	}
	if first == nil {
		return nil, time.Hour
	}
	if d := time.Until(first.at); d > 0 {
		return nil, d
	}
	delete(t.due, first.identities[0])
	return first, 0
}

func (t *texter) waiting() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.due)
}

func (t *texter) run(ctx context.Context) {
	// What changed while the program did not run, or could not be told.
	for _, b := range t.s.store.Boxes() {
		if fresh, _ := t.s.store.Count(b.Home); fresh != b.Told {
			t.changed(b.Identities)
		}
	}
	for {
		n, wait := t.next()
		if n != nil {
			t.tell(ctx, n)
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-t.wake:
			timer.Stop()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// tell sends one SMS if the user does not know the state yet.
func (t *texter) tell(ctx context.Context, n *notice) {
	b, err := t.s.store.Known(n.identities[0])
	fresh := 0
	if err == nil {
		if fresh, _ = t.s.store.Count(n.identities[0]); fresh == b.Told {
			return
		}
		if !t.set.Always && t.s.mwi.subscribed(b.Identities) {
			t.told(b.ID, fresh) // over SIP
			return
		}
	} else {
		// The mailbox was deleted: the sign goes, too.
		b = mailbox.Box{Identities: n.identities}
	}
	to, ok := number(b)
	if !ok {
		t.s.log.Debug("voicemail: no number for an SMS", "mailbox", b.ID)
		return
	}
	m := waitingSMS(fresh, t.set.Count)
	m.ServiceType, m.From, m.To = t.set.ServiceType, t.from, to
	id, err := t.link.Submit(ctx, m)
	var status smpp.StatusError
	refused := errors.As(err, &status)
	switch {
	case err == nil:
		t.Sent.Add(1)
		t.s.log.Info("voicemail: message waiting SMS sent", "to", to.Value, "new", fresh, "sms_id", id)
		t.told(b.ID, fresh)
	case ctx.Err() != nil: // told at the next start
	case !refused || temporary(status) && n.tries+1 < t.set.Tries:
		if refused {
			n.tries++
		}
		t.s.log.Debug("voicemail: message waiting SMS put off", "to", to.Value, "err", err)
		t.again(n)
	default:
		t.Refused.Add(1)
		t.s.log.Warn("voicemail: the SMSC refused a message waiting SMS", "to", to.Value, "err", err)
		t.told(b.ID, fresh) // not again until the next change
	}
}

// again tries later, unless there was a change meanwhile.
func (t *texter) again(n *notice) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if o := t.due[n.identities[0]]; o != nil {
		o.tries = n.tries
		return
	}
	n.at = time.Now().Add(t.set.Retry)
	t.put(n)
}

func (t *texter) told(box string, fresh int) {
	if box == "" {
		return
	}
	if err := t.s.store.SetTold(box, fresh); err != nil && !errors.Is(err, mailbox.ErrNotFound) {
		t.s.log.Warn("voicemail: not noted that the user knows", "mailbox", box, "err", err)
	}
}

// temporary: the SMSC has no room now (SMPP v3.4 §5.1.3).
func temporary(s smpp.StatusError) bool {
	return slices.Contains([]uint32{smpp.StatusSystemError, smpp.StatusQueueFull, smpp.StatusThrottled}, uint32(s))
}

// number is where the user's SMS goes: the number the mailbox was made with,
// else the first of the user's numbers.
//
// OPEN: a user with several numbers: the MSISDN in the HSS (TS 29.328, Data-
// Reference 17) would name the one of the SIM. Not asked for yet.
func number(b mailbox.Box) (smpp.Address, bool) {
	for _, k := range append([]string{b.Home}, b.Identities...) {
		if v, ok := strings.CutPrefix(k, "tel:+"); ok && digits(v) {
			return smpp.Address{TON: smpp.TONInternational, NPI: smpp.NPIISDN, Value: v}, true
		}
	}
	return smpp.Address{}, false
}
