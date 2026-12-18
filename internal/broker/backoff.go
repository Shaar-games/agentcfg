package broker

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"time"

	"agentcfg/internal/config"
)

const (
	// The first two retries (failure counts 1 and 2) stay immediate.
	// Waiting starts once three consecutive starts have failed.
	startBackoffAfter = 3
	// The next start is refused once this many consecutive failures are recorded.
	startSuspendAfter  = 8
	maxStartErrorRunes = 160
)

var (
	startBackoffUnit = time.Second
	startBackoffCap  = 30 * time.Second
	// startGate runs inside the single in-flight start for one backend key,
	// after backoff and before the process is created. Production leaves it nil.
	startGate func(context.Context, string) error
	// startSleeper replaces the production timer. Production leaves it nil.
	startSleeper func(context.Context, time.Duration) error
)

var (
	bearerSecret     = regexp.MustCompile(`(?i)bearer\s+\S+`)
	assignmentSecret = regexp.MustCompile(`(?i)\b(token|secret|password|api[_-]?key|access_token|refresh_token)=([^\s&]+)`)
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

func shortStartError(err error, server config.Server) string {
	if err == nil {
		return ""
	}
	text := redactSecrets(err.Error(), server)
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > maxStartErrorRunes {
		text = string(runes[:maxStartErrorRunes])
	}
	return text
}

func redactSecrets(text string, server config.Server) string {
	replace := func(secret string) {
		if len(secret) < 4 {
			return
		}
		text = strings.ReplaceAll(text, secret, "[redacted]")
	}
	for _, value := range server.Env {
		replace(value)
	}
	for _, value := range server.Headers {
		replace(value)
	}
	if parsed, err := url.Parse(server.URL); err == nil && parsed != nil && parsed.User != nil {
		replace(parsed.User.Username())
		if password, ok := parsed.User.Password(); ok {
			replace(password)
		}
	}
	text = bearerSecret.ReplaceAllString(text, "Bearer [redacted]")
	text = assignmentSecret.ReplaceAllString(text, "$1=[redacted]")
	return text
}
