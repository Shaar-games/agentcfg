package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentcfg/internal/auth"
	"agentcfg/internal/broker"
	"agentcfg/internal/config"
)

func TestDoctorLocalReportDoesNotDialOrWrite(t *testing.T) {
	t.Setenv("AGENTCFG_OAUTH_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	clearProxyEnv(t)
	var hits atomic.Int32
	var sawAuth atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" {
			sawAuth.Store(true)
		}
		_, _ = w.Write([]byte("BODYSECRETVALUE"))
	}))
	defer server.Close()

	root := t.TempDir()
	remote := "http://leakuser:SUPERSECRETVALUE@" + strings.TrimPrefix(server.URL, "http://") + "/mcp?token=SUPERSECRETVALUE"
	writeFile(t, filepath.Join(root, ".agentcfg", "mcp.json"), fmt.Sprintf(`{
		"mcpServers": {
			"local": {
				"command": "node",
				"args": ["--api-key=ARGSECRET", "--token", "ARGSECRET", "ARGSECRET", "Bearer SUPERSECRETVALUE"],
				"env": {
					"COLOR": "PLAINENVVALUE",
					"API_KEY": "SUPERSECRETVALUE",
					"HTTP_PROXY": "http://leakuser:SUPERSECRETVALUE@127.0.0.1:8080"
				}
			},
			"remote": {
				"url": %q,
				"headers": {
					"Authorization": "Bearer SUPERSECRETVALUE",
					"X-Trace": "HEADERVALUEUNIQUE"
				}
			},
			"private": {
				"type": "streamable-http",
				"url": "http://127.0.0.1:9/private",
				"harnesses": ["cursor"],
				"oauth": {
					"clientId": "fixture-client",
					"redirectUrl": "http://127.0.0.1:9/callback"
				}
			},
			"bad": {"command": ""}
		}
	}`, remote))
	writeFile(t, filepath.Join(root, ".agentcfg", "plugins", "demo", "plugin.json"), `{
		"$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
		"name": "demo",
		"title": "ignored"
	}`)
	writeFile(t, filepath.Join(root, ".agentcfg", "plugins", "broken", "plugin.json"), `{
		"$schema": "https://example.invalid/not-a-plugin-schema",
		"name": "broken"
	}`)
	before := filesOf(t, root)

	stdout, stderr, err := runDoctor(t, root)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 || sawAuth.Load() {
		t.Fatalf("default doctor contacted a server, hits=%d auth=%v", hits.Load(), sawAuth.Load())
	}
	if !reflect.DeepEqual(before, filesOf(t, root)) {
		t.Fatal("doctor modified the configuration fixture")
	}
	forbid(t, "stdout", stdout, "SUPERSECRETVALUE", "leakuser", "BODYSECRETVALUE", "PLAINENVVALUE", "HEADERVALUEUNIQUE")
	forbid(t, "stderr", stderr, "SUPERSECRETVALUE", "leakuser", "BODYSECRETVALUE", "PLAINENVVALUE", "HEADERVALUEUNIQUE")
	for _, part := range []string{
		"AgentCFG Doctor", "\nConfiguration\n", "\nRuntime\n", "\nMCP Servers\n", "\nSuggested actions\n",
		"configuration loaded", "plugin demo", "plugin fault:", "unsupported plugin $schema", "unknown manifest field", "command must contain one executable token",
		"broker stopped", "sync plan can be built", "local  HEALTHY", "remote  HEALTHY", "LOGIN REQUIRED",
		"agentcfg auth login private",
	} {
		if !strings.Contains(stdout, part) {
			t.Fatalf("summary missing %q\n%s", part, stdout)
		}
	}

	report, _, err := runDoctor(t, root, "--report")
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Fatal("report contacted a server")
	}
	forbid(t, "report", report, "SUPERSECRETVALUE", "leakuser", "BODYSECRETVALUE", "ARGSECRET", "PLAINENVVALUE", "HEADERVALUEUNIQUE")
	for _, part := range []string{redactedValue, "LOGIN REQUIRED", "AgentCFG Doctor"} {
		if !strings.Contains(report, part) {
			t.Fatalf("report missing %q\n%s", part, report)
		}
	}

	text, _, err := runDoctor(t, root, "--json")
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Fatal("json contacted a server")
	}
	if !strings.HasPrefix(strings.TrimSpace(text), "{") {
		t.Fatal(text)
	}
	forbid(t, "json", text, "SUPERSECRETVALUE", "leakuser", "BODYSECRETVALUE", "ARGSECRET", "PLAINENVVALUE", "HEADERVALUEUNIQUE")
	for _, part := range []string{`"configuration"`, `"runtime"`, `"servers"`, `"suggestedActions"`, `"pluginFaults"`, redactedValue, "LOGIN REQUIRED"} {
		if !strings.Contains(text, part) {
			t.Fatalf("json missing %q\n%s", part, text)
		}
	}

	var exported, exportErr bytes.Buffer
	exportCtx, exportCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer exportCancel()
	if err := Export(exportCtx, root, []string{"--redacted"}, &exported, &exportErr); err != nil {
		t.Fatal(err)
	}
	if exported.String() != report {
		t.Fatalf("export and --report differ\nexport:\n%s\nreport:\n%s", exported.String(), report)
	}
	if hits.Load() != 0 {
		t.Fatal("export contacted a server")
	}

	filtered, _, err := runDoctor(t, root, "--harness", "codex")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(filtered, "private") || strings.Contains(filtered, "LOGIN REQUIRED") {
		t.Fatalf("harness filter kept a cursor-only server\n%s", filtered)
	}
	if !strings.Contains(filtered, "local  HEALTHY") {
		t.Fatal(filtered)
	}
	cursor, _, err := runDoctor(t, root, "--harness", "cursor", "--server", "private")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cursor, "LOGIN REQUIRED") || strings.Contains(cursor, "local  HEALTHY") {
		t.Fatal(cursor)
	}
	missing, _, err := runDoctor(t, root, "--server", "missing")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(missing, "missing  NOT FOUND") {
		t.Fatal(missing)
	}

	network, networkErr, err := runDoctor(t, root, "network")
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Fatal("network without --server contacted a server")
	}
	if !strings.Contains(network, "proxy configuration only; servers were not contacted") {
		t.Fatal(network)
	}
	if !strings.Contains(network, "detached process environment was not observed") {
		t.Fatal(network)
	}
	forbid(t, "network", network+"\n"+networkErr, "SUPERSECRETVALUE", "leakuser", "BODYSECRETVALUE", "ARGSECRET", "PLAINENVVALUE", "HEADERVALUEUNIQUE")

	probed, probedErr, err := runDoctor(t, root, "network", "--server", "remote")
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 || sawAuth.Load() {
		t.Fatalf("probe hits=%d auth=%v\n%s", hits.Load(), sawAuth.Load(), probed)
	}
	if !strings.Contains(probed, "probe remote: ok") {
		t.Fatal(probed)
	}
	forbid(t, "probe", probed+"\n"+probedErr, "SUPERSECRETVALUE", "leakuser", "BODYSECRETVALUE", "ARGSECRET", "PLAINENVVALUE", "HEADERVALUEUNIQUE")
}

func TestDoctorUsageAndUnreadableConfig(t *testing.T) {
	root := t.TempDir()
	if _, _, err := runDoctor(t, root, "--bogus"); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Execute(context.Background(), root, []string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "agentcfg doctor") {
		t.Fatal(stdout.String())
	}
	stdout.Reset()
	if err := Export(context.Background(), root, nil, &stdout, &stderr); err == nil || err.Error() != "only a redacted export is supported" {
		t.Fatal(err)
	}
	if stdout.Len() != 0 {
		t.Fatal(stdout.String())
	}
	writeFile(t, filepath.Join(root, ".agentcfg", "mcp.json"), "{")
	stdout.Reset()
	err := Execute(context.Background(), root, nil, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "read configuration") {
		t.Fatal(err)
	}
	if stdout.Len() != 0 {
		t.Fatal(stdout.String())
	}
}

func TestDoctorPlanFailureIsAFinding(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, ".agentcfg", "mcp.json"), `{"mcpServers":{"local":{"command":"node"}}}`)
	writeFile(t, filepath.Join(root, ".agentcfg", "sync-user.json"), "{")
	stdout, stderr, err := runDoctor(t, root, "--report")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "sync plan cannot be built") {
		t.Fatal(stdout)
	}
	if !strings.Contains(stderr, "sync plan:") {
		t.Fatal(stderr)
	}
	if !strings.Contains(stdout, "local  HEALTHY") {
		t.Fatal(stdout)
	}
}

func TestDoctorCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout, stderr bytes.Buffer
	err := Execute(ctx, t.TempDir(), nil, &stdout, &stderr)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if stdout.Len() != 0 {
		t.Fatal(stdout.String())
	}
}

func TestDoctorDistinguishesUnavailableAndDisabledServers(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, ".agentcfg", "mcp.json"), `{"mcpServers":{
		"broken":{"command":""},
		"absent":{"command":"does-not-exist-agentcfg-test"},
		"remote":{"url":"https://example.invalid/mcp"}
	}}`)
	writeFile(t, filepath.Join(root, ".agentcfg", "agentcfg.json"), `{"harnesses":["codex"]}`)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--server", "broken"}, "INVALID CONFIGURATION"},
		{[]string{"--server", "absent"}, "EXECUTABLE UNAVAILABLE"},
		{[]string{"network", "--server", "remote", "--harness", "cursor"}, "NOT ENABLED"},
	} {
		out, _, err := runDoctor(t, root, tc.args...)
		if err != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%v: %v %s", tc.args, err, out)
		}
	}
}

func TestParseDoctorArgs(t *testing.T) {
	opt, err := parseDoctorArgs([]string{"--server", "network"})
	if err != nil || opt.network || opt.server != "network" {
		t.Fatalf("server value named network: %+v %v", opt, err)
	}
	opt, err = parseDoctorArgs([]string{"doctor", "network", "--server", "demo", "--json"})
	if err != nil || !opt.network || opt.server != "demo" || !opt.json {
		t.Fatalf("network subcommand: %+v %v", opt, err)
	}
	if _, err = parseDoctorArgs([]string{"--server"}); err == nil {
		t.Fatal("missing server value")
	}
}

func TestServerStatus(t *testing.T) {
	server := config.Server{Name: "alpha", Type: "stdio", Command: "node"}
	id, err := broker.ConfigID(server)
	if err != nil {
		t.Fatal(err)
	}
	backend := &broker.BackendStatus{Name: "alpha", ConfigID: id}
	status, actions, generation := serverStatus(server, auth.Summary{State: auth.SummaryNotManaged}, backend)
	if status != "HEALTHY" || generation != "current" || actions != nil {
		t.Fatalf("current id: %s %v %s", status, actions, generation)
	}
	backend.ConfigID = ""
	status, actions, generation = serverStatus(server, auth.Summary{State: auth.SummaryNotManaged}, backend)
	if status != "HEALTHY" || generation != "unknown" || len(actions) != 0 {
		t.Fatalf("empty id: %s %v %s", status, actions, generation)
	}
	backend.ConfigID = "other"
	status, actions, generation = serverStatus(server, auth.Summary{State: auth.SummaryNotManaged}, backend)
	if status != "RESTART REQUIRED" || generation != "stale" || len(actions) != 1 || actions[0] != "agentcfg restart alpha" {
		t.Fatalf("stale id: %s %v %s", status, actions, generation)
	}
	status, actions, generation = serverStatus(server, auth.Summary{State: auth.SummaryLoginRequired}, backend)
	if status != "LOGIN REQUIRED, RESTART REQUIRED" || generation != "stale" {
		t.Fatalf("login and stale: %s %s", status, generation)
	}
	if len(actions) != 2 || actions[0] != "agentcfg auth login alpha" || actions[1] != "agentcfg restart alpha" {
		t.Fatal(actions)
	}
	status, actions, _ = serverStatus(server, auth.Summary{State: auth.SummaryLoginRequired, LoginCommand: "agentcfg auth login 'odd name'"}, nil)
	if status != "LOGIN REQUIRED" || len(actions) != 1 || actions[0] != "agentcfg auth login 'odd name'" {
		t.Fatalf("login command: %s %v", status, actions)
	}
	status, _, _ = serverStatus(server, auth.Summary{State: auth.SummaryStoreUnavailable, Label: "credential store unavailable"}, nil)
	if status != "CREDENTIAL STORE UNAVAILABLE" {
		t.Fatal(status)
	}
	status, actions, _ = serverStatus(server, auth.Summary{State: auth.SummaryCredentialsSaved}, nil)
	if status != "HEALTHY" || actions != nil {
		t.Fatalf("saved credentials: %s %v", status, actions)
	}
}

func TestRedactSecrets(t *testing.T) {
	got := redactURL("http://leakuser:SUPERSECRETVALUE@127.0.0.1:9/mcp?token=SUPERSECRETVALUE&keep=yes")
	if strings.Contains(got, "SUPERSECRETVALUE") || strings.Contains(got, "leakuser") {
		t.Fatal(got)
	}
	if !strings.Contains(got, "127.0.0.1:9") || !strings.Contains(got, redactedValue) || strings.Contains(got, "keep=yes") {
		t.Fatal(got)
	}
	for _, secretURL := range []string{"https://example.test/PRIVATE?code=PRIVATE#PRIVATE", "https://user:PRIVATE@%zz"} {
		if strings.Contains(redactString(secretURL), "PRIVATE") {
			t.Fatal("URL secret escaped redaction")
		}
	}
	got = redactString("note Bearer SUPERSECRETVALUE end")
	if strings.Contains(got, "SUPERSECRETVALUE") || !strings.Contains(got, "Bearer "+redactedValue) {
		t.Fatal(got)
	}
	for _, key := range []string{"token", "API_KEY", "api-key", "Authorization", "client_secret", "password", "credential"} {
		if !secretKey(key) {
			t.Fatalf("expected secret key %s", key)
		}
	}
	for _, key := range []string{"COLOR", "HTTP_PROXY", "NO_PROXY"} {
		if secretKey(key) {
			t.Fatalf("expected ordinary key %s", key)
		}
	}
	set, host := endpointState("HTTP_PROXY", "http://leakuser:SUPERSECRETVALUE@127.0.0.1:8080")
	if !set || host != "127.0.0.1:8080" || strings.Contains(host, "leakuser") {
		t.Fatalf("proxy host %v %q", set, host)
	}
}

func TestReportRendersPluginFaults(t *testing.T) {
	var buf bytes.Buffer
	view := report{
		Title: "AgentCFG Doctor",
		Configuration: configurationReport{
			Loaded:   true,
			Warnings: []string{"demo: check"},
			Faults:   []string{"demo: broken manifest"},
			Plugins:  []pluginReport{{Name: "demo", Version: "1.2.3", Fault: "broken manifest", Hooks: []string{"SessionStart"}}},
			Plan:     planReport{Built: true, Changes: 2},
		},
		Runtime: runtimeReport{Broker: "stopped", Backends: []backendReport{}},
		Servers: []serverReport{},
		Actions: []string{},
	}
	if err := writeText(&buf, view, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, part := range []string{"AgentCFG Doctor", "Configuration", "Runtime", "MCP Servers", "Suggested actions", "plugin demo 1.2.3", "fault: broken manifest", "plugin fault: demo: broken manifest", "hooks: SessionStart"} {
		if !strings.Contains(out, part) {
			t.Fatalf("missing %q\n%s", part, out)
		}
	}
}

func runDoctor(t *testing.T, root string, args ...string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	err := Execute(ctx, root, args, &stdout, &stderr)
	return stdout.String(), stderr.String(), err
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func filesOf(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		out[rel] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func forbid(t *testing.T, label, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Fatalf("%s contains %q\n%s", label, secret, text)
		}
	}
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy"} {
		t.Setenv(key, "")
	}
}
