package store

import (
	"context"
	"sync"
	"time"

	"vectorcore-tas/internal/sh"
)

// MemoryHSS is an HSS in memory for tests: repository data per identity with
// the Sequence Number rules of TS 29.328 §6.1.2.1 step 6 and the
// subscription rule of §6.1.3.1 step 5 (no subscription to absent data).
type MemoryHSS struct {
	Mu     sync.Mutex
	Data   map[string]sh.Repository // by identity
	Subs   map[string]int           // subscriptions made, by identity
	Reads  int
	Down   bool      // every Read answers sh.ErrNoAnswer
	Expiry time.Time // the Expiry-Time of subscriptions; zero: none
}

// NewMemoryHSS returns an empty MemoryHSS.
func NewMemoryHSS() *MemoryHSS {
	return &MemoryHSS{Data: map[string]sh.Repository{}, Subs: map[string]int{}}
}

// Read is Sh-Pull.
func (f *MemoryHSS) Read(_ context.Context, user, _ string) (sh.Repository, bool, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Reads++
	if f.Down {
		return sh.Repository{}, false, sh.ErrNoAnswer
	}
	r, ok := f.Data[user]
	return r, ok, nil
}

// Update is Sh-Update.
func (f *MemoryHSS) Update(_ context.Context, user string, r sh.Repository) error {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	// What the real client would refuse to send is refused here too.
	if _, err := sh.EncodeUpdate(r); err != nil {
		return err
	}
	outOfSync := &sh.Error{Op: "PUR", Result: sh.Result{Code: sh.ErrorOutOfSync, Experimental: true}}
	cur, ok := f.Data[user]
	switch {
	case !ok && r.SequenceNumber != 0, ok && (r.SequenceNumber == 0 || r.SequenceNumber != sh.NextSequence(cur.SequenceNumber)):
		return outOfSync
	case r.ServiceData == nil:
		delete(f.Data, user)
	default:
		f.Data[user] = r
	}
	return nil
}

// Subscribe is Sh-Subs-Notif.
func (f *MemoryHSS) Subscribe(_ context.Context, user, _ string, _ time.Time, _ bool) (sh.Subscription, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	r, ok := f.Data[user]
	if !ok {
		return sh.Subscription{}, &sh.Error{Op: "SNR", Result: sh.Result{Code: sh.ErrorSubsDataAbsent, Experimental: true}}
	}
	f.Subs[user]++
	return sh.Subscription{Data: r, Found: true, Expires: f.Expiry}, nil
}

// Unsubscribe ends a subscription.
func (f *MemoryHSS) Unsubscribe(context.Context, string, string) error { return nil }

// Set is a change made in the HSS by someone else (the next Sequence Number).
func (f *MemoryHSS) Set(user string, doc []byte) sh.Repository {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	cur, ok := f.Data[user]
	r := sh.Repository{ServiceIndication: si, ServiceData: doc}
	if ok {
		r.SequenceNumber = sh.NextSequence(cur.SequenceNumber)
	}
	f.Data[user] = r
	return r
}
