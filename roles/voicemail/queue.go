package voicemail

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/smpp"
)

// SMSCSettings are the connection to the SMSC, and what happens to an SMS it does
// not take.
type SMSCSettings struct {
	smpp.Config
	Retry time.Duration // when the SMSC is not reached or has no room
	Tries int           // refusals of that kind before giving up
}

func (s SMSCSettings) validate() error {
	err := s.Config.Validate()
	if s.Retry < time.Second || s.Tries < 1 {
		err = errors.Join(err, errors.New("the SMS retry interval must be at least 1s, the tries at least 1"))
	}
	return err
}

// queue is the users an SMS is due for, one notice each.
type queue struct {
	set   SMSCSettings
	delay time.Duration // changes within this time make one SMS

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

func newQueue(set SMSCSettings, delay time.Duration) *queue {
	return &queue{set: set, delay: delay, due: map[string]*notice{}, wake: make(chan struct{}, 1)}
}

// changed is called when a mailbox's messages changed. The store's lock is
// held: it only takes a note.
func (q *queue) changed(identities []string) {
	if len(identities) == 0 {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if n := q.due[identities[0]]; n != nil {
		n.identities = identities
		return // it will tell the newest state
	}
	q.put(&notice{at: time.Now().Add(q.delay), identities: identities})
}

// put runs with the lock held.
func (q *queue) put(n *notice) {
	q.due[n.identities[0]] = n
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// next takes the notice that is due, or tells how long until there is one.
func (q *queue) next() (*notice, time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var first *notice
	for _, n := range q.due {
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
	delete(q.due, first.identities[0])
	return first, 0
}

func (q *queue) waiting() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.due)
}

// run hands each notice to tell when it is due, until ctx ends.
func (q *queue) run(ctx context.Context, tell func(context.Context, *notice)) {
	for {
		n, wait := q.next()
		if n != nil {
			tell(ctx, n)
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-q.wake:
			timer.Stop()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// again puts a notice off by d, unless there was a change meanwhile.
func (q *queue) again(n *notice, d time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if o := q.due[n.identities[0]]; o != nil {
		o.tries = n.tries
		return
	}
	n.at = time.Now().Add(d)
	q.put(n)
}

// result is what became of an SMS.
type result int

const (
	sent    result = iota
	later          // the notice is put off
	refused        // for good: not again until the next change
)

// sort decides what an SMS's error means, and counts.
func (q *queue) sort(ctx context.Context, n *notice, err error) result {
	var status smpp.StatusError
	answered := errors.As(err, &status)
	switch {
	case err == nil:
		q.Sent.Add(1)
		return sent
	case ctx.Err() != nil: // told at the next start
		return later
	case !answered || temporary(status) && n.tries+1 < q.set.Tries:
		if answered {
			n.tries++
		}
		q.again(n, q.set.Retry)
		return later
	}
	q.Refused.Add(1)
	return refused
}

// temporary: the SMSC has no room now (SMPP v3.4 §5.1.3).
func temporary(s smpp.StatusError) bool {
	return slices.Contains([]uint32{smpp.StatusSystemError, smpp.StatusQueueFull, smpp.StatusThrottled}, uint32(s))
}
