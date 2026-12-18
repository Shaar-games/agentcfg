package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentcfg/internal/config"
	"agentcfg/internal/ipc"
	"agentcfg/internal/wire"
)

func restoreStartPolicy(t *testing.T) {
	t.Helper()
	gate, sleeper, unit, limit := startGate, startSleeper, startBackoffUnit, startBackoffCap
	t.Cleanup(func() {
		startGate, startSleeper, startBackoffUnit, startBackoffCap = gate, sleeper, unit, limit
	})
}

func testControlServer(t *testing.T) *server {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s := &server{
		ctx: ctx, cancel: cancel, root: t.TempDir(), stderr: io.Discard,
		idle: time.Minute, timeout: time.Minute, lastUsed: time.Now(),
		backends: map[string]*backend{}, inflight: map[string]*startCall{},
		states: map[string]startState{},
	}
	t.Cleanup(func() {
		cancel()
		s.mu.Lock()
		backends := make([]*backend, 0, len(s.backends))
		for _, b := range s.backends {
			backends = append(backends, b)
		}
		s.mu.Unlock()
		closeBackends(backends)
	})
	return s
}

func openPeer(t *testing.T) *peer {
	t.Helper()
	serverConn, clientConn := net.Pipe()
	t.Cleanup(func() {
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	peer := newPeer(serverConn)
	t.Cleanup(peer.close)
	return peer
}

func httpEntry(name, endpoint string) config.Server {
	return config.Server{Name: name, Type: "streamable-http", URL: endpoint, Sharing: "shared"}
}

func isolateRuntimeHome(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(key, root)
	}
	temp := t.TempDir()
	for _, key := range []string{"TMP", "TEMP", "TMPDIR"} {
		t.Setenv(key, temp)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agentcfg"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeRuntimeFile(t *testing.T, root, name string, document any) {
	t.Helper()
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, ".agentcfg")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func serveRuntime(t *testing.T, root string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, root, io.Discard) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, err := GetStatus(context.Background(), root)
		if err == nil && status.Running {
			break
		}
		select {
		case serveErr := <-done:
			t.Fatalf("broker stopped before it was ready: %v", serveErr)
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("broker did not become ready: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("broker did not stop")
		}
	})
}

func dialServer(t *testing.T, root, name string) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	connection, err := open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	request := hello("connect")
	request["server"], request["harness"] = wire.Raw(name), wire.Raw("")
	if _, _, err := exchange(ctx, connection, request); err != nil {
		_ = connection.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return connection
}

func controlError(t *testing.T, message wire.Message) string {
	t.Helper()
	if message["error"] == nil {
		return ""
	}
	var text string
	if err := json.Unmarshal(message["error"], &text); err != nil {
		t.Fatal(err)
	}
	return text
}

func TestStartBackoffSchedule(t *testing.T) {
	restoreStartPolicy(t)
	startBackoffUnit = time.Second
	startBackoffCap = 30 * time.Second
	for _, tc := range []struct {
		failures int
		delay    time.Duration
		refuse   bool
	}{
		{0, 0, false},
		{1, 0, false},
		{2, 0, false},
		{3, time.Second, false},
		{4, 2 * time.Second, false},
		{5, 4 * time.Second, false},
		{6, 8 * time.Second, false},
		{7, 16 * time.Second, false},
		{8, 0, true},
		{9, 0, true},
	} {
		delay, refuse := startBackoff(tc.failures)
		if delay != tc.delay || refuse != tc.refuse {
			t.Fatalf("failures=%d delay=%s refuse=%v, want %s refuse=%v", tc.failures, delay, refuse, tc.delay, tc.refuse)
		}
	}
	startBackoffUnit = 10 * time.Second
	delay, refuse := startBackoff(5)
	if delay != 30*time.Second || refuse {
		t.Fatalf("backoff cap = %s refuse=%v, want 30s", delay, refuse)
	}
}

func TestShortStartErrorRedactsEnvAndTokens(t *testing.T) {
	secret := "super-secret-value"
	server := config.Server{
		Env:     map[string]string{"TOKEN": secret},
		Headers: map[string]string{"Authorization": "Bearer " + secret},
		URL:     "https://user:" + secret + "@example.test/mcp",
	}
	text := shortStartError(errors.New("boom TOKEN="+secret+" Bearer "+secret+" password="+secret), server)
	if strings.Contains(text, secret) {
		t.Fatalf("start error kept a secret: %s", text)
	}
	if !strings.Contains(text, "[redacted]") {
		t.Fatalf("start error was not redacted: %s", text)
	}
	long := shortStartError(errors.New(strings.Repeat("x", 400)), config.Server{})
	if len([]rune(long)) != maxStartErrorRunes {
		t.Fatalf("error length = %d, want %d", len([]rune(long)), maxStartErrorRunes)
	}
}

func TestAcquireSharesOneStartAndBacksOffFailures(t *testing.T) {
	restoreStartPolicy(t)
	s := testControlServer(t)
	entry := httpEntry("alpha", "http://127.0.0.1:9/mcp")
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	startGate = func(ctx context.Context, name string) error {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	peers := []*peer{openPeer(t), openPeer(t)}
	type result struct {
		backend *backend
		err     error
	}
	results := make(chan result, 2)
	var ready sync.WaitGroup
	ready.Add(2)
	for _, client := range peers {
		go func(client *peer) {
			ready.Done()
			backend, err := s.acquire(entry, client)
			results <- result{backend, err}
		}(client)
	}
	ready.Wait()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("shared start did not begin")
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if calls.Load() != 1 {
			t.Fatalf("concurrent starts = %d, want 1", calls.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("shared start: %v, %v", first.err, second.err)
	}
	if first.backend == nil || first.backend != second.backend {
		t.Fatal("concurrent clients did not share the started backend")
	}
	if calls.Load() != 1 {
		t.Fatalf("start count = %d, want 1", calls.Load())
	}

	var delays []time.Duration
	startSleeper = func(context.Context, time.Duration) error {
		return nil
	}
	startGate = func(context.Context, string) error {
		return errors.New("TOKEN=super-secret-value")
	}
	secretEntry := entry
	secretEntry.Env = map[string]string{"TOKEN": "super-secret-value"}
	startSleeper = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		return nil
	}
	for attempt := 0; attempt < 8; attempt++ {
		_, err := s.acquire(secretEntry, openPeer(t))
		if err == nil || strings.Contains(err.Error(), "suspended") {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}
	if len(delays) != len(want) {
		t.Fatalf("backoff delays %v, want %v", delays, want)
	}
	for i, delay := range want {
		if delays[i] != delay {
			t.Fatalf("delay %d = %s, want %s", i, delays[i], delay)
		}
	}
	if text := s.states[secretEntry.Name].lastError; text == "" || strings.Contains(text, "super-secret-value") {
		t.Fatalf("stored last error = %q", text)
	}
	before := len(delays)
	_, err := s.acquire(secretEntry, openPeer(t))
	if err == nil || !strings.Contains(err.Error(), "suspended") || len(delays) != before {
		t.Fatalf("suspended start err=%v delays=%v", err, delays)
	}

	secretEntry.URL += "/next"
	_, err = s.acquire(secretEntry, openPeer(t))
	if err == nil || strings.Contains(err.Error(), "suspended") {
		t.Fatalf("changed configuration did not clear suspension: %v", err)
	}
}

func TestAcquireWaitsBeforeTheFourthStart(t *testing.T) {
	restoreStartPolicy(t)
	startBackoffUnit = 40 * time.Millisecond
	s := testControlServer(t)
	entry := httpEntry("alpha", "http://127.0.0.1:9/mcp")
	startGate = func(context.Context, string) error { return errors.New("fail") }
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := s.acquire(entry, openPeer(t)); err == nil {
			t.Fatal("expected a start failure")
		}
	}
	begin := time.Now()
	_, err := s.acquire(entry, openPeer(t))
	if err == nil || time.Since(begin) < 30*time.Millisecond {
		t.Fatalf("fourth start err=%v elapsed=%s", err, time.Since(begin))
	}
}

func TestReloadClosesOnlyStaleBackends(t *testing.T) {
	s := testControlServer(t)
	writeRuntimeFile(t, s.root, "mcp.json", map[string]any{"mcpServers": map[string]any{
		"alpha": map[string]any{"type": "streamable-http", "url": "http://127.0.0.1:9/mcp", "sharing": "shared"},
	}})
	writeRuntimeFile(t, s.root, "agentcfg.json", map[string]any{
		"harnesses": []string{"cursor"},
		"runtime":   map[string]string{"idleTimeout": "5m", "requestTimeout": "5s"},
	})
	cfg, err := config.Load(s.root)
	if err != nil {
		t.Fatal(err)
	}
	id, err := ConfigID(cfg.Servers["alpha"])
	if err != nil {
		t.Fatal(err)
	}
	transport := newFake()
	backend := newBackend(s.ctx, cfg.Servers["alpha"], transport, time.Second)
	backend.configID = id
	backend.started = time.Now().UTC()
	s.backends["alpha"] = backend
	s.states["alpha"] = startState{failures: 8, suspended: true, lastError: "old", configID: id}

	if err := os.WriteFile(filepath.Join(s.root, ".agentcfg", "mcp.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	failed := roundTrip(t, s, "reload", wire.Message{"changedOnly": wire.Raw(true)})
	if controlError(t, failed) == "" {
		t.Fatal("invalid configuration was reloaded")
	}
	if _, ok := s.backends["alpha"]; !ok || backend.ctx.Err() != nil || !s.states["alpha"].suspended {
		t.Fatal("failed reload closed a backend or cleared suspension")
	}
	if s.timeout != time.Minute {
		t.Fatalf("failed reload changed timeout to %s", s.timeout)
	}

	writeRuntimeFile(t, s.root, "mcp.json", map[string]any{"mcpServers": map[string]any{
		"alpha": map[string]any{"type": "streamable-http", "url": "http://127.0.0.1:9/changed", "sharing": "shared"},
	}})
	writeRuntimeFile(t, s.root, "agentcfg.json", map[string]any{
		"harnesses": []string{"cursor"},
		"runtime":   map[string]string{"idleTimeout": "30s", "requestTimeout": "9s"},
	})
	kept := roundTrip(t, s, "reload", wire.Message{"changedOnly": wire.Raw(false)})
	if controlError(t, kept) != "" {
		t.Fatal(controlError(t, kept))
	}
	if _, ok := s.backends["alpha"]; !ok || backend.ctx.Err() != nil {
		t.Fatal("reload closed a healthy backend")
	}
	if s.idle != 30*time.Second || s.timeout != 9*time.Second || backend.requestTimeout() != 9*time.Second {
		t.Fatalf("timeouts idle=%s request=%s backend=%s", s.idle, s.timeout, backend.requestTimeout())
	}
	if s.states["alpha"].suspended || s.states["alpha"].failures != 0 {
		t.Fatalf("reload left the start suspension in place: %+v", s.states["alpha"])
	}
	closed := roundTrip(t, s, "reload", wire.Message{"changedOnly": wire.Raw(true)})
	if controlError(t, closed) != "" {
		t.Fatal(controlError(t, closed))
	}
	if _, ok := s.backends["alpha"]; ok || backend.ctx.Err() == nil {
		t.Fatal("changed backend was kept")
	}
}

func TestRestartClosesNamedBackendOnly(t *testing.T) {
	s := testControlServer(t)
	writeRuntimeFile(t, s.root, "mcp.json", map[string]any{"mcpServers": map[string]any{
		"alpha": map[string]any{"type": "streamable-http", "url": "http://127.0.0.1:9/mcp", "sharing": "shared"},
		"beta":  map[string]any{"type": "streamable-http", "url": "http://127.0.0.1:9/beta", "sharing": "shared"},
	}})
	cfg, err := config.Load(s.root)
	if err != nil {
		t.Fatal(err)
	}
	makeBackend := func(name string) *backend {
		t.Helper()
		id, err := ConfigID(cfg.Servers[name])
		if err != nil {
			t.Fatal(err)
		}
		backend := newBackend(s.ctx, cfg.Servers[name], newFake(), time.Second)
		backend.configID = id
		s.backends[name] = backend
		return backend
	}
	alpha, beta := makeBackend("alpha"), makeBackend("beta")
	s.states["alpha"] = startState{failures: 8, suspended: true, configID: alpha.configID}
	unknown := roundTrip(t, s, "restart", wire.Message{"server": wire.Raw("missing")})
	if !strings.Contains(controlError(t, unknown), "unknown MCP server") || alpha.ctx.Err() != nil || !s.states["alpha"].suspended {
		t.Fatalf("unknown restart changed state: %s suspended=%v", controlError(t, unknown), s.states["alpha"].suspended)
	}
	if s.ctx.Err() != nil {
		t.Fatal("restart stopped the broker")
	}
	ok := roundTrip(t, s, "restart", wire.Message{"server": wire.Raw("alpha")})
	if controlError(t, ok) != "" {
		t.Fatal(controlError(t, ok))
	}
	if _, exists := s.backends["alpha"]; exists || alpha.ctx.Err() == nil {
		t.Fatal("named backend was not closed")
	}
	if _, exists := s.backends["beta"]; !exists || beta.ctx.Err() != nil {
		t.Fatal("restart closed a different server")
	}
	if s.states["alpha"].suspended || s.states["alpha"].failures != 0 {
		t.Fatalf("restart did not clear suspension: %+v", s.states["alpha"])
	}
	if s.ctx.Err() != nil {
		t.Fatal("restart stopped the broker")
	}
}

func roundTrip(t *testing.T, s *server, operation string, hello wire.Message) wire.Message {
	t.Helper()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	done := make(chan struct{})
	go func() {
		writer := wire.NewWriter(left)
		switch operation {
		case "reload":
			s.reload(writer, hello)
		case "restart":
			s.restart(writer, hello)
		default:
			t.Errorf("unknown operation %s", operation)
		}
		close(done)
	}()
	_ = right.SetDeadline(time.Now().Add(3 * time.Second))
	message, err := wire.NewReader(right).Read()
	<-done
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func TestStatusReportsIdentityProtocolAndRestarts(t *testing.T) {
	legacyBackend, legacyTransport := setupBackend(t, false, time.Second)
	modernBackend, modernTransport := setupBackend(t, false, time.Second)
	entry := config.Server{Name: "test", Type: "stdio", Command: "fixture", Sharing: "shared"}
	id, err := ConfigID(entry)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	legacyBackend.configID = id
	legacyBackend.started = started
	legacyBackend.restarts = 2
	legacyBackend.lastError = "start test: MCP executable was not found"
	modernBackend.name = "modern"
	modernBackend.configID = id
	modernBackend.started = started
	s := &server{root: t.TempDir(), backends: map[string]*backend{"legacy": legacyBackend, "modern": modernBackend}}
	legacyPeer := attachTestPeer(t, legacyBackend)
	initializePeer(t, legacyBackend, legacyPeer)
	modernPeer := attachTestPeer(t, modernBackend)
	modernBackend.handle(modernPeer.peer, modernMessage(7, "tools/call", map[string]any{"name": "lookup"}))
	_ = nextWrite(t, modernTransport)
	status := s.status()
	if status.Proxy != CurrentProxy() {
		t.Fatalf("proxy snapshot changed: %+v", status.Proxy)
	}
	if len(status.Backends) != 2 || status.Backends[0].Name != "modern" || status.Backends[1].Name != "test" {
		t.Fatalf("backends = %+v", status.Backends)
	}
	got := status.Backends[1]
	if got.ConfigID != id || got.Started != "2026-12-18T10:00:00Z" || got.Protocol != "legacy" || got.Restarts != 2 ||
		got.LastError != legacyBackend.lastError || got.PID != 12345 || got.Clients != 1 || got.Isolated || got.Pending != 0 {
		t.Fatalf("legacy status = %+v", got)
	}
	if status.Backends[0].Protocol != "2026" || modernTransport.initializes.Load() != 0 || legacyTransport.initializes.Load() != 1 {
		t.Fatalf("protocol status modern=%+v legacy inits=%d modern inits=%d", status.Backends[0], legacyTransport.initializes.Load(), modernTransport.initializes.Load())
	}
}

func TestTwoSharedClientsInitializeUpstreamOnce(t *testing.T) {
	backend, transport := setupBackend(t, false, time.Second)
	first := attachTestPeer(t, backend)
	second := attachTestPeer(t, backend)
	message := wire.Message{"jsonrpc": wire.Raw("2.0"), "id": wire.Raw(1), "method": wire.Raw("initialize"), "params": wire.Raw(map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"roots": map[string]any{}, "sampling": map[string]any{}}, "clientInfo": map[string]string{"name": "harness", "version": "1"}})}
	start := make(chan struct{})
	var group sync.WaitGroup
	var mu sync.Mutex
	var failures []string
	run := func(peer testPeer) {
		defer group.Done()
		<-start
		backend.handle(peer.peer, message)
		_ = peer.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		response, err := peer.reader.Read()
		if err != nil {
			mu.Lock()
			failures = append(failures, err.Error())
			mu.Unlock()
			return
		}
		if response["error"] != nil {
			mu.Lock()
			failures = append(failures, string(response["error"]))
			mu.Unlock()
		}
	}
	group.Add(2)
	go run(first)
	go run(second)
	close(start)
	group.Wait()
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	if got := transport.initializes.Load(); got != 1 {
		t.Fatalf("upstream initialize count = %d, want 1", got)
	}
}

func TestControlHelloVersions(t *testing.T) {
	version := func(operation string) int {
		t.Helper()
		var value int
		if err := json.Unmarshal(hello(operation)["version"], &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if version("status") != controlIPCVersion || version("stop") != controlIPCVersion {
		t.Fatal("status or stop no longer uses the compatible control version")
	}
	if version("restart") != IPCVersion || version("reload") != IPCVersion || version("connect") != IPCVersion {
		t.Fatal("new operations did not use the current IPC version")
	}
}

func TestLogPathAndControlDoNotStartABroker(t *testing.T) {
	root := isolateRuntimeHome(t)
	path, err := LogPath(root)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := ipc.ForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if path != brokerLog(endpoint) {
		t.Fatalf("log path = %s, want %s", path, brokerLog(endpoint))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("LogPath created the log: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := Restart(ctx, root, "alpha"); err == nil {
		t.Fatal("restart succeeded without a broker")
	}
	if err := Reload(ctx, root, true); err == nil {
		t.Fatal("reload succeeded without a broker")
	}
	if _, err := os.Stat(endpoint.Directory); !os.IsNotExist(err) {
		t.Fatalf("control operation started a broker: %v", err)
	}
}

func TestRunningBrokerRestartReloadAndStatus(t *testing.T) {
	restoreStartPolicy(t)
	startSleeper = func(context.Context, time.Duration) error { return nil }
	root := isolateRuntimeHome(t)
	writeRuntimeFile(t, root, "mcp.json", map[string]any{"mcpServers": map[string]any{
		"alpha": map[string]any{"type": "streamable-http", "url": "http://127.0.0.1:9/mcp", "sharing": "shared"},
		"bad":   map[string]any{"type": "stdio", "command": "agentcfg-missing-zz", "cwd": root, "sharing": "shared"},
	}})
	writeRuntimeFile(t, root, "agentcfg.json", map[string]any{
		"harnesses": []string{"cursor"},
		"runtime":   map[string]string{"idleTimeout": "5m", "requestTimeout": "5m"},
	})
	serveRuntime(t, root)
	conn := dialServer(t, root, "alpha")
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	id, err := ConfigID(cfg.Servers["alpha"])
	if err != nil {
		t.Fatal(err)
	}
	status, err := GetStatus(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Running || len(status.Backends) != 1 || status.Backends[0].Name != "alpha" || status.Backends[0].ConfigID != id ||
		status.Backends[0].Clients != 1 || status.Backends[0].Isolated || status.Backends[0].Restarts != 0 || status.Backends[0].Protocol != "" {
		t.Fatalf("status = %+v", status)
	}
	if _, err := time.Parse(time.RFC3339, status.Backends[0].Started); err != nil {
		t.Fatalf("started %q: %v", status.Backends[0].Started, err)
	}
	if status.Proxy != CurrentProxy() {
		t.Fatalf("proxy = %+v", status.Proxy)
	}

	writeRuntimeFile(t, root, "mcp.json", map[string]any{"mcpServers": map[string]any{
		"alpha": map[string]any{"type": "streamable-http", "url": "http://127.0.0.1:9/changed", "sharing": "shared"},
		"bad":   map[string]any{"type": "stdio", "command": "agentcfg-missing-zz", "cwd": root, "sharing": "shared"},
	}})
	if err := Reload(context.Background(), root, false); err != nil {
		t.Fatal(err)
	}
	status, err = GetStatus(context.Background(), root)
	if err != nil || len(status.Backends) != 1 || status.Backends[0].ConfigID != id || status.Backends[0].Clients != 1 {
		t.Fatalf("healthy backend changed: %+v %v", status, err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agentcfg", "mcp.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Reload(context.Background(), root, true); err == nil {
		t.Fatal("reload accepted an unreadable configuration")
	}
	status, err = GetStatus(context.Background(), root)
	if err != nil || len(status.Backends) != 1 || status.Backends[0].ConfigID != id {
		t.Fatalf("failed reload closed the backend: %+v %v", status, err)
	}
	writeRuntimeFile(t, root, "mcp.json", map[string]any{"mcpServers": map[string]any{
		"alpha": map[string]any{"type": "streamable-http", "url": "http://127.0.0.1:9/changed", "sharing": "shared"},
		"bad":   map[string]any{"type": "stdio", "command": "agentcfg-missing-zz", "cwd": root, "sharing": "shared"},
	}})
	if err := Reload(context.Background(), root, true); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	status, err = GetStatus(context.Background(), root)
	if err != nil || !status.Running || len(status.Backends) != 0 {
		t.Fatalf("stale backend survived reload: %+v %v", status, err)
	}
	if err := Restart(context.Background(), root, "missing"); err == nil || !strings.Contains(err.Error(), "unknown MCP server") {
		t.Fatalf("unknown restart: %v", err)
	}
	replacement := dialServer(t, root, "alpha")
	if err := Restart(context.Background(), root, "alpha"); err != nil {
		t.Fatal(err)
	}
	_ = replacement.Close()
	status, err = GetStatus(context.Background(), root)
	if err != nil || !status.Running || len(status.Backends) != 0 {
		t.Fatalf("restart did not stop only the named backend: %+v %v", status, err)
	}

	for attempt := 0; attempt < 8; attempt++ {
		err := connectFailure(root, "bad")
		if err == nil || strings.Contains(err.Error(), "suspended") {
			t.Fatalf("start attempt %d: %v", attempt, err)
		}
	}
	if err := connectFailure(root, "bad"); err == nil || !strings.Contains(err.Error(), "suspended") {
		t.Fatalf("expected suspension, got %v", err)
	}
	if err := Reload(context.Background(), root, false); err != nil {
		t.Fatal(err)
	}
	if err := connectFailure(root, "bad"); err == nil || strings.Contains(err.Error(), "suspended") {
		t.Fatalf("reload did not clear suspension: %v", err)
	}
	for attempt := 0; attempt < 7; attempt++ {
		if err := connectFailure(root, "bad"); err == nil || strings.Contains(err.Error(), "suspended") {
			t.Fatalf("post-reload attempt %d: %v", attempt, err)
		}
	}
	if err := connectFailure(root, "bad"); err == nil || !strings.Contains(err.Error(), "suspended") {
		t.Fatalf("expected suspension again, got %v", err)
	}
	if err := Restart(context.Background(), root, "bad"); err != nil {
		t.Fatal(err)
	}
	if err := connectFailure(root, "bad"); err == nil || strings.Contains(err.Error(), "suspended") {
		t.Fatalf("restart did not clear suspension: %v", err)
	}
	status, err = GetStatus(context.Background(), root)
	if err != nil || !status.Running {
		t.Fatalf("broker stopped after server restart: %+v %v", status, err)
	}
}

func connectFailure(root, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	connection, err := open(ctx, root)
	if err != nil {
		return err
	}
	defer connection.Close()
	request := hello("connect")
	request["server"], request["harness"] = wire.Raw(name), wire.Raw("")
	_, _, err = exchange(ctx, connection, request)
	return err
}

func TestReloadUpdatesIdleTimeout(t *testing.T) {
	root := isolateRuntimeHome(t)
	writeRuntimeFile(t, root, "mcp.json", map[string]any{"mcpServers": map[string]any{}})
	writeRuntimeFile(t, root, "agentcfg.json", map[string]any{
		"harnesses": []string{"cursor"},
		"runtime":   map[string]string{"idleTimeout": "5m", "requestTimeout": "5m"},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, root, io.Discard) }()
	defer cancel()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, err := GetStatus(context.Background(), root)
		if err == nil && status.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("broker did not become ready", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	writeRuntimeFile(t, root, "agentcfg.json", map[string]any{
		"harnesses": []string{"cursor"},
		"runtime":   map[string]string{"idleTimeout": "200ms", "requestTimeout": "2s"},
	})
	if err := Reload(context.Background(), root, false); err != nil {
		t.Fatal(err)
	}
	stopped := time.Now().Add(3 * time.Second)
	for time.Now().Before(stopped) {
		status, err := GetStatus(context.Background(), root)
		if err == nil && !status.Running {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("broker reported idle but did not exit")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("reload did not apply the idle timeout")
}
