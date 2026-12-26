package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/logs"
	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/roles/voicemail"
	"vectorcore-tas/roles/voicemail/mailbox"
)

// VoicemailStatus is the voicemail server's state. Counters are totals since start.
type VoicemailStatus struct {
	Role       string          `json:"role" enum:"voicemail"`
	Version    string          `json:"version"`
	BuildDate  string          `json:"build_date"`
	StartedAt  time.Time       `json:"started_at"`
	SIPListen  string          `json:"sip_listen"`
	SIP        SIPCounters     `json:"sip"`
	Mailboxes  int             `json:"mailboxes"`
	Messages   int             `json:"messages"`
	Active     int             `json:"active" doc:"Calls in progress."`
	Subscribed int             `json:"subscribed" doc:"Phones subscribed to message waiting (TS 24.606)."`
	Calls      uint64          `json:"calls" doc:"Calls answered."`
	Refused    uint64          `json:"refused" doc:"Requests answered with an error."`
	Recorded   uint64          `json:"recorded" doc:"Messages recorded."`
	TooShort   uint64          `json:"too_short" doc:"Callers who left no message."`
	Full       uint64          `json:"full" doc:"Callers who found the mailbox full."`
	NotSaved   uint64          `json:"not_saved" doc:"Recordings lost because they could not be written. Look at the disk."`
	Logins     uint64          `json:"logins" doc:"Users who opened their mailbox."`
	WrongPIN   uint64          `json:"wrong_pin"`
	Blocked    uint64          `json:"blocked" doc:"Wrong PINs while the mailbox or caller was blocked, or that blocked it."`
	Expired    uint64          `json:"expired" doc:"Messages deleted after messages.keep_days."`
	SMS        VoicemailSMS    `json:"sms" doc:"Message waiting by SMS."`
	Visual     VoicemailVisual `json:"visual" doc:"Visual voicemail (GSMA TS.46)."`
	Listening  bool            `json:"api_listening" doc:"The API gives out the messages' audio (api_listening)."`
	Diameter   []DiameterPeer  `json:"diameter" nullable:"false" doc:"The connections to the HSS (Sh)."`
}

// VoicemailSMS is message waiting by SMS.
type VoicemailSMS struct {
	Enabled   bool   `json:"enabled"`
	Connected bool   `json:"connected" doc:"There is a session with the SMSC (SMPP)."`
	Sent      uint64 `json:"sent"`
	Refused   uint64 `json:"refused" doc:"The SMSC did not take them."`
	Waiting   int    `json:"waiting" doc:"Users to be told, now or when the SMSC can be reached."`
}

// VoicemailVisual is visual voicemail.
type VoicemailVisual struct {
	Enabled       bool   `json:"enabled"`
	Connected     bool   `json:"connected" doc:"There is a session with the SMSC (SMPP)."`
	Users         int    `json:"users" doc:"Users who have it on."`
	Sessions      int    `json:"sessions" doc:"IMAP connections."`
	Logins        uint64 `json:"logins" doc:"IMAP logins."`
	LoginsRefused uint64 `json:"logins_refused"`
	Requests      uint64 `json:"requests" doc:"SMS from phones: on, off, status."`
	Answered      uint64 `json:"answered" doc:"STATUS SMS sent."`
	Sent          uint64 `json:"sent" doc:"SYNC SMS sent."`
	Lost          uint64 `json:"lost" doc:"SMS given up: the SMSC did not take them."`
	Waiting       int    `json:"waiting" doc:"Phones to be told, now or when the SMSC can be reached."`
}

// MailboxVisual is the visual voicemail of a user.
type MailboxVisual struct {
	Active  bool      `json:"active"`
	Since   time.Time `json:"since" doc:"When it was turned on or off."`
	Number  string    `json:"number" doc:"The phone's number, without the +."`
	Client  string    `json:"client" doc:"What the phone calls its program."`
	Version int       `json:"version" doc:"Of the protocol: 11 is 1.1."`
}

// Mailbox is one mailbox.
type Mailbox struct {
	ID          string         `json:"id"`
	Home        string         `json:"home" doc:"The identity the mailbox was made with."`
	Identities  []string       `json:"identities" nullable:"false" doc:"All identities that lead to it."`
	Created     time.Time      `json:"created"`
	NewMessages int            `json:"new_messages"`
	OldMessages int            `json:"old_messages"`
	OwnGreeting bool           `json:"own_greeting"`
	PINSet      bool           `json:"pin_set"`
	Visual      *MailboxVisual `json:"visual,omitempty" doc:"Visual voicemail; missing when the user's phone never asked for it."`
}

// MailboxMessage is one message.
type MailboxMessage struct {
	ID       string    `json:"id"`
	From     string    `json:"from" doc:"The caller; empty when withheld or not known."`
	Withheld bool      `json:"withheld"`
	To       string    `json:"to" doc:"The identity that was called."`
	Reason   string    `json:"reason" doc:"Why the call was forwarded, TS 24.604 4.5.2.6.2.2: 302 always, 404 not registered, 408 no answer, 480 and 487 deflected, 486 busy, 503 not reachable."`
	Received time.Time `json:"received"`
	Seconds  float64   `json:"seconds"`
	New      bool      `json:"new"`
}

// MailboxDetail is a mailbox with its messages.
type MailboxDetail struct {
	Mailbox
	Messages []MailboxMessage `json:"messages" nullable:"false" doc:"The oldest first."`
}

// Voicemail serves the voicemail server's data. Service may be nil when only the
// API description is needed.
type Voicemail struct {
	Version, BuildDate string
	StartedAt          time.Time
	SIP                *transport.Server
	Service            *voicemail.Service
	Diameter           *diameter.Pool // nil when hss is off
	Listening          bool
	Logs               *logs.Ring
	Settings           *config.Manager
}

func (p Voicemail) status() VoicemailStatus {
	s := VoicemailStatus{Role: "voicemail", Version: p.Version, BuildDate: p.BuildDate, StartedAt: p.StartedAt, Listening: p.Listening}
	if p.SIP != nil {
		c := &p.SIP.Counters
		s.SIPListen = p.SIP.Addr().String()
		s.SIP = SIPCounters{c.UDPMessages.Load(), c.TCPMessages.Load(), c.ParseErrors.Load(), c.TCPRefused.Load(), c.TCPOpen.Load()}
	}
	if v := p.Service; v != nil {
		c := &v.Counters
		s.SMS = VoicemailSMS(v.SMS())
		s.Visual = VoicemailVisual(v.Visual())
		s.Mailboxes, s.Messages = v.Store().Totals()
		s.Active, s.Subscribed = v.Active()
		s.Calls, s.Refused, s.Recorded, s.TooShort, s.Full, s.NotSaved = c.Calls.Load(), c.Refused.Load(), c.Recorded.Load(), c.TooShort.Load(), c.Full.Load(), c.NotSaved.Load()
		s.Logins, s.WrongPIN, s.Blocked, s.Expired = c.Logins.Load(), c.WrongPIN.Load(), c.Blocked.Load(), c.Expired.Load()
	}
	s.Diameter = diameterPeers(p.Diameter)
	return s
}

func (p Voicemail) mailbox(b mailbox.Box, list []mailbox.Message) MailboxDetail {
	d := MailboxDetail{Mailbox: Mailbox{ID: b.ID, Home: b.Home, Identities: append([]string{}, b.Identities...), Created: b.Created,
		OwnGreeting: b.Greeting, PINSet: b.HasPIN()}, Messages: []MailboxMessage{}}
	if v := b.Visual; v != nil {
		d.Visual = &MailboxVisual{v.Active, v.Since, v.Number, v.Client, v.Version}
	}
	for _, m := range list {
		if m.New {
			d.NewMessages++
		} else {
			d.OldMessages++
		}
		d.Messages = append(d.Messages, MailboxMessage{ID: m.ID, From: m.From, Withheld: m.Withheld, To: m.To, Reason: m.Reason,
			Received: m.Received, Seconds: m.Length.Seconds(), New: m.New})
	}
	return d
}

// Metrics writes Prometheus text.
func (p Voicemail) Metrics(w io.Writer) {
	s := p.status()
	one := func(name, kind, help string, v any) {
		fmt.Fprintf(w, "# HELP voicemail_%s %s\n# TYPE voicemail_%s %s\nvoicemail_%s %v\n", name, help, name, kind, name, v)
	}
	fmt.Fprintf(w, "# HELP voicemail_build_info Build information.\n# TYPE voicemail_build_info gauge\nvoicemail_build_info{version=%q} 1\n", s.Version)
	one("mailboxes", "gauge", "Mailboxes.", s.Mailboxes)
	one("messages", "gauge", "Messages kept.", s.Messages)
	one("calls", "gauge", "Calls in progress.", s.Active)
	one("subscriptions", "gauge", "Phones subscribed to message waiting.", s.Subscribed)
	one("calls_total", "counter", "Calls answered.", s.Calls)
	one("refused_total", "counter", "Requests answered with an error.", s.Refused)
	one("recorded_total", "counter", "Messages recorded.", s.Recorded)
	one("too_short_total", "counter", "Callers who left no message.", s.TooShort)
	one("full_total", "counter", "Callers who found the mailbox full.", s.Full)
	one("not_saved_total", "counter", "Recordings that could not be written.", s.NotSaved)
	one("logins_total", "counter", "Users who opened their mailbox.", s.Logins)
	one("wrong_pin_total", "counter", "Wrong PINs.", s.WrongPIN)
	one("blocked_total", "counter", "Wrong PINs of a blocked mailbox or caller.", s.Blocked)
	one("expired_total", "counter", "Messages deleted after messages.keep_days.", s.Expired)
	one("sms_sent_total", "counter", "Message waiting SMS sent.", s.SMS.Sent)
	one("sms_refused_total", "counter", "Message waiting SMS the SMSC did not take.", s.SMS.Refused)
	one("sms_waiting", "gauge", "Users to be told by SMS.", s.SMS.Waiting)
	one("visual_users", "gauge", "Users with visual voicemail on.", s.Visual.Users)
	one("imap_sessions", "gauge", "IMAP connections.", s.Visual.Sessions)
	one("imap_logins_total", "counter", "IMAP logins.", s.Visual.Logins)
	one("imap_logins_refused_total", "counter", "IMAP logins refused.", s.Visual.LoginsRefused)
	one("visual_requests_total", "counter", "Visual voicemail SMS from phones.", s.Visual.Requests)
	one("visual_answered_total", "counter", "STATUS SMS sent.", s.Visual.Answered)
	one("visual_sent_total", "counter", "SYNC SMS sent.", s.Visual.Sent)
	one("visual_lost_total", "counter", "Visual voicemail SMS the SMSC did not take.", s.Visual.Lost)
	one("visual_waiting", "gauge", "Phones to be told by SYNC SMS.", s.Visual.Waiting)
	connected := 0
	if p.Service != nil && p.Service.SMSCConnected() {
		connected = 1
	}
	one("smsc_connected", "gauge", "Session with the SMSC (SMPP).", connected)
	diameterMetrics(w, s.Diameter)
}

func diameterMetrics(w io.Writer, peers []DiameterPeer) {
	fmt.Fprintf(w, "# HELP voicemail_diameter_open Diameter connections open.\n# TYPE voicemail_diameter_open gauge\n")
	for _, d := range peers {
		open := 0
		if d.State == diameter.StateOpen.String() {
			open = 1
		}
		fmt.Fprintf(w, "voicemail_diameter_open{peer=%q} %d\n", d.Name, open)
	}
}

func mailboxError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, mailbox.ErrNotFound):
		return huma.Error404NotFound("no such mailbox or message; it may have been deleted meanwhile")
	case errors.Is(err, voicemail.ErrUnknownUser):
		return huma.Error404NotFound("the HSS has no such subscriber")
	}
	return huma.Error500InternalServerError(err.Error())
}

type mailboxPath struct {
	ID string `path:"id" doc:"The id of a mailbox in the list."`
}

type messagePath struct {
	ID      string `path:"id" doc:"The id of a mailbox in the list."`
	Message string `path:"message" doc:"The id of a message in the mailbox."`
}

// Register adds the operations.
func (p Voicemail) Register(a huma.API) {
	describe := func(text string) func(*huma.Operation) { return func(o *huma.Operation) { o.Description = text } }
	huma.Get(a, mgmt.BasePath+"/health", func(context.Context, *struct{}) (*struct{ Body Health }, error) {
		return &struct{ Body Health }{Health{Status: "ok"}}, nil
	}, describe("Answers when the program runs."))
	huma.Get(a, mgmt.BasePath+"/status", func(context.Context, *struct{}) (*struct{ Body VoicemailStatus }, error) {
		return &struct{ Body VoicemailStatus }{p.status()}, nil
	}, describe("State and counters."))
	huma.Get(a, mgmt.BasePath+"/logs", func(context.Context, *struct{}) (*struct{ Body []LogLine }, error) {
		return &struct{ Body []LogLine }{logLines(p.Logs)}, nil
	}, describe("The last log records, up to log.recent."))
	registerSettings(a, p.Settings)

	// Every operation on mailboxes needs the service.
	store := func() (*mailbox.Store, error) {
		if p.Service == nil {
			return nil, huma.Error503ServiceUnavailable("not running")
		}
		return p.Service.Store(), nil
	}
	do := func(f func(*mailbox.Store) error) (*struct{}, error) {
		s, err := store()
		if err != nil {
			return nil, err
		}
		return nil, mailboxError(f(s))
	}
	base := mgmt.BasePath + "/mailboxes"
	huma.Get(a, base, func(context.Context, *struct{}) (*struct{ Body []Mailbox }, error) {
		s, err := store()
		if err != nil {
			return nil, err
		}
		out := []Mailbox{}
		for _, b := range s.Boxes() {
			if b, list, err := s.Get(b.ID); err == nil {
				out = append(out, p.mailbox(b, list).Mailbox)
			}
		}
		return &struct{ Body []Mailbox }{out}, nil
	}, describe("Every mailbox."))
	huma.Post(a, base, func(ctx context.Context, in *struct {
		Body struct {
			Identity string `json:"identity" doc:"One of the user's public identities." example:"tel:+15550100"`
		}
	}) (*struct{ Body Mailbox }, error) {
		if _, err := store(); err != nil {
			return nil, err
		}
		id, ok := sip.UserKey(in.Body.Identity)
		if !ok {
			return nil, huma.Error422UnprocessableEntity("identity must be a SIP or tel URI")
		}
		b, err := p.Service.Provision(ctx, id)
		if err != nil {
			return nil, mailboxError(err)
		}
		_, list, _ := p.Service.Store().Get(b.ID)
		return &struct{ Body Mailbox }{p.mailbox(b, list).Mailbox}, nil
	}, describe("Makes the mailbox of a user, or returns it when there is one."))
	huma.Get(a, base+"/{id}", func(_ context.Context, in *mailboxPath) (*struct{ Body MailboxDetail }, error) {
		s, err := store()
		if err != nil {
			return nil, err
		}
		b, list, err := s.Get(in.ID)
		if err != nil {
			return nil, mailboxError(err)
		}
		return &struct{ Body MailboxDetail }{p.mailbox(b, list)}, nil
	}, describe("A mailbox with the list of its messages."))
	huma.Delete(a, base+"/{id}", func(_ context.Context, in *mailboxPath) (*struct{}, error) {
		return do(func(s *mailbox.Store) error { return s.DeleteBox(in.ID) })
	}, describe("Deletes a mailbox with its messages, greeting and PIN, for good. Do this when a subscriber leaves."))
	huma.Delete(a, base+"/{id}/pin", func(_ context.Context, in *mailboxPath) (*struct{}, error) {
		return do(func(s *mailbox.Store) error { return s.SetPIN(in.ID, "") })
	}, describe("Removes the PIN. The user sets a new one from their own phone."))
	huma.Delete(a, base+"/{id}/visual", func(_ context.Context, in *mailboxPath) (*struct{}, error) {
		if _, err := store(); err != nil {
			return nil, err
		}
		return nil, mailboxError(p.Service.StopVisual(in.ID))
	}, describe("Turns visual voicemail off and makes the phone's password worthless, as for a lost phone. A phone with the user's SIM can turn it on again."))
	huma.Delete(a, base+"/{id}/greeting", func(_ context.Context, in *mailboxPath) (*struct{}, error) {
		return do(func(s *mailbox.Store) error { return s.DeleteGreeting(in.ID) })
	}, describe("Goes back to the standard greeting."))
	huma.Delete(a, base+"/{id}/messages/{message}", func(_ context.Context, in *messagePath) (*struct{}, error) {
		return do(func(s *mailbox.Store) error { return s.Delete(in.ID, in.Message) })
	}, describe("Deletes a message for good."))
	huma.Get(a, base+"/{id}/messages/{message}/audio", func(_ context.Context, in *messagePath) (*huma.StreamResponse, error) {
		s, err := store()
		if err != nil {
			return nil, err
		}
		if !p.Listening {
			return nil, huma.Error403Forbidden("api_listening is off")
		}
		clip, err := s.Audio(in.ID, in.Message)
		if err != nil {
			return nil, mailboxError(err)
		}
		b := mixer.WAVHeader(len(clip))
		for _, v := range clip {
			b = binary.LittleEndian.AppendUint16(b, uint16(v))
		}
		return &huma.StreamResponse{Body: func(c huma.Context) {
			r, w := humago.Unwrap(c)
			w.Header().Set("Content-Type", "audio/wav")
			w.Header().Set("Cache-Control", "no-store") // no copies in the browser
			// Players ask for parts of it (Range).
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
		}}, nil
	}, describe("What a message says (WAV). Only when api_listening is on; it does not make the message an old one."), func(o *huma.Operation) {
		o.Responses = map[string]*huma.Response{"200": {Description: "The recording.",
			Content: map[string]*huma.MediaType{"audio/wav": {Schema: &huma.Schema{Type: "string", Format: "binary"}}}}}
	})
}
