// Package store keeps each user's supplementary service settings in the HSS,
// as Sh repository data (docs/plans/m2-sh.md; operator decisions 2026-12-22).
//
// TS 29.364 §5: with AS interoperability "the Service Data attached to a user
// shall be stored in the HSS", under Service-Indication "MMTEL-Services"
// (§7.2.0) as one MMTelServices document (§7.2.1). The settings are handed
// to the rest of the TAS as a simservs document (TS 24.623 §6.2); the
// translation is roles/tas/simservs (FromMMTel, Put, DeleteCDIV).
//
// TS 29.364 §8.1: after a change the AS updates the HSS (Sh-Update); after a
// download it "should subscribe" (Sh-Subs-Notif) and then follows Sh-Notif;
// "HSS and AS shall use Sequence Number information to ensure data
// synchronization". A user's data is kept here once subscribed to, and
// Sh-Notif replaces it. A user with no data is not kept (decision 7): the HSS
// refuses a subscription to absent data (TS 29.328 §6.1.3.1 step 5), so it
// could not say when the data appears.
package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/sh"
	"vectorcore-tas/roles/tas/simservs"
)

// Errors.
var (
	ErrNotFound = errors.New("store: no settings for this user")
	// ErrPrecondition: the entity tag given does not match the stored one
	// (RFC 4825 §7.11 uses If-Match for conditional changes), or the HSS
	// answered DIAMETER_ERROR_TRANSPARENT_DATA_OUT_OF_SYNC (another writer
	// came first, TS 29.328 §6.1.2.1).
	ErrPrecondition = errors.New("store: entity tag does not match")
	// ErrUnavailable: the HSS could not be asked (decision 2).
	ErrUnavailable = errors.New("store: the HSS cannot be reached")
	// ErrUnknownUser: the HSS does not know the identity (DIAMETER_ERROR_USER_UNKNOWN).
	ErrUnknownUser = errors.New("store: the HSS does not know this identity")
	// ErrNotAuthorized and ErrOtherServices come from simservs.Put.
	ErrNotAuthorized = simservs.ErrNotAuthorized
	ErrOtherServices = simservs.ErrOtherServices
)

// HSS is what the store needs of the Sh client (*sh.Client).
type HSS interface {
	Read(ctx context.Context, user, serviceIndication string) (sh.Repository, bool, error)
	Update(ctx context.Context, user string, r sh.Repository) error
	Subscribe(ctx context.Context, user, serviceIndication string, expiry time.Time, sendData bool) (sh.Subscription, error)
	Unsubscribe(ctx context.Context, user, serviceIndication string) error
}

// Doc is one user's settings.
type Doc struct {
	User string // the key (see Key)
	// XML is a simservs document with the user's settings for the services
	// the TAS stores (simservs.FromMMTel); nil when there are none.
	XML      []byte
	Operator simservs.Operator // the operator part of CDIV (TS 29.364 §7.2.8.2)
	// Barring are the operator parts of barring (TS 29.364 §7.2.11.2).
	Barring simservs.BarringOperators
	// CWNotifyCaller is the CW operator option (simservs.MMTel).
	CWNotifyCaller *bool
	ETag           string // the HSS Sequence Number
}

const si = simservs.ServiceIndication

// entry is a user's data held while subscribed to.
type entry struct {
	identity string // the identity subscribed with
	seq      uint16
	doc      []byte    // the MMTelServices document
	expires  time.Time // the subscription's end; zero: none
}

// Store reads and writes the settings in the HSS.
type Store struct {
	hss HSS
	log *slog.Logger
	// authorizeAbsent is mmtel.cdiv.authorized_when_absent (decision 1a);
	// barringAbsent mmtel.barring.authorized_when_absent (m2.4 decision 7).
	authorizeAbsent, barringAbsent atomic.Bool
	now                            func() time.Time

	mu          sync.Mutex
	held        map[string]*entry // by Key
	subscribing map[string]bool
	wg          sync.WaitGroup
}

// New makes a store on hss. authorizeAbsent is
// mmtel.cdiv.authorized_when_absent.
func New(hss HSS, authorizeAbsent bool, log *slog.Logger) *Store {
	s := &Store{hss: hss, log: log, now: time.Now, held: map[string]*entry{}, subscribing: map[string]bool{}}
	s.authorizeAbsent.Store(authorizeAbsent)
	return s
}

// SetAuthorizeAbsent changes mmtel.cdiv.authorized_when_absent.
func (s *Store) SetAuthorizeAbsent(v bool) { s.authorizeAbsent.Store(v) }

// AuthorizeAbsent is mmtel.cdiv.authorized_when_absent.
func (s *Store) AuthorizeAbsent() bool { return s.authorizeAbsent.Load() }

// SetBarringAuthorizeAbsent changes mmtel.barring.authorized_when_absent.
func (s *Store) SetBarringAuthorizeAbsent(v bool) { s.barringAbsent.Store(v) }

// BarringAuthorizeAbsent is mmtel.barring.authorized_when_absent.
func (s *Store) BarringAuthorizeAbsent() bool { return s.barringAbsent.Load() }

// Wait waits for the subscriptions being made in the background (tests,
// shutdown).
func (s *Store) Wait() { s.wg.Wait() }

// Held is the number of users whose data is held (subscribed to).
func (s *Store) Held() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.held)
}

func etag(seq uint16) string { return strconv.Itoa(int(seq)) }

// hssErr maps an Sh error.
func hssErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sh.ErrNoAnswer):
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	case sh.IsResult(err, sh.ErrorOutOfSync):
		return fmt.Errorf("%w: %w", ErrPrecondition, err)
	case sh.IsResult(err, sh.ErrorUserUnknown):
		return fmt.Errorf("%w: %w", ErrUnknownUser, err)
	}
	return fmt.Errorf("store: %w", err)
}

func docOf(key string, mmtel []byte, seq uint16) (Doc, error) {
	m, err := simservs.FromMMTel(mmtel)
	if err != nil {
		return Doc{}, fmt.Errorf("store: the HSS's MMTEL-Services data of %s: %w", key, err)
	}
	return Doc{User: key, XML: m.Simservs, Operator: m.Operator, Barring: m.Barring, CWNotifyCaller: m.CWNotifyCaller, ETag: etag(seq)}, nil
}

// Get returns a user's settings. user is a public user identity (the served
// user, or one given to the API); Identity and Key are taken from it. With no
// data in the HSS it returns ErrNotFound.
func (s *Store) Get(ctx context.Context, user string) (Doc, error) {
	id, key, err := names(user)
	if err != nil {
		return Doc{}, err
	}
	s.mu.Lock()
	e := s.held[key]
	if e != nil && !e.expires.IsZero() && !s.now().Before(e.expires) {
		delete(s.held, key) // the subscription has ended: read again
		e = nil
	}
	if e != nil {
		doc, seq := e.doc, e.seq
		s.mu.Unlock()
		return docOf(key, doc, seq)
	}
	s.mu.Unlock()

	r, found, err := s.hss.Read(ctx, id, si)
	if err != nil {
		return Doc{}, hssErr(err)
	}
	if !found {
		return Doc{}, ErrNotFound // not kept (decision 7)
	}
	s.subscribe(id, key)
	return docOf(key, r.ServiceData, r.SequenceNumber)
}

func names(user string) (id, key string, err error) {
	id, ok1 := Identity(user)
	key, ok2 := Key(user)
	if !ok1 || !ok2 {
		return "", "", fmt.Errorf("store: %q is not a SIP or tel URI of a user", user)
	}
	return id, key, nil
}

// subscribe subscribes to the user's data in the background and holds it
// from the answer (Send-Data-Indication), which is newer than any read
// before it. TS 29.364 §8.1 "should subscribe".
func (s *Store) subscribe(id, key string) {
	s.mu.Lock()
	if s.subscribing[key] || s.held[key] != nil {
		s.mu.Unlock()
		return
	}
	s.subscribing[key] = true
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		// No Expiry-Time: an unlimited subscription unless the HSS sets an end
		// (TS 29.328 §6.1.3.1 step 4); after that end the data is read again.
		sub, err := s.hss.Subscribe(context.Background(), id, si, time.Time{}, true)
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.subscribing, key)
		switch {
		case sh.IsResult(err, sh.ErrorSubsDataAbsent):
			return // removed meanwhile
		case err != nil:
			s.log.Warn("sh: subscription failed; the user's settings are read again on the next call", "user", id, "err", err)
			return
		case !sub.Found:
			return
		}
		s.held[key] = &entry{identity: id, seq: sub.Data.SequenceNumber, doc: sub.Data.ServiceData, expires: sub.Expires}
		s.log.Debug("sh: subscribed", "user", id, "sequence", sub.Data.SequenceNumber, "expires", sub.Expires)
	}()
}

// read is Get without the held copy: a write starts from the HSS's data.
func (s *Store) read(ctx context.Context, id string) (sh.Repository, bool, error) {
	r, found, err := s.hss.Read(ctx, id, si)
	return r, found, hssErr(err)
}

// NoData is the entity tag of a user without data: what the user sees then
// (over Ut, the starting document) has one too (RFC 4825 §8.5), and a
// request made with it must succeed while there is still no data. Sequence
// Numbers are decimal, so it never equals one.
const NoData = "none"

// check applies If-Match: "" any; "*" only if the data exists; NoData only
// if it does not; else only that entity tag (RFC 4825 §7.11; the store's
// entity tag is the Sequence Number).
func check(ifMatch string, found bool, seq uint16) error {
	switch {
	case ifMatch == "":
		return nil
	case ifMatch == NoData:
		if found {
			return ErrPrecondition
		}
		return nil
	case !found:
		return ErrPrecondition
	case ifMatch != "*" && ifMatch != etag(seq):
		return ErrPrecondition
	}
	return nil
}

// Put stores a user's simservs document and returns the new entity tag.
// Each service element in it replaces the stored one; communication-diversion,
// communication-waiting and OIR are accepted (ErrOtherServices otherwise;
// docs/plans/m2.2-xcap.md decision 3); a service the operator has not
// authorized gives ErrNotAuthorized (m2-sh decision 8).
func (s *Store) Put(ctx context.Context, user string, simservsDoc []byte, ifMatch string) (string, error) {
	id, key, err := names(user)
	if err != nil {
		return "", err
	}
	cur, found, err := s.read(ctx, id)
	if err != nil {
		return "", err
	}
	if err := check(ifMatch, found, cur.SequenceNumber); err != nil {
		return "", err
	}
	var existing []byte
	if found {
		existing = cur.ServiceData
	}
	doc, err := simservs.Put(existing, simservsDoc,
		simservs.Authorize{CDIV: s.AuthorizeAbsent(), Barring: s.BarringAuthorizeAbsent()})
	if err != nil {
		return "", err
	}
	// TS 29.328 §6.1.2.1: 0 for new data, else n+1.
	seq := uint16(0)
	if found {
		seq = sh.NextSequence(cur.SequenceNumber)
	}
	if err := s.hss.Update(ctx, id, sh.Repository{ServiceIndication: si, SequenceNumber: seq, ServiceData: doc}); err != nil {
		return "", hssErr(err)
	}
	s.mu.Lock()
	e := s.held[key]
	if e != nil {
		e.seq, e.doc = seq, doc
	}
	s.mu.Unlock()
	if e == nil {
		s.subscribe(id, key)
	}
	return etag(seq), nil
}

// Replace stores a simservs document that is the whole of a user's settings
// (a change made over Ut): each service in it is written as by Put, and a
// stored service it does not hold is removed (simservs.Replace). ifMatch is
// as for Put. It returns the new entity tag, NoData when no data is left.
func (s *Store) Replace(ctx context.Context, user string, simservsDoc []byte, ifMatch string) (string, error) {
	id, key, err := names(user)
	if err != nil {
		return "", err
	}
	cur, found, err := s.read(ctx, id)
	if err != nil {
		return "", err
	}
	if err := check(ifMatch, found, cur.SequenceNumber); err != nil {
		return "", err
	}
	var existing []byte
	if found {
		existing = cur.ServiceData
	}
	doc, err := simservs.Replace(existing, simservsDoc, s.AuthorizeAbsent())
	if err != nil {
		return "", err
	}
	switch {
	case !found && doc == nil:
		return NoData, nil
	case found && bytes.Equal(doc, existing):
		return etag(cur.SequenceNumber), nil // nothing changed: nothing written
	}
	// TS 29.328 §6.1.2.1: 0 for new data, else n+1; no ServiceData removes
	// the data (step 6).
	seq := uint16(0)
	if found {
		seq = sh.NextSequence(cur.SequenceNumber)
	}
	if err := s.hss.Update(ctx, id, sh.Repository{ServiceIndication: si, SequenceNumber: seq, ServiceData: doc}); err != nil {
		return "", hssErr(err)
	}
	s.mu.Lock()
	e := s.held[key]
	switch {
	case e != nil && doc == nil:
		delete(s.held, key)
	case e != nil:
		e.seq, e.doc = seq, doc
	}
	s.mu.Unlock()
	if doc == nil {
		return NoData, nil
	}
	if e == nil {
		s.subscribe(id, key)
	}
	return etag(seq), nil
}

// Delete removes a user's CDIV settings, with ifMatch as for Put (decision 9:
// the operator part stays; the data goes only when it holds nothing but what
// the TAS wrote). ErrNotFound when there is nothing to remove.
func (s *Store) Delete(ctx context.Context, user, ifMatch string) error {
	id, key, err := names(user)
	if err != nil {
		return err
	}
	cur, found, err := s.read(ctx, id)
	if err != nil {
		return err
	}
	if err := check(ifMatch, found, cur.SequenceNumber); err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	doc, changed, err := simservs.DeleteCDIV(cur.ServiceData)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if !changed {
		return ErrNotFound
	}
	seq := sh.NextSequence(cur.SequenceNumber)
	// doc nil: no ServiceData, which removes the data (TS 29.328 §6.1.2.1 step 6).
	if err := s.hss.Update(ctx, id, sh.Repository{ServiceIndication: si, SequenceNumber: seq, ServiceData: doc}); err != nil {
		return hssErr(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.held[key]; e != nil {
		if doc == nil {
			delete(s.held, key)
		} else {
			e.seq, e.doc = seq, doc
		}
	}
	return nil
}

// Notify takes an Sh-Notif (TS 29.328 §6.1.4); it is the sh.Notify of the
// Sh client. RepositoryData without ServiceData is removed data
// (§6.1.4.1); DeletedIdentities end what is held for them.
func (s *Store) Notify(user string, data sh.ShData) sh.Result {
	notSubscribed := sh.Result{Code: sh.ErrorNoSubscriptionToData, Experimental: true}
	ok := sh.Result{Code: sh.ResultSuccess}
	key, valid := Key(user)
	if !valid {
		return notSubscribed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range data.Deleted {
		if k, valid := Key(d); valid {
			delete(s.held, k)
		}
	}
	e := s.held[key]
	r, has := data.Find(si)
	switch {
	case e == nil && len(data.Deleted) > 0:
		return ok // the identity's subscription ends with it (TS 29.328 §6.1.4.1)
	case e == nil:
		// TS 29.328 table 6.1.4.1.1 — not subscribed (e.g. after a restart).
		return notSubscribed
	case !has:
		return ok
	case r.ServiceData == nil:
		delete(s.held, key)
		s.log.Info("sh: settings removed in the HSS", "user", user)
	default:
		e.seq, e.doc = r.SequenceNumber, r.ServiceData
		s.log.Info("sh: settings changed in the HSS", "user", user, "sequence", r.SequenceNumber)
	}
	return ok
}

// Identity is the public user identity sent to the HSS for a URI: a SIP URI
// as "sip:<user>@<host>" (host in lower case, no port, parameters or
// headers), a tel URI as for Key. TS 29.328 §7.1: the User Identity is an
// IMS Public User Identity; the HSS matches it against the identities it
// holds.
func Identity(uri string) (string, bool) {
	uri = strings.TrimSpace(uri)
	scheme, rest, ok := strings.Cut(uri, ":")
	if !ok {
		return "", false
	}
	switch strings.ToLower(scheme) {
	case "tel":
		return Key(uri)
	case "sip", "sips":
		user, host, ok := strings.Cut(rest, "@")
		if !ok || user == "" {
			return "", false
		}
		user, _, _ = strings.Cut(user, ";")
		host, _, _ = strings.Cut(host, ";")
		host, _, _ = strings.Cut(host, "?")
		if h, _, ok := strings.Cut(host, ":"); ok && !strings.HasPrefix(host, "[") {
			host = h
		}
		if host == "" {
			return "", false
		}
		return "sip:" + user + "@" + strings.ToLower(host), true
	}
	return "", false
}

// Key returns the key a user's document is stored under, for a public user
// identity (the XCAP User Identity, TS 24.623 §5.2.1; the served user in
// P-Served-User, RFC 5502), or false for a value that is not a SIP, SIPS or
// tel URI.
//
//   - A global telephone number, as a tel URI (RFC 3966) or as a SIP URI whose
//     user part is "+" and digits, gives "tel:+<digits>" (visual separators
//     removed, RFC 3966 §5.1.1).
//   - Any other SIP URI gives "sip:<user>@<host>" (host in lower case, no
//     port, parameters or headers); a local tel URI gives
//     "tel:<number>;phone-context=<context>".
//
// TS 23.228 §4.3.3.2: service data belongs to an alias group of public user
// identities. The HSS keeps repository data per IMS subscriber, so every alias
// reaches the same data (vectorcore-hss; docs/plans/m2-sh.md). Key only names
// the copy held here: the SIP and tel forms of one global number share it.
func Key(uri string) (string, bool) {
	uri = strings.TrimSpace(uri)
	scheme, rest, ok := strings.Cut(uri, ":")
	if !ok {
		return "", false
	}
	switch strings.ToLower(scheme) {
	case "tel":
		num, params, _ := strings.Cut(rest, ";")
		num = strings.Map(func(r rune) rune {
			if strings.ContainsRune("-.()", r) {
				return -1
			}
			return r
		}, num)
		if num == "" {
			return "", false
		}
		if global(num) {
			return "tel:" + num, true
		}
		for p := range strings.SplitSeq(params, ";") {
			if n, v, _ := strings.Cut(p, "="); strings.EqualFold(n, "phone-context") {
				return "tel:" + num + ";phone-context=" + strings.ToLower(v), true
			}
		}
		return "", false // RFC 3966 §5.1.5: a local number needs a phone-context
	case "sip", "sips":
		user, host, ok := strings.Cut(rest, "@")
		if !ok || user == "" {
			return "", false
		}
		if u, _, _ := strings.Cut(user, ";"); global(u) {
			return "tel:" + u, true
		}
		host, _, _ = strings.Cut(host, ";")
		host, _, _ = strings.Cut(host, "?")
		if h, _, ok := strings.Cut(host, ":"); ok && !strings.HasPrefix(host, "[") {
			host = h
		}
		if host == "" {
			return "", false
		}
		return "sip:" + user + "@" + strings.ToLower(host), true
	}
	return "", false
}

// global: "+" followed by digits only.
func global(s string) bool {
	return len(s) > 1 && s[0] == '+' && strings.Trim(s[1:], "0123456789") == ""
}
