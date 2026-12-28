package mcptest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentcfg/internal/config"
	"agentcfg/internal/upstream"
	"agentcfg/internal/wire"
)

func TestMain(m *testing.M) {
	if os.Getenv("AGENTCFG_MCPTEST_HELPER") == "1" {
		os.Exit(runHelper())
	}
	os.Exit(m.Run())
}

func runHelper() int {
	switch os.Getenv("AGENTCFG_MCPTEST_MODE") {
	case "ok":
		return serveStdio()
	case "launcher":
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "AGENTCFG_MCPTEST_MODE=inherited-stdout")
		child.Stdout = os.Stdout
		if err := child.Run(); err != nil {
			return 1
		}
	case "inherited-stdout":
		_ = os.WriteFile(os.Getenv("AGENTCFG_MCPTEST_HEARTBEAT"), []byte("ready"), 0o600)
		time.Sleep(15 * time.Second)
	case "close-stdout":
		hangAfterClosingStdout()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown mcptest helper mode %q\n", os.Getenv("AGENTCFG_MCPTEST_MODE"))
		return 2
	}
	return 0
}

func serveStdio() int {
	if expect := os.Getenv("AGENTCFG_MCPTEST_EXPECT_ARG"); expect != "" {
		found := false
		for _, arg := range os.Args[1:] {
			if arg == expect {
				found = true
			}
		}
		if !found {
			fmt.Fprintf(os.Stderr, "argument was not passed literally: %#v\n", os.Args)
			return 3
		}
	}
	reader := wire.NewReader(os.Stdin)
	writer := wire.NewWriter(os.Stdout)
	initialized := false
	for {
		message, err := reader.Read()
		if err != nil {
			return 0
		}
		method := message.Method()
		if method == "notifications/initialized" {
			initialized = true
			continue
		}
		if !message.HasID() {
			continue
		}
		switch method {
		case "initialize":
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if json.Unmarshal(message["params"], &params) != nil || params.ProtocolVersion != protocolVersion {
				_ = writer.Write(wire.Error(message.ID(), -32602, "protocolVersion must be 2025-11-25"))
				continue
			}
			_ = writer.Write(wire.Result(message.ID(), map[string]any{
				"protocolVersion": protocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "mcptest", "version": "0"},
			}))
		case "tools/list":
			if !initialized {
				_ = writer.Write(wire.Error(message.ID(), -32600, "notifications/initialized was not received"))
				continue
			}
			_ = writer.Write(wire.Result(message.ID(), map[string]any{"tools": []any{}}))
		default:
			_ = writer.Write(wire.Error(message.ID(), -32601, "method not found"))
		}
	}
}

func hangAfterClosingStdout() {
	path := os.Getenv("AGENTCFG_MCPTEST_HEARTBEAT")
	write := func() {
		if path == "" {
			return
		}
		_ = os.WriteFile(path, []byte(strconvFormat(time.Now().UnixNano())), 0o600)
	}
	write()
	_ = os.Stdout.Close()
	for {
		time.Sleep(50 * time.Millisecond)
		write()
	}
}

func strconvFormat(value int64) string {
	return fmt.Sprintf("%d", value)
}

func TestExecuteHappyPath(t *testing.T) {
	root := t.TempDir()
	exe := testExecutable(t)
	const sentinel = "keep $HOME && echo injected"
	writeConfig(t, root, map[string]any{
		"demo": map[string]any{
			"type":    "stdio",
			"command": exe,
			"args":    []string{sentinel},
			"env": map[string]string{
				"AGENTCFG_MCPTEST_HELPER":     "1",
				"AGENTCFG_MCPTEST_MODE":       "ok",
				"AGENTCFG_MCPTEST_EXPECT_ARG": sentinel,
			},
		},
	})
	stdout, stderr, err := runExecute(t, root, "demo")
	if err != nil {
		t.Fatalf("execute: %v\nstderr: %s\nstdout: %s", err, stderr, stdout)
	}
	if stderr != "" {
		t.Fatalf("stderr: %s\nstdout: %s", stderr, stdout)
	}
	requireLines(t, stdout,
		"demo: configuration PASS",
		"demo: executable PASS",
		"demo: authentication PASS not_managed",
		"demo: startup PASS",
		"demo: transport PASS",
		"demo: initialization PASS",
		"demo: tools/list PASS",
		"demo: cleanup PASS",
		"PASS",
	)
}

func TestExecuteMissingExecutable(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, map[string]any{
		"ghost": map[string]any{
			"type":    "stdio",
			"command": "agentcfg-mcptest-missing-executable",
		},
	})
	stdout, _, err := runExecute(t, root, "ghost")
	if err == nil {
		t.Fatalf("expected error, stdout: %s", stdout)
	}
	requireLines(t, stdout,
		"ghost: configuration PASS",
		"ghost: authentication PASS not_managed",
		"ghost: startup SKIPPED previous step failed",
		"ghost: transport SKIPPED previous step failed",
		"ghost: initialization SKIPPED previous step failed",
		"ghost: tools/list SKIPPED previous step failed",
		"ghost: cleanup PASS no child process",
		"FAIL",
	)
	if !strings.Contains(stdout, "ghost: executable FAIL") {
		t.Fatalf("stdout: %s", stdout)
	}
	if strings.Contains(stdout, "ghost: startup PASS") {
		t.Fatalf("started a missing executable:\n%s", stdout)
	}
}

func TestExecuteCleanupAfterStdoutClosed(t *testing.T) {
	root := t.TempDir()
	beat := filepath.Join(root, "heartbeat")
	writeConfig(t, root, map[string]any{
		"closer": map[string]any{
			"type":    "stdio",
			"command": testExecutable(t),
			"env": map[string]string{
				"AGENTCFG_MCPTEST_HELPER":    "1",
				"AGENTCFG_MCPTEST_MODE":      "close-stdout",
				"AGENTCFG_MCPTEST_HEARTBEAT": beat,
			},
		},
	})
	start := time.Now()
	stdout, stderr, err := runExecute(t, root, "closer")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected failure\nstdout: %s\nstderr: %s", stdout, stderr)
	}
	if elapsed > 8*time.Second {
		t.Fatalf("cleanup waited %s, stdout: %s", elapsed, stdout)
	}
	requireLines(t, stdout,
		"closer: startup PASS",
		"closer: initialization FAIL process closed its output",
		"closer: tools/list SKIPPED previous step failed",
		"closer: cleanup PASS",
		"FAIL",
	)
	if _, err := os.Stat(beat); err != nil {
		t.Fatalf("helper did not start: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	deadline := time.Now().Add(time.Second)
	stable := 0
	var previous []byte
	for time.Now().Before(deadline) {
		current, err := os.ReadFile(beat)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(previous, current) {
			stable++
			if stable >= 3 {
				return
			}
		} else {
			stable = 0
			previous = append([]byte(nil), current...)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("child still writing heartbeat after cleanup\nstdout: %s\nstderr: %s", stdout, stderr)
}

func TestExecuteStreamableHTTPNotContacted(t *testing.T) {
	root := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("HTTP server contacted without --network")
	}))
	defer server.Close()
	writeConfig(t, root, map[string]any{
		"remote": map[string]any{
			"type":    "streamable-http",
			"url":     server.URL + "/mcp?token=hidden-value",
			"headers": map[string]string{"Authorization": "Bearer hidden-value"},
		},
	})
	start := time.Now()
	stdout, stderr, err := runExecute(t, root, "remote")
	if err != nil {
		t.Fatalf("execute: %v\nstderr: %s\nstdout: %s", err, stderr, stdout)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("http test took %s, stdout: %s", time.Since(start), stdout)
	}
	if strings.Contains(stdout+stderr, "hidden-value") {
		t.Fatal("URL token exposed")
	}
	requireLines(t, stdout,
		"remote: configuration PASS",
		"remote: executable SKIPPED no local executable",
		"remote: authentication PASS not_managed",
		"remote: startup SKIPPED HTTP URL not contacted (use --network)",
		"remote: transport SKIPPED HTTP URL not contacted (use --network)",
		"remote: initialization SKIPPED HTTP URL not contacted (use --network)",
		"remote: tools/list SKIPPED HTTP URL not contacted (use --network)",
		"remote: cleanup PASS no child process",
		"PASS",
	)
}

func TestExecuteLoginRequiredDoesNotFail(t *testing.T) {
	root := t.TempDir()
	const endpoint = "https://mcp.example.test/mcp"
	writeConfig(t, root, map[string]any{
		"remote": map[string]any{
			"type": "streamable-http",
			"url":  endpoint,
			"oauth": map[string]any{
				"account":     "work",
				"clientId":    "agentcfg-client",
				"issuer":      "https://auth.example.test",
				"redirectUrl": "http://127.0.0.1:48761/callback",
				"scopes":      []string{"tools.read"},
			},
		},
	})
	stdout, stderr, err := runExecute(t, root, "remote")
	if err != nil {
		t.Fatalf("login required failed the command: %v\nstderr: %s\nstdout: %s", err, stderr, stdout)
	}
	if !strings.Contains(stdout, "remote: authentication LOGIN REQUIRED") &&
		!strings.Contains(stdout, "remote: authentication STORE UNAVAILABLE") &&
		!strings.Contains(stdout, "remote: authentication STORE ERROR") {
		t.Fatalf("stdout: %s\nstderr: %s", stdout, stderr)
	}
	if !strings.Contains(stdout, "HTTP URL not contacted (use --network)") {
		t.Fatalf("stdout: %s", stdout)
	}
	if strings.HasSuffix(strings.TrimSpace(stdout), "FAIL") {
		t.Fatalf("stdout: %s", stdout)
	}
	if _, err := os.Stat(filepath.Join(root, ".agentcfg", "credentials")); err == nil {
		t.Fatal("authentication created a credential directory")
	}
}

func TestExecuteAll(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, map[string]any{
		"broken": map[string]any{
			"type":    "stdio",
			"command": "agentcfg-mcptest-missing-executable",
		},
		"remote": map[string]any{
			"type": "streamable-http",
			"url":  "http://example.test/mcp",
		},
	})
	stdout, _, err := runExecute(t, root, "--all")
	if err == nil {
		t.Fatalf("expected failure, stdout: %s", stdout)
	}
	broken := strings.Index(stdout, "broken: configuration PASS")
	remote := strings.Index(stdout, "remote: configuration PASS")
	if broken < 0 || remote < 0 || broken > remote {
		t.Fatalf("servers were not both tested in order:\n%s", stdout)
	}
	if !strings.Contains(stdout, "remote: startup SKIPPED HTTP URL not contacted (use --network)") {
		t.Fatalf("stdout: %s", stdout)
	}
	if !strings.HasSuffix(strings.TrimSpace(stdout), "FAIL") {
		t.Fatalf("stdout: %s", stdout)
	}
}

func TestExecuteMissingServer(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, map[string]any{
		"demo": map[string]any{"type": "stdio", "command": "agentcfg-mcptest-missing-executable"},
	})
	stdout, _, err := runExecute(t, root, "other")
	if err == nil {
		t.Fatal("expected missing server error")
	}
	requireLines(t, stdout,
		"other: configuration FAIL server is not configured",
		"other: cleanup PASS no child process",
		"FAIL",
	)
}

func TestExecuteConfigurationMissingFields(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, map[string]any{
		"bad":     map[string]any{"type": "stdio"},
		"badhttp": map[string]any{"type": "streamable-http"},
	})
	for _, name := range []string{"bad", "badhttp"} {
		stdout, stderr, err := runExecute(t, root, name)
		if err == nil {
			t.Fatalf("%s: expected error\n%s", name, stdout)
		}
		if !strings.Contains(stdout, name+": configuration FAIL") {
			t.Fatalf("%s stdout: %s\nstderr: %s", name, stdout, stderr)
		}
		if strings.Contains(stdout, name+": startup PASS") {
			t.Fatalf("%s started: %s", name, stdout)
		}
		if !strings.HasSuffix(strings.TrimSpace(stdout), "FAIL") {
			t.Fatalf("%s stdout: %s", name, stdout)
		}
	}
}

func TestExecuteUsageAndEmptyAll(t *testing.T) {
	root := t.TempDir()
	if _, _, err := runExecute(t, root); err == nil {
		t.Fatal("expected usage error")
	}
	stdout, _, err := runExecute(t, root, "--all")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(stdout) != "PASS" {
		t.Fatalf("stdout: %s", stdout)
	}
}

func TestResolveExecutableDoesNotShellSplit(t *testing.T) {
	if _, err := upstream.ResolveExecutable(config.Server{Command: "go version"}); err == nil {
		t.Fatal("command line was resolved as an executable")
	}
	missing := filepath.Join(t.TempDir(), "missing.exe")
	if _, err := upstream.ResolveExecutable(config.Server{Command: missing}); err == nil {
		t.Fatal("missing absolute file resolved")
	}
}

func TestConfigurationRequiresTransportFields(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, map[string]any{
		"stdio": config.Server{Type: "stdio"},
		"http":  config.Server{Type: "streamable-http"},
		"sse":   config.Server{Type: "sse", URL: "https://example.test/mcp"},
	})
	out, _, err := runExecute(t, root, "--all")
	if err == nil {
		t.Fatal("invalid definitions were skipped")
	}
	for _, name := range []string{"stdio", "http", "sse"} {
		if !strings.Contains(out, name+": configuration FAIL") {
			t.Fatalf("no configuration failure reported for %s: %s", name, out)
		}
	}
}

func TestInheritedStdoutInterruptedByDeadline(t *testing.T) {
	root := t.TempDir()
	ready := filepath.Join(root, "ready")
	writeConfig(t, root, map[string]any{
		"launcher": config.Server{Type: "stdio", Command: testExecutable(t), Env: map[string]string{
			"AGENTCFG_MCPTEST_HELPER": "1", "AGENTCFG_MCPTEST_MODE": "launcher", "AGENTCFG_MCPTEST_HEARTBEAT": ready,
		}},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	var out bytes.Buffer
	if err := Execute(ctx, root, []string{"launcher"}, &out, nil); err == nil {
		t.Fatal("launcher did not time out")
	}
	if _, err := os.Stat(ready); err != nil || time.Since(start) > 8*time.Second {
		t.Fatalf("child did not inherit stdout or cleanup took too long: %v, %s", err, out.String())
	}
	requireLines(t, out.String(), "launcher: initialization FAIL context deadline exceeded", "launcher: cleanup PASS")
}

func TestHTTPExplicitCheck(t *testing.T) {
	for _, mode := range []string{"legacy", "modern", "invalid-tools", "error"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				var msg wire.Message
				if json.NewDecoder(r.Body).Decode(&msg) != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var response wire.Message
				switch msg.Method() {
				case "initialize":
					if mode == "modern" {
						response = wire.Error(msg.ID(), -32601, "method not found")
					} else {
						response = wire.Result(msg.ID(), map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{}, "serverInfo": map[string]string{"name": "test", "version": "0"}})
					}
				case "notifications/initialized":
					w.WriteHeader(http.StatusAccepted)
					return
				case "server/discover":
					response = wire.Result(msg.ID(), map[string]any{"supportedVersions": []string{wire.ModernProtocolVersion}})
				case "tools/list":
					if wire.IsModernRequest(msg) != (mode == "modern") {
						t.Error("wrong protocol negotiated")
					}
					response = wire.Result(msg.ID(), map[string]any{"tools": []any{}})
					if mode == "invalid-tools" {
						response = wire.Result(msg.ID(), map[string]any{"other": "secret-value"})
					}
					if mode == "error" {
						response = wire.Error(msg.ID(), -32603, "secret-value")
					}
				default:
					t.Errorf("unexpected method %s", msg.Method())
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()
			writeConfig(t, root, map[string]any{"test": config.Server{Type: "streamable-http", URL: server.URL + "/?api_key=secret-value"}})
			out, diag, err := runExecute(t, root, "test", "--network")
			if strings.Contains(out+diag, "secret-value") {
				t.Fatal("credentials exposed")
			}
			if mode == "legacy" || mode == "modern" {
				if err != nil {
					t.Fatalf("%v\n%s\n%s", err, out, diag)
				}
				requireLines(t, out, "test: initialization PASS", "test: tools/list PASS", "test: cleanup PASS")
			} else if err == nil || !strings.Contains(out, "test: tools/list FAIL") {
				t.Fatalf("invalid result accepted: %s", out)
			}
		})
	}
}

func testExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func writeConfig(t *testing.T, root string, servers map[string]any) {
	t.Helper()
	dir := filepath.Join(root, ".agentcfg")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mcp.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
}

func runExecute(t *testing.T, root string, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := Execute(context.Background(), root, args, &stdout, &stderr)
	return stdout.String(), stderr.String(), err
}

func requireLines(t *testing.T, out string, lines ...string) {
	t.Helper()
	rest := out
	for _, line := range lines {
		index := strings.Index(rest, line+"\n")
		if index < 0 {
			t.Fatalf("missing %q in\n%s", line, out)
		}
		rest = rest[index+len(line)+1:]
	}
}
