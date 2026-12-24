package sh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

// Sender sends a request and waits for its answer; diameter.Pool is one.
type Sender interface {
	Request(ctx context.Context, m *codec.Message) (*codec.Message, error)
}

// Config holds the settings. Every field but Origin.DestinationHost is
// required.
type Config struct {
	Origin
	// AnswerTimeout is the longest wait for an answer; a caller's context
	// may end it sooner.
	AnswerTimeout time.Duration
}

// Validate reports every problem at once.
func (c Config) Validate() error {
	var errs []error
	if c.Host == "" || c.Realm == "" || c.DestinationRealm == "" {
		errs = append(errs, errors.New("origin host and realm and the destination realm are required"))
	}
	if c.AnswerTimeout <= 0 {
		errs = append(errs, errors.New("answer timeout must be positive"))
	}
	return errors.Join(errs...)
}

// ErrNoAnswer means the HSS gave no answer: no peer open, a timeout, or the
// request not delivered.
var ErrNoAnswer = errors.New("sh: no answer from the HSS")

// Error is an answer other than DIAMETER_SUCCESS.
type Error struct {
	Op     string // UDR, PUR, SNR
	Result Result
}

func (e *Error) Error() string {
	return fmt.Sprintf("sh: %s answered %s%s", e.Op, e.Result, meaning(e.Result))
}

// IsResult reports whether err is an Sh answer with experimental result c.
func IsResult(err error, c uint32) bool {
	var e *Error
	return errors.As(err, &e) && e.Result.Is(c)
}

func meaning(r Result) string {
	if !r.Experimental {
		return ""
	}
	if s, ok := map[uint32]string{
		ErrorUserUnknown:           "DIAMETER_ERROR_USER_UNKNOWN",
		ErrorIdentitiesDontMatch:   "DIAMETER_ERROR_IDENTITIES_DONT_MATCH",
		ErrorTooMuchData:           "DIAMETER_ERROR_TOO_MUCH_DATA",
		ErrorFeatureUnsupported:    "DIAMETER_ERROR_FEATURE_UNSUPPORTED",
		ErrorUserDataNotRecognized: "DIAMETER_ERROR_USER_DATA_NOT_RECOGNIZED",
		ErrorOperationNotAllowed:   "DIAMETER_ERROR_OPERATION_NOT_ALLOWED",
		ErrorCannotBeRead:          "DIAMETER_ERROR_USER_DATA_CANNOT_BE_READ (is this AS's realm authorized in the HSS?)",
		ErrorCannotBeModified:      "DIAMETER_ERROR_USER_DATA_CANNOT_BE_MODIFIED (is this AS's realm authorized in the HSS?)",
		ErrorCannotBeNotified:      "DIAMETER_ERROR_USER_DATA_CANNOT_BE_NOTIFIED (is this AS's realm authorized in the HSS?)",
		ErrorOutOfSync:             "DIAMETER_ERROR_TRANSPARENT_DATA_OUT_OF_SYNC",
		ErrorSubsDataAbsent:        "DIAMETER_ERROR_SUBS_DATA_ABSENT",
		UserDataNotAvailable:       "DIAMETER_USER_DATA_NOT_AVAILABLE",
		PriorUpdateInProgress:      "DIAMETER_PRIOR_UPDATE_IN_PROGRESS",
	}[r.Code]; ok {
		return " " + s
	}
	return ""
}

// Notify is told of a Sh-Notif: the user it names and its data. It returns
// the result for the PNA (TS 29.328 table 6.1.4.1.1), e.g.
// DIAMETER_ERROR_NO_SUBSCRIPTION_TO_DATA. It runs on the peer's handler and
// must not block.
type Notify func(user string, data ShData) Result

// Client sends the Sh requests of an AS and answers the HSS's Sh-Notif.
type Client struct {
	cfg    Config
	send   Sender
	log    *slog.Logger
	notify Notify
}

// New creates a Client. Attach must be called before the first request.
func New(cfg Config, log *slog.Logger) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("sh: %w", err)
	}
	return &Client{cfg: cfg, log: log}, nil
}

// Attach sets the way to the HSS.
func (c *Client) Attach(s Sender) { c.send = s }

// OnNotify sets the receiver of Sh-Notif. Set it before the peers start.
func (c *Client) OnNotify(f Notify) { c.notify = f }

func (c *Client) exchange(ctx context.Context, op string, req *codec.Message) (*codec.Message, error) {
	if c.send == nil {
		return nil, ErrNoAnswer
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.AnswerTimeout)
	defer cancel()
	ans, err := c.send.Request(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNoAnswer, op, err)
	}
	if r := ResultOf(ans); !r.Success() {
		return ans, &Error{Op: op, Result: r}
	}
	return ans, nil
}

// repository reads serviceIndication from the User-Data of an answer. An
// answer without User-Data, without that RepositoryData or without its
// ServiceData means no data (TS 29.328 §6.1.1.1 step 5; §6.1.3.1 step 10).
func repository(ans *codec.Message, serviceIndication string) (Repository, bool, error) {
	ud := UserData(ans)
	if len(ud) == 0 {
		return Repository{ServiceIndication: serviceIndication}, false, nil
	}
	sd, err := ParseShData(ud)
	if err != nil {
		return Repository{}, false, err
	}
	r, ok := sd.Find(serviceIndication)
	if !ok {
		return Repository{ServiceIndication: serviceIndication}, false, nil
	}
	return r, r.ServiceData != nil, nil
}

// Read is Sh-Pull of a user's repository data (TS 29.328 §6.1.1). found is
// false when the HSS has none.
func (c *Client) Read(ctx context.Context, user, serviceIndication string) (r Repository, found bool, err error) {
	ans, err := c.exchange(ctx, "UDR", NewUDR(c.cfg.Origin, user, serviceIndication))
	if err != nil {
		return Repository{}, false, err
	}
	return repository(ans, serviceIndication)
}

// Belongs reports whether the private identity impi belongs to the public
// identity user (NewBelongs). It rests on the HSS doing the check: one that
// ignored the User-Name would say yes for everyone.
func (c *Client) Belongs(ctx context.Context, user, impi string) (bool, error) {
	_, err := c.exchange(ctx, "UDR", NewBelongs(c.cfg.Origin, user, impi))
	if IsResult(err, ErrorIdentitiesDontMatch) {
		return false, nil
	}
	return err == nil, err
}

// Identities returns all public identities of the subscriber that user belongs
// to, as the HSS has them. A user the HSS does not know gives an *Error with
// ErrorUserUnknown.
func (c *Client) Identities(ctx context.Context, user string) ([]string, error) {
	ans, err := c.exchange(ctx, "UDR", NewIdentities(c.cfg.Origin, user))
	if err != nil {
		return nil, err
	}
	sd, err := ParseShData(UserData(ans))
	return sd.Public, err
}

// Update is Sh-Update (TS 29.328 §6.1.2). r.SequenceNumber is 0 for new data,
// else NextSequence of the number read; r.ServiceData nil removes the data. A
// stale number gives an *Error with ErrorOutOfSync.
func (c *Client) Update(ctx context.Context, user string, r Repository) error {
	doc, err := EncodeUpdate(r)
	if err != nil {
		return err
	}
	_, err = c.exchange(ctx, "PUR", NewPUR(c.cfg.Origin, user, doc))
	return err
}

// Subscription is the answer to a subscription.
type Subscription struct {
	Expires time.Time // zero: no end (TS 29.328 §6.1.3.1 step 4)
	Data    Repository
	Found   bool // Data holds the user's data (only when it was asked for)
}

// Subscribe is Sh-Subs-Notif to changes of the repository data (TS 29.328
// §6.1.3). expiry zero asks for no end; sendData asks for the data with the
// answer. The HSS refuses absent data with ErrorSubsDataAbsent (step 5).
func (c *Client) Subscribe(ctx context.Context, user, serviceIndication string, expiry time.Time, sendData bool) (Subscription, error) {
	ans, err := c.exchange(ctx, "SNR", NewSNR(c.cfg.Origin, user, serviceIndication, true, expiry, sendData))
	if err != nil {
		return Subscription{}, err
	}
	var s Subscription
	s.Expires, _ = ExpiryTime(ans)
	if sendData {
		if s.Data, s.Found, err = repository(ans, serviceIndication); err != nil {
			return Subscription{}, err
		}
	}
	return s, nil
}

// Unsubscribe ends a subscription (TS 29.328 §6.1.3, Subs-Req-Type 1).
func (c *Client) Unsubscribe(ctx context.Context, user, serviceIndication string) error {
	_, err := c.exchange(ctx, "SNR", NewSNR(c.cfg.Origin, user, serviceIndication, false, time.Time{}, false))
	return err
}

// Handle answers a Push-Notification-Request; it is a
// diameter.RequestHandler. Other requests get nil (the peer then answers
// DIAMETER_UNABLE_TO_COMPLY).
func (c *Client) Handle(req *codec.Message) *codec.Message {
	if req.Header.AppID != AppID || req.Header.CommandCode != CmdPushNotification {
		return nil
	}
	answer := func(r Result) *codec.Message { return NewPNA(req, r, c.cfg.Host, c.cfg.Realm) }
	p, err := ReadPNR(req)
	if err != nil {
		c.log.Warn("sh notification not understood", "err", err)
		return answer(Result{Code: codec.DiameterUnableToComply})
	}
	data, err := ParseShData(p.Data)
	if err != nil {
		// TS 29.328 table 6.1.4.1.1 — not recognized.
		c.log.Warn("sh notification data not recognized", "user", p.User, "err", err)
		return answer(Result{Code: ErrorUserDataNotRecognized, Experimental: true})
	}
	if c.notify == nil || p.MSISDN {
		// This AS subscribes by IMS Public User Identity only.
		c.log.Warn("sh notification without a subscription", "user", p.User, "msisdn", p.MSISDN)
		return answer(Result{Code: ErrorNoSubscriptionToData, Experimental: true})
	}
	return answer(c.notify(p.User, data))
}
