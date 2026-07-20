// Package limits caps how much of the server one visitor, or the world,
// can occupy at once.
//
// This matters more here than for most services: authentication admits
// everyone by design, and every admitted session is a process running a
// 1.023 MHz emulation loop. Without a ceiling, an open SSH port that
// starts a CPU-burning process per connection is an amplifier rather
// than a museum piece.
package limits

import (
	"fmt"
	"sync"
)

// Gate hands out session slots, globally and per source address.
type Gate struct {
	mu     sync.Mutex
	total  int
	perIP  int
	active int
	byIP   map[string]int
}

// New builds a Gate. A non-positive limit means unlimited, which is
// useful for local use and never for a public instance.
func New(total, perIP int) *Gate {
	return &Gate{total: total, perIP: perIP, byIP: make(map[string]int)}
}

// Acquire takes a slot for ip. The returned release must be called
// exactly once when the session ends; the returned error explains the
// refusal in words meant for the visitor to read.
func (g *Gate) Acquire(ip string) (release func(), err error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.total > 0 && g.active >= g.total {
		return nil, fmt.Errorf("the server is full (%d sessions); please try again in a few minutes", g.total)
	}
	if g.perIP > 0 && g.byIP[ip] >= g.perIP {
		return nil, fmt.Errorf("too many sessions from your address (limit %d)", g.perIP)
	}

	g.active++
	g.byIP[ip]++

	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.active--
			if g.byIP[ip]--; g.byIP[ip] <= 0 {
				// Don't let the map grow one entry per visitor forever.
				delete(g.byIP, ip)
			}
		})
	}, nil
}

// Active reports the number of live sessions.
func (g *Gate) Active() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}
