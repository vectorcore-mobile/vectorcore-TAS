package voicemail

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"vectorcore-tas/internal/smpp"
	"vectorcore-tas/roles/voicemail/mailbox"
)

// SMSSettings configure message waiting by SMS, for phones that do not subscribe
// (TS 24.606). All are the operator's choice.
type SMSSettings struct {
	From        string // smpp.ParseAddress
	ServiceType string // SMPP §5.2.11
	// Always sends an SMS to users with a subscribed phone or visual voicemail, too.
	Always bool
	// Count tells the number of messages, not only that there are some.
	Count bool
	// Delay collects changes: one SMS tells the last state.
	Delay time.Duration
}

func (s SMSSettings) validate() error {
	var errs []error
	from, err := smpp.ParseAddress(s.From)
	if err != nil {
		errs = append(errs, fmt.Errorf("the SMS sender: %w", err))
	} else {
		errs = append(errs, smpp.Message{ServiceType: s.ServiceType, From: from, To: smpp.Address{Value: "1"}}.Validate())
	}
	if s.Delay < 0 {
		errs = append(errs, errors.New("the SMS delay must not be negative"))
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
	*queue
	s    *Service
	set  SMSSettings
	from smpp.Address
}

func newTexter(s *Service, set SMSSettings) (*texter, error) {
	from, err := smpp.ParseAddress(set.From)
	if err != nil {
		return nil, err
	}
	return &texter{queue: newQueue(*s.set.SMSC, set.Delay), s: s, set: set, from: from}, nil
}

func (t *texter) run(ctx context.Context) {
	// What changed while the program did not run, or could not be told.
	for _, b := range t.s.store.Boxes() {
		if fresh, _ := t.s.store.Count(b.Home); fresh != b.Told {
			t.changed(b.Identities)
		}
	}
	t.queue.run(ctx, t.tell)
}

// tell sends one SMS if the user does not know the state yet.
func (t *texter) tell(ctx context.Context, n *notice) {
	b, err := t.s.store.Known(n.identities[0])
	fresh := 0
	if err == nil {
		if fresh, _ = t.s.store.Count(n.identities[0]); fresh == b.Told {
			return
		}
		visual := t.s.visual != nil && b.Visual != nil && b.Visual.Active
		if !t.set.Always && (visual || t.s.mwi.subscribed(b.Identities)) {
			t.told(b.ID, fresh) // in another way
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
	id, err := t.s.smsc.Submit(ctx, m)
	switch t.sort(ctx, n, err) {
	case sent:
		t.s.log.Info("voicemail: message waiting SMS sent", "to", to.Value, "new", fresh, "sms_id", id)
		t.told(b.ID, fresh)
	case later:
		t.s.log.Debug("voicemail: message waiting SMS put off", "to", to.Value, "err", err)
	case refused:
		t.s.log.Warn("voicemail: the SMSC refused a message waiting SMS", "to", to.Value, "err", err)
		t.told(b.ID, fresh)
	}
}

func (t *texter) told(box string, fresh int) {
	if box == "" {
		return
	}
	if err := t.s.store.SetTold(box, fresh); err != nil && !errors.Is(err, mailbox.ErrNotFound) {
		t.s.log.Warn("voicemail: not noted that the user knows", "mailbox", box, "err", err)
	}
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
