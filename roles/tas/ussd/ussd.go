// Package ussd answers the USSD codes that phones send over IMS (USSI, TS
// 24.390): the TAS is the USSI AS of §4.5.4.2, a terminating UA.
//
// The phone's INVITE carries the code, our 200 makes the dialog, and our BYE
// carries the answer (annex A.1). There is no audio. Not built: questions to
// the user (INFO from us, annex A.2) and USSD started by the network (§4.5.5).
package ussd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync/atomic"

	"vectorcore-tas/internal/ro"
	"vectorcore-tas/internal/sdp"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
)

// infoPackage is the info package of USSD (TS 24.390 §5.1.2.3).
const infoPackage = "g.3gpp.ussd"

// accept is what the 200 says (§4.5.4.2 item 2 b)).
const accept = contentType + ", application/sdp, multipart/mixed"

// numberField in an answer stands for the user's own number.
const numberField = "{number}"

// balanceField in an answer stands for what is left on the user's account.
const balanceField = "{balance}"

// Code is one code and its answer.
type Code struct {
	Code, Text string
	Enabled    bool // false: as if it were not listed
}

// NeedsBalance reports whether the answer needs the OCS.
func (c Code) NeedsBalance() bool { return strings.Contains(c.Text, balanceField) }

// Balance is how the answers show an amount of money.
type Balance struct {
	Decimals int // digits after the point; what is beyond is cut off, never rounded up
	// Currency is the one the texts name (ISO 4217, numeric). An amount in
	// another is not shown; 0: any is.
	Currency uint32
	// Unavailable is the answer when the balance is not known.
	Unavailable string
}

// maxDecimals: ISO 4217 has none with more than four; some room for prices.
const maxDecimals = 6

// Enquiry asks for the user's balance.
type Enquiry func(ctx context.Context) (ro.Money, error)

// Settings configure the module.
type Settings struct {
	Addr netip.AddrPort // our SIP address, for Contact and the SDP answer
	// Language is the <language> of the answers: "coded as defined in IETF RFC
	// 5646 and shall contain exactly one subtag" (TS 24.390 §5.1.3.3).
	Language string
	Codes    []Code
	Balance  Balance // needed when a text has {balance}
}

// Validate reports every problem at once.
func (s *Settings) Validate() error {
	var errs []error
	if !s.Addr.Addr().IsValid() || s.Addr.Addr().IsUnspecified() {
		errs = append(errs, errors.New("sip.listen must be one address, not all")) // Contact names it
	}
	// RFC 5646 §2.1 — the primary language subtag: 2 to 8 letters.
	if l := strings.ToLower(s.Language); len(l) < 2 || len(l) > 8 || strings.Trim(l, "abcdefghijklmnopqrstuvwxyz") != "" {
		errs = append(errs, fmt.Errorf("language %q must be one subtag of RFC 5646, such as en", s.Language))
	}
	if len(s.Codes) == 0 {
		errs = append(errs, errors.New("codes must list at least one code"))
	}
	seen, balance := map[string]bool{}, false
	for i, c := range s.Codes {
		if c.Code == "" || strings.Trim(c.Code, "0123456789*#") != "" {
			errs = append(errs, fmt.Errorf(`codes[%d]: code %q must be digits, * and #, in quotes`, i, c.Code))
		}
		if seen[c.Code] {
			errs = append(errs, fmt.Errorf("codes[%d]: %s is there twice", i, c.Code))
		}
		seen[c.Code] = true
		balance = balance || c.NeedsBalance()
		if strings.TrimSpace(c.Text) == "" || !printable(c.Text) {
			errs = append(errs, fmt.Errorf("codes[%d]: text must not be empty or have control characters", i))
		}
	}
	if b := s.Balance; balance {
		if b.Decimals < 0 || b.Decimals > maxDecimals {
			errs = append(errs, fmt.Errorf("balance.decimals must be 0 to %d", maxDecimals))
		}
		if strings.TrimSpace(b.Unavailable) == "" || !printable(b.Unavailable) {
			errs = append(errs, errors.New("balance.unavailable must have a text when a code uses {balance}"))
		}
	}
	return errors.Join(errs...)
}

// answer finds the text for a code, {balance} still in it. ok is false when the
// code is unknown or off, or its text needs the user's number and there is none.
func (s *Settings) answer(code, number string) (out string, ok bool) {
	for _, c := range s.Codes {
		if c.Code != code || !c.Enabled {
			continue
		}
		if number == "" && strings.Contains(c.Text, numberField) {
			return "", false
		}
		return strings.ReplaceAll(c.Text, numberField, number), true
	}
	return "", false
}

// Service answers the requests.
type Service struct {
	agent    *ua.Agent
	log      *slog.Logger
	requests func(in *sip.Message) func(*sip.Message)
	response func(req, r *sip.Message)

	Answered atomic.Uint64 // codes answered with their text
	Refused  atomic.Uint64 // requests answered with an error, SIP or USSD, or without the balance they asked for
	Failed   atomic.Uint64 // ended before the answer: cancelled, or no ACK for our 200
}

// New makes a Service. requests and response add what the network wants to the
// messages sent (ua.Identity).
func New(agent *ua.Agent, requests func(in *sip.Message) func(*sip.Message), response func(req, r *sip.Message), log *slog.Logger) *Service {
	return &Service{agent: agent, requests: requests, response: response, log: log}
}

// Request takes a request inside one of our dialogs, or a CANCEL for one.
func (s *Service) Request(tx *txn.Server) bool { return s.agent.Request(tx) }

// ACK takes an ACK for one of our dialogs.
func (s *Service) ACK(m *sip.Message) bool { return s.agent.ACK(m) }

// session is one USSD request. All of it runs on its loop.
type session struct {
	s     *Service
	log   *slog.Logger
	set   *Settings
	loop  *ua.Loop
	reply []byte // the document of our BYE; nil: the OCS is being asked
	why   string // why reply is not the answer wanted; "": it is
	sent  bool   // the BYE is on its way
	over  bool

	open   *ua.Session        // the ACK came
	cancel context.CancelFunc // ends the wait for the OCS
}

// Is reports whether an INVITE is a USSD request: its Request-URI is a dial
// string (§4.5.4.2, RFC 4967), or it carries a USSD document. The iFC can only
// look at header fields, and a phone may name the info package in the
// Recv-Info of any call.
func Is(m *sip.Message) bool {
	if u, err := sip.ParseURI(m.RequestURI); err == nil {
		if v, _ := u.Params.Get("user"); strings.EqualFold(v, "dialstring") {
			return true
		}
	}
	return body(m) != nil
}

// Invite answers an initial INVITE sent to the module (§4.5.4.2). number is the
// served user's, or ""; balance asks for theirs, nil: there is no OCS.
func (s *Service) Invite(tx *txn.Server, set *Settings, number string, balance Enquiry) {
	m := tx.Req
	log := s.log.With("call_id", m.Get("Call-ID"))
	refuse := func(code int, why string, header ...string) {
		s.Refused.Add(1)
		log.Info("ussd: request refused", "code", code, "why", why)
		r := sip.NewResponse(m, code, tx.Tag)
		for i := 0; i < len(header); i += 2 {
			r.Set(header[i], header[i+1])
		}
		s.response(m, r)
		tx.Respond(r)
	}
	if list := ua.Unsupported(m); len(list) > 0 {
		refuse(420, "unsupported extension", "Unsupported", strings.Join(list, ", "))
		return
	}
	doc := body(m)
	if doc == nil {
		// "the USSD string in the request-URI is not passed to the USSD application
		// handling" (NOTE 3): without the document there is no request.
		refuse(415, "no "+contentType+" in the INVITE", "Accept", accept) // RFC 3261 §8.2.3
		return
	}
	code, err := read(doc)
	if err != nil {
		refuse(400, "the USSD document cannot be read: "+err.Error())
		return
	}
	c := &session{s: s, set: set, loop: ua.NewLoop(), log: log.With("ussd", code), cancel: func() {}}
	out, ok := set.answer(code, number)
	ask := ok && strings.Contains(out, balanceField)
	switch {
	case !ok:
		c.reply, c.why = refusal(), "the code is not in the configuration or is off, or the user's number is not known"
	case !ask:
		c.reply = text(set.Language, out)
	}
	change := s.requests(m)
	id := ua.Identity{Contact: "<sip:" + set.Addr.String() + ">",
		Request: func(r *sip.Message) {
			change(r)
			if r.Method == "BYE" && c.sent {
				r.Set("Content-Type", contentType)
				r.Body = c.reply
			}
		},
		Response: func(req, r *sip.Message) {
			s.response(req, r)
			// §4.5.4.2 item 2; RFC 6086 §5.2.3 — only when the request has one too.
			if req.Method == "INVITE" && r.StatusCode/100 == 2 {
				r.Set("Accept", accept)
				if req.Get("Recv-Info") != "" {
					r.Set("Recv-Info", infoPackage)
				}
			}
		}}
	c.loop.Post(func() {
		if _, err := s.agent.Answer(c.loop, tx, id, c); err != nil { // answered with 400
			s.Refused.Add(1)
			log.Info("ussd: request refused", "code", 400, "why", err)
			c.loop.Stop()
			return
		}
		if ask {
			c.ask(out, balance)
		}
	})
}

// ask gets the balance for the answer out while the dialog is set up; the BYE
// waits for it. The enquiry has its own time limit.
func (c *session) ask(out string, balance Enquiry) {
	if balance == nil {
		c.balance(out, ro.Money{}, errors.New("charging is off"))
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	go func() {
		m, err := balance(ctx)
		cancel()
		c.loop.Post(func() { c.balance(out, m, err) })
	}()
}

// balance: the enquiry is over.
func (c *session) balance(out string, m ro.Money, err error) {
	set := c.set.Balance
	if err == nil && set.Currency != 0 && m.Currency != set.Currency {
		err = fmt.Errorf("the OCS counts in currency %d, not %d", m.Currency, set.Currency)
	}
	if err != nil {
		c.why = "no balance: " + err.Error()
		out = set.Unavailable
	} else {
		out = strings.ReplaceAll(out, balanceField, m.Floor(set.Decimals))
	}
	c.reply = text(c.set.Language, out)
	if c.open != nil {
		c.finish()
	}
}

// finish: §4.5.4.2 — a BYE with the answer, or with an <error-code>.
func (c *session) finish() {
	if c.over || c.sent {
		return
	}
	c.sent = true
	c.open.End("answered")
}

// Offer implements ua.Handler. §4.5.2 — "it shall also add a zero port number
// value to any media description received in the associated SDP offer".
func (c *session) Offer(_ *ua.Session, offer []byte) []byte {
	list, err := sdp.Parse(offer)
	if err != nil {
		return nil
	}
	a := c.set.Addr.Addr()
	family := "IP4"
	if !a.Unmap().Is4() {
		family = "IP6"
	}
	out := fmt.Appendf(nil, "v=0\r\no=- 1 1 IN %s %s\r\ns=-\r\nc=IN %s %s\r\nt=0 0\r\n", family, a, family, a)
	for _, m := range list {
		// "m=<media> <port> <proto> <fmt> ...": RFC 3264 §6 — the same type and
		// transport, and at least one format.
		f := strings.Fields(m.Line)
		if len(f) < 4 {
			return nil
		}
		f[1] = "0"
		out = append(out, strings.Join(f, " ")+"\r\n"...)
	}
	return out
}

// MakeOffer implements ua.Handler: the INVITE shall have an offer (§4.5.2).
func (c *session) MakeOffer(*ua.Session) []byte { return nil }

// Answer implements ua.Handler: we offer nothing.
func (c *session) Answer(*ua.Session, []byte) bool { return false }

// Progress implements ua.Handler: we send no INVITE.
func (c *session) Progress(*ua.Session, *sip.Message) {}

// Refer implements ua.Handler.
func (c *session) Refer(r *ua.Referral) { r.Reject(603) }

// Established implements ua.Handler: the ACK came.
func (c *session) Established(s *ua.Session, _ *sip.Message) {
	c.open = s
	if c.reply != nil {
		c.finish()
	}
}

// Info implements ua.InfoHandler. We ask the user nothing, so nothing is
// expected here; but who names a package in Recv-Info "MUST be prepared to
// receive INFO requests" for it (RFC 6086 §5.2.2).
func (c *session) Info(_ *ua.Session, m *sip.Message) (int, string) {
	if !strings.EqualFold(strings.TrimSpace(m.Get("Info-Package")), infoPackage) {
		return 469, infoPackage // §4.2.2
	}
	return 200, ""
}

// Ended implements ua.Handler.
func (c *session) Ended(_ *ua.Session, _ int, why string) {
	c.over = true
	c.cancel()
	switch {
	case !c.sent:
		c.s.Failed.Add(1)
		c.log.Info("ussd: ended before the answer", "why", why)
	case c.why == "":
		c.s.Answered.Add(1)
		c.log.Info("ussd: answered")
	default:
		c.s.Refused.Add(1)
		c.log.Info("ussd: not answered as asked", "why", c.why)
	}
	c.loop.Idle(c.loop.Stop)
}

var _ ua.InfoHandler = (*session)(nil)
