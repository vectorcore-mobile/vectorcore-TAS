package ua

import (
	"sync"
	"time"
)

// Loop runs functions one after the other. Everything that belongs together (a
// conference, its calls and subscriptions) uses one Loop and needs no locks.
type Loop struct {
	mu      sync.Mutex
	queue   []func()
	wake    chan struct{}
	stopped bool
}

// NewLoop starts a Loop.
func NewLoop() *Loop {
	l := &Loop{wake: make(chan struct{}, 1)}
	go l.run()
	return l
}

func (l *Loop) run() {
	for range l.wake {
		for {
			l.mu.Lock()
			if len(l.queue) == 0 {
				stopped := l.stopped
				l.mu.Unlock()
				if stopped {
					return
				}
				break
			}
			f := l.queue[0]
			l.queue = l.queue[1:]
			l.mu.Unlock()
			f()
		}
	}
}

func (l *Loop) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Post adds a function to run. It reports false, and does not run it, after Stop.
func (l *Loop) Post(f func()) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return false
	}
	l.queue = append(l.queue, f)
	l.signal()
	return true
}

// After posts f later. A stopped timer's f does not run, even if it was
// already due, when Stop is called on the loop.
func (l *Loop) After(d time.Duration, f func()) *Timer {
	t := &Timer{}
	t.t = time.AfterFunc(d, func() {
		l.Post(func() {
			if !t.stopped {
				t.stopped = true
				f()
			}
		})
	})
	return t
}

// Stop ends the Loop after what was posted before.
func (l *Loop) Stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
	l.signal()
}

// Timer is a timer of a Loop. Use it on the loop only.
type Timer struct {
	t       *time.Timer
	stopped bool
}

// Stop stops the timer. A nil Timer is allowed.
func (t *Timer) Stop() {
	if t != nil && !t.stopped {
		t.stopped = true
		t.t.Stop()
	}
}
