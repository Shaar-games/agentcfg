package broker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"agentcfg/internal/wire"
)

const (
	// The first two retries (failure counts 1 and 2) stay immediate.
	// Waiting starts once three consecutive starts have failed.
	startBackoffAfter = 3
	// The next start is refused once this many consecutive failures are recorded.
	startSuspendAfter = 8
)

var (
	startBackoffUnit = time.Second
	// Leave enough of the 15-second IPC handshake for launching the process.
	startBackoffCap = 8 * time.Second
	// startGate runs inside the single in-flight start for one backend key,
	// after backoff and before the process is created. Production leaves it nil.
	startGate func(context.Context, string) error
	// startSleeper replaces the production timer. Production leaves it nil.
	startSleeper func(context.Context, time.Duration) error
)

// startBackoff is the delay before another start of a server that has already
// failed `failures` times. refuse is true once the server is suspended.
func startBackoff(failures int) (delay time.Duration, refuse bool) {
	if failures >= startSuspendAfter {
		return 0, true
	}
	if failures < startBackoffAfter {
		return 0, false
	}
	shift := failures - startBackoffAfter
	if shift >= 31 {
		return startBackoffCap, false
	}
	delay = startBackoffUnit << shift
	if delay <= 0 || delay > startBackoffCap {
		return startBackoffCap, false
	}
	return delay, false
}

type retryState struct {
	failures int
	retryAt  time.Time
}

func (r *retryState) failed() {
	r.failures++
	delay, suspended := startBackoff(r.failures)
	if suspended {
		delay = time.Minute
	}
	r.retryAt = time.Now().Add(delay)
}

func (r retryState) suspended() bool {
	return r.failures >= startSuspendAfter && time.Now().Before(r.retryAt)
}

func (b *backend) handshakePaused(state *retryState, p *peer, message wire.Message) bool {
	b.mu.Lock()
	paused := time.Now().Before(state.retryAt)
	b.mu.Unlock()
	if paused {
		p.initialized.Store(0)
		p.send(wire.Error(message.ID(), -32000, "MCP handshake temporarily paused after repeated failures; retry later"))
	}
	return paused
}

func (b *backend) handshakeFailed(state *retryState, cause string) {
	b.mu.Lock()
	state.failed()
	b.mu.Unlock()
	b.recordError(cause)
}

// Only publish fixed categories. Paths, command arguments and remote errors
// may contain unlabelled secrets that pattern matching cannot safely remove.
func startErrorCategory(err error) string {
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, exec.ErrNotFound):
		return "MCP executable or directory missing"
	case errors.Is(err, os.ErrPermission):
		return "MCP startup permission denied"
	case errors.Is(err, context.DeadlineExceeded):
		return "MCP startup timed out"
	default:
		return "MCP startup failed"
	}
}
