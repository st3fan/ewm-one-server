package limits

import (
	"strings"
	"sync"
	"testing"
)

func TestGlobalLimit(t *testing.T) {
	g := New(2, 10)

	first, err := g.Acquire("10.0.0.1")
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	if _, err := g.Acquire("10.0.0.2"); err != nil {
		t.Fatalf("second Acquire: %v", err)
	}
	if _, err := g.Acquire("10.0.0.3"); err == nil {
		t.Error("third Acquire succeeded, want the server reported full")
	}

	first()
	if _, err := g.Acquire("10.0.0.3"); err != nil {
		t.Errorf("Acquire after a release: %v", err)
	}
}

func TestPerIPLimit(t *testing.T) {
	g := New(100, 2)

	for i := range 2 {
		if _, err := g.Acquire("10.0.0.1"); err != nil {
			t.Fatalf("Acquire %d: %v", i, err)
		}
	}
	_, err := g.Acquire("10.0.0.1")
	if err == nil {
		t.Fatal("third session from one address succeeded, want it refused")
	}
	if !strings.Contains(err.Error(), "your address") {
		t.Errorf("refusal does not explain itself to the visitor: %v", err)
	}

	// One noisy visitor must not lock anyone else out.
	if _, err := g.Acquire("10.0.0.2"); err != nil {
		t.Errorf("a different address was refused: %v", err)
	}
}

// TestReleaseIsIdempotent: the release runs on every session-ending
// path, and those can race.
func TestReleaseIsIdempotent(t *testing.T) {
	g := New(1, 1)

	release, err := g.Acquire("10.0.0.1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	for range 5 {
		release()
	}
	if got := g.Active(); got != 0 {
		t.Errorf("Active() = %d after repeated release, want 0", got)
	}
	if _, err := g.Acquire("10.0.0.1"); err != nil {
		t.Errorf("repeated release corrupted the count: %v", err)
	}
}

// TestPerIPBookkeepingDoesNotLeak: one map entry per visitor forever
// would be a slow memory leak on a public instance.
func TestPerIPBookkeepingDoesNotLeak(t *testing.T) {
	g := New(0, 4)

	for i := range 100 {
		ip := "10.0.0." + string(rune('0'+i%10))
		release, err := g.Acquire(ip)
		if err != nil {
			t.Fatalf("Acquire: %v", err)
		}
		release()
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.byIP) != 0 {
		t.Errorf("per-IP map holds %d entries after every session ended, want 0", len(g.byIP))
	}
}

func TestUnlimitedWhenNotConfigured(t *testing.T) {
	g := New(0, 0)
	for i := range 50 {
		if _, err := g.Acquire("10.0.0.1"); err != nil {
			t.Fatalf("Acquire %d with no limits set: %v", i, err)
		}
	}
}

func TestConcurrentAcquireRespectsTheCeiling(t *testing.T) {
	const ceiling = 8
	g := New(ceiling, 0)

	var wg sync.WaitGroup
	var granted sync.Map
	for i := range 100 {
		wg.Go(func() {
			if _, err := g.Acquire("10.0.0.1"); err == nil {
				granted.Store(i, true)
			}
		})
	}
	wg.Wait()

	count := 0
	granted.Range(func(any, any) bool { count++; return true })
	if count != ceiling {
		t.Errorf("granted %d slots concurrently, want exactly %d", count, ceiling)
	}
}
