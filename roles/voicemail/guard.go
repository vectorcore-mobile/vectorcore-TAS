package voicemail

import (
	"sync"
	"time"
)

// guard blocks a mailbox, and a caller, after too many wrong PINs.
type guard struct {
	after int
	time  time.Duration

	mu    sync.Mutex
	wrong map[string]*attempts
}

type attempts struct {
	n    int
	last time.Time
}

// blocked reports whether one of the keys is blocked. Empty keys do not count.
func (g *guard) blocked(keys ...string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range keys {
		if a := g.wrong[k]; k != "" && a != nil && a.n >= g.after && time.Since(a.last) < g.time {
			return true
		}
	}
	return false
}

func (g *guard) failed(keys ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for k, a := range g.wrong { // forgotten after the same time
		if now.Sub(a.last) >= g.time {
			delete(g.wrong, k)
		}
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		a := g.wrong[k]
		if a == nil {
			a = &attempts{}
			g.wrong[k] = a
		}
		a.n++
		a.last = now
	}
}

func (g *guard) passed(keys ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range keys {
		delete(g.wrong, k)
	}
}
