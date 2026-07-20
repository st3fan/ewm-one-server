package sshd

import (
	"context"
	"io"
	"sync/atomic"
	"time"
)

// activityReader is the session's input with a clock attached: it notes
// when the visitor last typed something.
//
// Only reads count. A machine looping forever on its own — a BASIC
// program printing to an empty room — is exactly the abandoned session
// the idle timeout is for, so its output must not keep the session
// alive.
type activityReader struct {
	r    io.Reader
	last atomic.Int64 // unix nanoseconds
}

func newActivityReader(r io.Reader) *activityReader {
	a := &activityReader{r: r}
	a.last.Store(time.Now().UnixNano())
	return a
}

func (a *activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.last.Store(time.Now().UnixNano())
	}
	return n, err
}

// idleFor reports how long it has been since the visitor last typed.
func (a *activityReader) idleFor() time.Duration {
	return time.Since(time.Unix(0, a.last.Load()))
}

// watchIdle cancels the session once the visitor has stopped typing for
// longer than timeout, and reports whether that is why it ended.
func watchIdle(ctx context.Context, a *activityReader, timeout time.Duration, onIdle func()) {
	if timeout <= 0 {
		return
	}
	// Check often enough to be roughly punctual, rarely enough that an
	// idle session costs nothing.
	tick := min(timeout/4, 30*time.Second)
	tick = max(tick, 100*time.Millisecond)

	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if a.idleFor() >= timeout {
				onIdle()
				return
			}
		}
	}
}
