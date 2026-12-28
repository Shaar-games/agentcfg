package broker

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"agentcfg/internal/config"
	"agentcfg/internal/wire"
)

// Keep only broker-defined event labels. Stderr, JSON-RPC payloads and raw
// transport errors can all contain credentials.
type LogEvent struct {
	Time    time.Time `json:"time"`
	Server  string    `json:"server"`
	Message string    `json:"message"`
	Error   bool      `json:"error,omitempty"`
}

const maxLogEvents = 512

type eventLog struct {
	mu     sync.Mutex
	events []LogEvent
}

func (log *eventLog) add(server, message string, failed bool) {
	log.mu.Lock()
	defer log.mu.Unlock()
	now := time.Now().UTC()
	if n := len(log.events); n > 0 && !now.After(log.events[n-1].Time) {
		// The CLI uses this timestamp as the cursor for --follow.
		now = log.events[n-1].Time.Add(time.Nanosecond)
	}
	if len(log.events) == maxLogEvents {
		log.events = log.events[1:]
	}
	log.events = append(log.events, LogEvent{Time: now, Server: server, Message: message, Error: failed})
}

func (log *eventLog) since(after time.Time) []LogEvent {
	log.mu.Lock()
	defer log.mu.Unlock()
	var events []LogEvent
	for _, event := range log.events {
		if event.Time.After(after) {
			events = append(events, event)
		}
	}
	return events
}

func (log *eventLog) errors() map[string]map[string]int {
	log.mu.Lock()
	defer log.mu.Unlock()
	counts := make(map[string]map[string]int)
	for _, event := range log.events {
		if event.Error {
			if counts[event.Server] == nil {
				counts[event.Server] = make(map[string]int)
			}
			counts[event.Server][event.Message]++
		}
	}
	return counts
}

// ReadLogs queries the running broker without starting a new one.
func ReadLogs(ctx context.Context, root string, after time.Time) ([]LogEvent, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := open(ctx, root)
	if err != nil {
		return nil, ctx.Err()
	}
	defer conn.Close()
	request := hello("logs")
	request["after"] = wire.Raw(after)
	_, reply, err := exchange(ctx, conn, request)
	if err != nil {
		return nil, err
	}
	var events []LogEvent
	err = json.Unmarshal(reply["events"], &events)
	return events, err
}

func (b *backend) recordError(cause string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastError = cause
	if b.events != nil {
		b.events.add(b.name, cause, true)
	}
}

func (b *backend) initialized(version string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initRetry, b.discoveryRetry = retryState{}, retryState{}
	b.lastInitialized = time.Now().UTC().Format(time.RFC3339)
	b.protocolVersion = version
	if b.events != nil {
		b.events.add(b.name, "MCP initialized", false)
	}
}

// Isolated sessions pass IDs through unchanged. Observe the reply without
// interpreting or retaining unrelated tool results.
func (b *backend) observeIsolatedResponse(message wire.Message) {
	if !message.HasID() || message.Method() != "" {
		return
	}
	b.mu.Lock()
	handshake := b.isolatedHandshakeID == string(message.ID())
	if handshake {
		b.isolatedHandshakeID = ""
	}
	b.mu.Unlock()
	if message["error"] != nil {
		b.recordError("MCP request failed")
	} else if handshake {
		if version := negotiatedVersion(message["result"]); version != "" {
			b.initialized(version)
		} else if modern, _ := wire.SupportsModern(message["result"]); modern {
			b.initialized(wire.ModernProtocolVersion)
		}
	}
}

func negotiatedVersion(result json.RawMessage) string {
	var response struct {
		Version string `json:"protocolVersion"`
	}
	if json.Unmarshal(result, &response) == nil {
		if _, err := time.Parse(time.DateOnly, response.Version); err == nil {
			return response.Version
		}
	}
	return ""
}

// Compare resolves status against the caller's configuration without making
// IPC probes depend on loading a valid configuration in the broker.
func (status *Status) Compare(servers map[string]config.Server) {
	for i := range status.Backends {
		b := &status.Backends[i]
		if server, ok := servers[b.Name]; ok {
			b.Generation = b.Compare(server)
		} else {
			b.Generation = "stale"
		}
	}
}

func (b BackendStatus) Compare(server config.Server) string {
	id, err := ConfigID(server)
	if err != nil || b.ConfigID == "" {
		return "unknown"
	}
	if id != b.ConfigID {
		return "stale"
	}
	return "current"
}
