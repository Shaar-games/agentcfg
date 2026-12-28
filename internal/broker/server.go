// Package broker multiplexes independent harness stdio connections onto one
// upstream MCP process per resolved server configuration and source root.
package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"agentcfg/internal/auth"
	"agentcfg/internal/config"
	"agentcfg/internal/ipc"
	"agentcfg/internal/upstream"
	"agentcfg/internal/wire"

	"github.com/gofrs/flock"
)

const IPCVersion = 4

// Keep status/stop usable against an older broker so an upgrade can restart it.
const controlIPCVersion = 1

type BackendStatus struct {
	Name             string         `json:"name"`
	PID              int            `json:"pid"`
	Clients          int            `json:"clients"`
	Pending          int            `json:"pending"`
	Isolated         bool           `json:"isolated"`
	ConfigID         string         `json:"configId,omitempty"`
	Started          string         `json:"started,omitempty"`
	LastError        string         `json:"lastError,omitempty"`
	Protocol         string         `json:"protocol,omitempty"`
	Restarts         int            `json:"restarts,omitempty"`
	ClientsByHarness map[string]int `json:"clientsByHarness,omitempty"`
	LastInitialized  string         `json:"lastInitialized,omitempty"`
	ProtocolVersion  string         `json:"protocolVersion,omitempty"`
	AverageStartupMS float64        `json:"averageStartupMs,omitempty"`
	Errors           map[string]int `json:"errors,omitempty"`
	Generation       string         `json:"generation,omitempty"`
}

type Status struct {
	Running  bool                      `json:"running"`
	PID      int                       `json:"pid,omitempty"`
	Root     string                    `json:"root,omitempty"`
	Backends []BackendStatus           `json:"backends"`
	Proxy    ProxySnapshot             `json:"proxy,omitempty"`
	Errors   map[string]map[string]int `json:"errors,omitempty"`
}

type server struct {
	ctx            context.Context
	cancel         context.CancelFunc
	root           string
	idle           time.Duration
	timeout        time.Duration
	stderr         io.Writer
	mu             sync.Mutex
	backends       map[string]*backend
	inflight       map[string]*startCall
	states         map[string]startState
	authorizations map[string]*authorizationRelay
	lastUsed       time.Time
	clients        int
	events         eventLog
}

type startCall struct {
	name, configID string
	cancel         context.CancelFunc
	done           chan struct{}
	backend        *backend
	err            error
}

type startState struct {
	retryState
	configID     string
	lastError    string
	restarts     int
	starts       int
	startupTotal time.Duration
}

func duration(value string, fallback time.Duration) time.Duration {
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

// Serve owns the endpoint until cancellation or the configured idle timeout.
// A cross-process lifetime lock makes startup races harmless.
func Serve(ctx context.Context, root string, stderr io.Writer) error {
	cfg, err := config.Load(root)
	if err != nil {
		return err
	}
	endpoint, err := ipc.ForRoot(cfg.Root)
	if err != nil {
		return err
	}
	if err := endpoint.Prepare(); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(endpoint.Directory, "broker.lock"))
	locked, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !locked {
		return errors.New("an agentcfg broker already owns this source root")
	}
	defer lock.Close()
	listener, err := ipc.Listen(endpoint)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &server{ctx: ctx, cancel: cancel, root: cfg.Root, stderr: stderr,
		idle:     duration(cfg.Settings.Runtime.IdleTimeout, 5*time.Minute),
		timeout:  duration(cfg.Settings.Runtime.RequestTimeout, 5*time.Minute),
		backends: make(map[string]*backend), inflight: make(map[string]*startCall),
		states: make(map[string]startState), lastUsed: time.Now()}
	defer s.close()
	go func() {
		<-ctx.Done()
		_ = listener.Close()
		s.close()
	}()
	go s.sweep()
	var handlers sync.WaitGroup
	defer func() {
		cancel()
		_ = listener.Close()
		s.close()
		handlers.Wait()
	}()
	slots := make(chan struct{}, 128)
	for {
		connection, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case slots <- struct{}{}:
			handlers.Add(1)
			go func() {
				defer handlers.Done()
				defer func() { <-slots }()
				s.handleConnection(connection)
			}()
		default:
			_ = connection.Close()
		}
	}
}

func (s *server) handleConnection(connection net.Conn) {
	defer connection.Close()
	_ = connection.SetReadDeadline(time.Now().Add(5 * time.Second))
	reader, writer := wire.NewReaderLimit(connection, maxIPCFrameSize), wire.NewWriterLimit(connection, maxIPCFrameSize)
	hello, err := reader.Read()
	if err != nil {
		return
	}
	var version int
	_ = json.Unmarshal(hello["version"], &version)
	var operation string
	_ = json.Unmarshal(hello["operation"], &operation)
	legacyControl := version == controlIPCVersion && (operation == "status" || operation == "stop")
	if version != IPCVersion && !legacyControl {
		_ = writer.Write(wire.Message{"error": wire.Raw("unsupported agentcfg IPC version; restart the broker after upgrading")})
		return
	}
	switch operation {
	case "authenticated":
		var name string
		if json.Unmarshal(hello["server"], &name) != nil || name == "" {
			_ = writer.Write(wire.Message{"error": wire.Raw("missing server name")})
			return
		}
		s.mu.Lock()
		s.clearSuspensionLocked(name)
		s.mu.Unlock()
		_ = writer.Write(wire.Message{"ok": wire.Raw(true)})
	case "logs":
		var after time.Time
		if json.Unmarshal(hello["after"], &after) != nil {
			_ = writer.Write(wire.Message{"error": wire.Raw("invalid log timestamp")})
			return
		}
		_ = writer.Write(wire.Message{"ok": wire.Raw(true), "events": wire.Raw(s.events.since(after))})
	case "status":
		_ = writer.Write(wire.Message{"ok": wire.Raw(true), "status": wire.Raw(s.status())})
	case "stop":
		_ = writer.Write(wire.Message{"ok": wire.Raw(true)})
		s.cancel()
	case "restart":
		s.restart(writer, hello)
	case "reload":
		s.reload(writer, hello)
	case "connect":
		_ = connection.SetReadDeadline(time.Time{})
		s.connect(connection, reader, writer, hello)
	default:
		_ = writer.Write(wire.Message{"error": wire.Raw("unknown IPC operation")})
	}
}

func (s *server) connect(connection net.Conn, reader *wire.Reader, writer *wire.Writer, hello wire.Message) {
	var name, harness string
	_ = json.Unmarshal(hello["server"], &name)
	_ = json.Unmarshal(hello["harness"], &harness)
	cfg, err := config.Load(s.root)
	if err != nil {
		_ = writer.Write(wire.Message{"error": wire.Raw(err.Error())})
		return
	}
	entry, ok := cfg.Servers[name]
	if !ok || !config.Allows(entry.Harnesses, harness) || !config.HarnessEnabled(cfg.Settings.Harnesses, harness) {
		_ = writer.Write(wire.Message{"error": wire.Raw("unknown MCP server or harness excluded by canonical configuration: " + name)})
		return
	}
	entry.Name = name
	p := newPeer(connection)
	p.harness = harness
	if p.harness == "" {
		p.harness = "direct"
	}
	if raw := hello["authorization"]; raw != nil {
		if json.Unmarshal(raw, &p.authorizes) != nil {
			_ = writer.Write(wire.Message{"error": wire.Raw("invalid authorization capability")})
			return
		}
	}
	defer p.close()
	b, err := s.acquire(entry, p, hello["cwd"])
	if err != nil {
		_ = writer.Write(wire.Message{"error": wire.Raw(err.Error())})
		return
	}
	defer s.release(b, p)
	if err := writer.Write(wire.Message{"ok": wire.Raw(true)}); err != nil {
		return
	}
	go p.writeLoop()
	for {
		message, err := reader.Read()
		if err != nil {
			return
		}
		if p.authorizes {
			if len(message) == 1 && message["authorization"] != nil {
				if p.authorizationResponse(message["authorization"]) != nil {
					return
				}
				continue
			}
			message, err = decodeMCPEnvelope(message)
			if err != nil {
				return
			}
		}
		b.handle(p, message)
	}
}

func (s *server) acquire(entry config.Server, p *peer, cwd json.RawMessage) (*backend, error) {
	configID, err := ConfigID(entry)
	if err != nil {
		return nil, err
	}
	key := entry.Name + ":" + configID
	// A client's implicit cwd partitions sharing, but isn't a config change.
	if entry.Type == "stdio" && entry.Cwd == "" {
		entry, err = withClientWorkingDirectory(entry, cwd)
		if err != nil {
			return nil, err
		}
		key += ":" + entry.Cwd
	}
	if entry.Sharing == "isolated" {
		key += fmt.Sprintf(":%d", p.id)
	}
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("broker is shutting down; reconnect")
	}
	if b := s.liveBackendLocked(key); b != nil {
		err := s.attachClientLocked(b, p)
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return b, nil
	}
	if call := s.inflight[key]; call != nil {
		s.mu.Unlock()
		return s.joinStart(call, p)
	}
	startCtx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	call := &startCall{name: entry.Name, configID: configID, cancel: cancel, done: make(chan struct{})}
	if s.inflight == nil {
		s.inflight = make(map[string]*startCall)
	}
	s.inflight[key] = call
	state := s.prepareStateLocked(entry.Name, configID)
	if state.suspended() {
		err := fmt.Errorf("start %s: suspended after repeated start failures", entry.Name)
		s.finishFlightLocked(call, key, nil, err)
		s.mu.Unlock()
		return nil, err
	}
	timeout := s.timeout
	s.mu.Unlock()

	if err := waitBeforeStart(startCtx, time.Until(state.retryAt)); err != nil {
		wrapped := fmt.Errorf("broker startup interrupted; reconnect")
		s.finishFlight(call, key, nil, wrapped)
		return nil, wrapped
	}
	if startGate != nil {
		if err := startGate(startCtx, entry.Name); err != nil {
			if startCtx.Err() != nil {
				wrapped := fmt.Errorf("broker startup interrupted; reconnect")
				s.finishFlight(call, key, nil, wrapped)
				return nil, wrapped
			}
			return s.failStart(call, key, entry, configID, err)
		}
	}
	started := time.Now()
	transport, relay, err := s.startUpstream(entry)
	if err != nil {
		return s.failStart(call, key, entry, configID, err)
	}
	b := newBackend(s.ctx, entry, transport, timeout)
	b.configID = configID
	b.started = started.UTC()
	b.authorization = relay
	s.mu.Lock()
	if startCtx.Err() != nil {
		s.mu.Unlock()
		b.close()
		wrapped := fmt.Errorf("broker startup interrupted; reconnect")
		s.finishFlight(call, key, nil, wrapped)
		return nil, wrapped
	}
	b.setRequestTimeout(s.timeout)
	b.mu.Lock()
	b.events = &s.events
	b.restarts, b.lastError = s.noteSuccessLocked(entry.Name, configID, time.Since(started))
	b.mu.Unlock()
	s.events.add(entry.Name, "backend started", false)
	s.backends[key] = b
	err = s.attachClientLocked(b, p)
	s.finishFlightLocked(call, key, b, nil)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return b, nil
}

func (s *server) joinStart(call *startCall, p *peer) (*backend, error) {
	select {
	case <-call.done:
	case <-s.ctx.Done():
		return nil, fmt.Errorf("broker is shutting down; reconnect")
	}
	if call.err != nil {
		return nil, call.err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return nil, fmt.Errorf("broker is shutting down; reconnect")
	}
	b := call.backend
	if b == nil || b.ctx.Err() != nil {
		return nil, fmt.Errorf("MCP backend stopped; reconnect to start a fresh process")
	}
	if err := s.attachClientLocked(b, p); err != nil {
		return nil, err
	}
	return b, nil
}

func (s *server) liveBackendLocked(key string) *backend {
	b := s.backends[key]
	if b == nil || b.ctx.Err() != nil {
		return nil
	}
	return b
}

func (s *server) attachClientLocked(b *backend, p *peer) error {
	if err := b.attach(p); err != nil {
		return err
	}
	s.clients++
	s.lastUsed = time.Now()
	return nil
}

func waitBeforeStart(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	if startSleeper != nil {
		return startSleeper(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *server) startUpstream(entry config.Server) (upstream.Transport, *authorizationRelay, error) {
	interactive := auth.InteractiveServer(entry)
	redirect := ""
	if interactive.OAuth != nil {
		redirect = interactive.OAuth.RedirectURL
	}
	authorizationKey := auth.CredentialKey(interactive)
	s.mu.Lock()
	if s.authorizations == nil {
		s.authorizations = make(map[string]*authorizationRelay)
	}
	relay := s.authorizations[authorizationKey]
	if relay == nil {
		relay = newAuthorizationRelay(redirect)
		s.authorizations[authorizationKey] = relay
	}
	s.mu.Unlock()
	transport, err := upstream.StartWithOAuth(s.ctx, entry, s.stderr, auth.Options{
		Home: s.root, AuthorizationCodeFetcher: relay.fetch,
		AuthorizationAvailable: relay.available,
	})
	if err != nil {
		return nil, nil, err
	}
	return transport, relay, nil
}

func (s *server) failStart(call *startCall, key string, entry config.Server, configID string, err error) (*backend, error) {
	wrapped := fmt.Errorf("start %s: %w", entry.Name, err)
	s.mu.Lock()
	if s.inflight[key] == call {
		s.recordFailureLocked(entry.Name, configID, wrapped)
	}
	s.finishFlightLocked(call, key, nil, wrapped)
	s.mu.Unlock()
	return nil, wrapped
}

func (s *server) finishFlight(call *startCall, key string, b *backend, err error) {
	s.mu.Lock()
	s.finishFlightLocked(call, key, b, err)
	s.mu.Unlock()
}

func (s *server) finishFlightLocked(call *startCall, key string, b *backend, err error) {
	call.backend = b
	call.err = err
	if s.inflight[key] == call {
		delete(s.inflight, key)
	}
	close(call.done)
}

func (s *server) prepareStateLocked(name, configID string) startState {
	if s.states == nil {
		s.states = make(map[string]startState)
	}
	state := s.states[name]
	if state.configID != configID || (state.failures >= startSuspendAfter && !state.suspended()) {
		state.retryState = retryState{}
		state.lastError = ""
		state.configID = configID
		s.states[name] = state
	}
	return state
}

func (s *server) recordFailureLocked(name, configID string, err error) {
	state := s.prepareStateLocked(name, configID)
	state.failed()
	state.lastError = startErrorCategory(err)
	s.events.add(name, state.lastError, true)
	s.states[name] = state
}

func (s *server) noteSuccessLocked(name, configID string, elapsed time.Duration) (int, string) {
	state := s.prepareStateLocked(name, configID)
	shown := state.lastError
	state.retryState = retryState{}
	state.lastError = ""
	if state.starts > 0 {
		state.restarts++
	}
	state.starts++
	state.startupTotal += elapsed
	s.states[name] = state
	return state.restarts, shown
}

func (s *server) clearSuspensionLocked(name string) {
	for key, state := range s.states {
		if name == "" || key == name {
			state.retryState = retryState{}
			state.lastError = ""
			s.states[key] = state
		}
	}
	for _, b := range s.backends {
		if name == "" || b.name == name {
			b.mu.Lock()
			b.initRetry = retryState{}
			b.discoveryRetry = retryState{}
			b.mu.Unlock()
		}
	}
}

func (s *server) release(b *backend, p *peer) {
	b.detach(p)
	s.mu.Lock()
	s.clients--
	s.lastUsed = time.Now()
	s.mu.Unlock()
}

func (s *server) status() Status {
	status := Status{Running: true, PID: os.Getpid(), Root: s.root, Backends: []BackendStatus{}, Proxy: CurrentProxy(), Errors: s.events.errors()}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.backends {
		if b.ctx.Err() != nil {
			continue
		}
		b.mu.Lock()
		protocol := b.protocolName()
		version := b.protocolVersion
		if protocol == "2026" {
			version = wire.ModernProtocolVersion
		}
		item := BackendStatus{Name: b.name, PID: b.transport.PID(),
			Clients: len(b.peers), Pending: len(b.pending), Isolated: b.isolated,
			ClientsByHarness: make(map[string]int), LastInitialized: b.lastInitialized,
			ProtocolVersion: version, Errors: status.Errors[b.name],
			ConfigID: b.configID, LastError: b.lastError, Protocol: protocol, Restarts: b.restarts}
		for p := range b.peers {
			item.ClientsByHarness[p.harness]++
		}
		if state := s.states[b.name]; state.starts > 0 {
			item.AverageStartupMS = float64(state.startupTotal) / float64(time.Millisecond) / float64(state.starts)
		}
		if !b.started.IsZero() {
			item.Started = b.started.UTC().Format(time.RFC3339)
		}
		b.mu.Unlock()
		status.Backends = append(status.Backends, item)
	}
	sort.Slice(status.Backends, func(i, j int) bool { return status.Backends[i].Name < status.Backends[j].Name })
	return status
}

func (s *server) close() {
	s.mu.Lock()
	backends := make([]*backend, 0, len(s.backends))
	for _, b := range s.backends {
		backends = append(backends, b)
	}
	s.mu.Unlock()
	for _, b := range backends {
		b.close()
	}
}

func (s *server) sweep() {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-ticker.C:
			s.reap(now)
		}
	}
}

func (s *server) reap(now time.Time) {
	s.mu.Lock()
	var idle []*backend
	for key, b := range s.backends {
		b.mu.Lock()
		unused := len(b.peers) == 0 && now.Sub(b.lastUsed) >= s.idle
		b.mu.Unlock()
		if unused || b.ctx.Err() != nil {
			delete(s.backends, key)
			idle = append(idle, b)
		}
	}
	shouldStop := s.clients == 0 && now.Sub(s.lastUsed) >= s.idle
	if shouldStop {
		s.cancel()
	}
	s.mu.Unlock()
	for _, b := range idle {
		b.close()
	}
}
