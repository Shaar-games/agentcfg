// Package mcptest checks configured MCP servers without contacting the network.
// Stdio servers are exercised on pipes this process creates. Streamable HTTP
// URLs are reported and left uncontacted.
package mcptest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"agentcfg/internal/auth"
	"agentcfg/internal/config"
	"agentcfg/internal/wire"
)

const (
	protocolVersion = "2025-11-25"
	serverTimeout   = 10 * time.Second

	stepConfiguration  = "configuration"
	stepExecutable     = "executable"
	stepAuthentication = "authentication"
	stepStartup        = "startup"
	stepTransport      = "transport"
	stepInitialization = "initialization"
	stepTools          = "tools/list"
	stepCleanup        = "cleanup"

	usageText = "usage: test <server> | test --all"
)

// Execute runs `test <server>` or `test --all` against canonical configuration
// loaded from root. The step report is written to stdout. Child diagnostics
// and load warnings go to stderr. A non-nil error means a tested server failed
// a step other than local authentication. login_required is not an error.
func Execute(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	all, name, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return err
	}
	cfg, err := config.Load(root)
	if err != nil {
		fmt.Fprintf(stderr, "load configuration: %s\n", err.Error())
		return err
	}
	for _, warning := range cfg.Warnings {
		fmt.Fprintln(stderr, warning)
	}
	var servers []config.Server
	if all {
		servers = configuredServers(cfg)
	} else if server, ok := cfg.Servers[name]; ok {
		servers = []config.Server{server}
	} else {
		return failUnconfigured(stdout, cfg, name)
	}

	var failed []string
	for _, server := range servers {
		if err := ctx.Err(); err != nil {
			fmt.Fprintln(stdout, "FAIL")
			return err
		}
		if testServer(ctx, root, server, stdout, stderr) {
			failed = append(failed, server.Name)
		}
	}
	if len(failed) > 0 {
		fmt.Fprintln(stdout, "FAIL")
		return fmt.Errorf("test failed: %s", strings.Join(failed, ", "))
	}
	fmt.Fprintln(stdout, "PASS")
	return nil
}

func parseArgs(args []string) (all bool, name string, err error) {
	if len(args) > 0 && args[0] == "test" {
		args = args[1:]
	}
	switch {
	case len(args) == 1 && args[0] == "--all":
		return true, "", nil
	case len(args) == 1 && args[0] != "" && !strings.HasPrefix(args[0], "-"):
		return false, args[0], nil
	default:
		return false, "", errors.New(usageText)
	}
}

func configuredServers(cfg *config.Config) []config.Server {
	names := make([]string, 0, len(cfg.Servers))
	for name := range cfg.Servers {
		names = append(names, name)
	}
	sortStrings(names)
	servers := make([]config.Server, 0, len(names))
	for _, name := range names {
		servers = append(servers, cfg.Servers[name])
	}
	return servers
}

func failUnconfigured(stdout io.Writer, cfg *config.Config, name string) error {
	reason := "server is not configured"
	needle := "server " + strconv.Quote(name) + ":"
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, needle) {
			reason = warning
			break
		}
	}
	report(stdout, name, stepConfiguration, "FAIL", reason)
	skip(stdout, name, "previous step failed", stepExecutable, stepAuthentication, stepStartup, stepTransport, stepInitialization, stepTools)
	report(stdout, name, stepCleanup, "PASS", "no child process")
	fmt.Fprintln(stdout, "FAIL")
	return fmt.Errorf("server %q is not configured", name)
}

// testServer reports every step for one server. It returns true when a step
// other than local authentication failed.
func testServer(ctx context.Context, root string, server config.Server, stdout, stderr io.Writer) (failed bool) {
	ctx, cancel := context.WithTimeout(ctx, serverTimeout)
	defer cancel()

	var child *session
	defer func() {
		// Cleanup runs on every return, including a failed earlier step.
		if err := child.shutdown(); err != nil {
			report(stdout, server.Name, stepCleanup, "FAIL", err.Error())
			failed = true
			return
		}
		if child == nil {
			report(stdout, server.Name, stepCleanup, "PASS", "no child process")
			return
		}
		report(stdout, server.Name, stepCleanup, "PASS", "")
	}()

	if err := validateConfiguration(server); err != nil {
		report(stdout, server.Name, stepConfiguration, "FAIL", err.Error())
		skip(stdout, server.Name, "previous step failed", stepExecutable, stepAuthentication, stepStartup, stepTransport, stepInitialization, stepTools)
		return true
	}
	report(stdout, server.Name, stepConfiguration, "PASS", "")

	command := ""
	if kindOf(server) == kindHTTP {
		report(stdout, server.Name, stepExecutable, "SKIPPED", "no local executable")
	} else if resolved, err := resolveExecutable(server.Command); err != nil {
		report(stdout, server.Name, stepExecutable, "FAIL", err.Error())
		runAuthentication(ctx, root, server, stdout)
		skip(stdout, server.Name, "previous step failed", stepStartup, stepTransport, stepInitialization, stepTools)
		return true
	} else {
		command = resolved
		report(stdout, server.Name, stepExecutable, "PASS", "")
	}

	if runAuthentication(ctx, root, server, stdout) {
		skip(stdout, server.Name, "previous step failed", stepStartup, stepTransport, stepInitialization, stepTools)
		return true
	}
	if kindOf(server) == kindHTTP {
		reason := "HTTP URL not contacted: " + server.URL
		skip(stdout, server.Name, reason, stepStartup, stepTransport, stepInitialization, stepTools)
		return false
	}

	started, err := startChild(ctx, cancel, server, command, stderr)
	if err != nil {
		report(stdout, server.Name, stepStartup, "FAIL", err.Error())
		skip(stdout, server.Name, "previous step failed", stepTransport, stepInitialization, stepTools)
		return true
	}
	child = started
	report(stdout, server.Name, stepStartup, "PASS", "")

	reader := wire.NewReader(child.stdout)
	writer := wire.NewWriter(child.stdin)
	if err := writer.Write(rpcRequest(1, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "agentcfg", "version": "dev"},
	})); err != nil {
		report(stdout, server.Name, stepTransport, "FAIL", err.Error())
		skip(stdout, server.Name, "previous step failed", stepInitialization, stepTools)
		return true
	}
	report(stdout, server.Name, stepTransport, "PASS", "")

	if _, err := readResult(ctx, reader, 1); err != nil {
		report(stdout, server.Name, stepInitialization, "FAIL", err.Error())
		skip(stdout, server.Name, "previous step failed", stepTools)
		return true
	}
	if err := writer.Write(wire.Notification("notifications/initialized", map[string]any{})); err != nil {
		report(stdout, server.Name, stepInitialization, "FAIL", err.Error())
		skip(stdout, server.Name, "previous step failed", stepTools)
		return true
	}
	report(stdout, server.Name, stepInitialization, "PASS", "")

	if err := writer.Write(rpcRequest(2, "tools/list", map[string]any{})); err != nil {
		report(stdout, server.Name, stepTools, "FAIL", err.Error())
		return true
	}
	if _, err := readResult(ctx, reader, 2); err != nil {
		report(stdout, server.Name, stepTools, "FAIL", err.Error())
		return true
	}
	report(stdout, server.Name, stepTools, "PASS", "")
	return false
}

// runAuthentication records a local credential summary. It never opens a
// browser, refreshes a token, or dials the server. A true result means the
// inspection itself was interrupted and later protocol steps must not run.
func runAuthentication(ctx context.Context, root string, server config.Server, stdout io.Writer) bool {
	summary, err := auth.InspectSummary(ctx, server, auth.Options{Home: root})
	if err != nil {
		report(stdout, server.Name, stepAuthentication, "FAIL", err.Error())
		return true
	}
	switch summary.State {
	case auth.SummaryLoginRequired:
		report(stdout, server.Name, stepAuthentication, "LOGIN REQUIRED", summary.LoginCommand)
	case auth.SummaryStoreUnavailable:
		report(stdout, server.Name, stepAuthentication, "STORE UNAVAILABLE", summary.Message)
	case auth.SummaryStoreError:
		report(stdout, server.Name, stepAuthentication, "STORE ERROR", summary.Message)
	default:
		report(stdout, server.Name, stepAuthentication, "PASS", string(summary.State))
	}
	return false
}

func readResult(ctx context.Context, reader *wire.Reader, id int) (wire.Message, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		message, err := reader.Read()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if errors.Is(err, io.EOF) {
				return nil, errors.New("process closed its output")
			}
			return nil, err
		}
		if !message.HasID() {
			continue
		}
		if err := validateResult(message, id); err != nil {
			return nil, err
		}
		return message, nil
	}
}

func validateResult(message wire.Message, id int) error {
	if raw := message["error"]; len(raw) > 0 && string(raw) != "null" {
		return fmt.Errorf("JSON-RPC error: %s", oneLine(string(raw)))
	}
	raw := message["result"]
	if len(raw) == 0 || string(raw) == "null" {
		return errors.New("JSON-RPC response missing result")
	}
	var value any
	if json.Unmarshal(message.ID(), &value) != nil {
		return errors.New("JSON-RPC response id is invalid")
	}
	number, ok := value.(float64)
	if !ok || number != float64(id) {
		return fmt.Errorf("JSON-RPC response id %s does not match %d", oneLine(string(message.ID())), id)
	}
	return nil
}

func rpcRequest(id int, method string, params any) wire.Message {
	return wire.Message{
		"jsonrpc": wire.Raw("2.0"),
		"id":      wire.Raw(id),
		"method":  wire.Raw(method),
		"params":  wire.Raw(params),
	}
}

func report(w io.Writer, server, step, status, detail string) {
	detail = oneLine(detail)
	if detail == "" {
		fmt.Fprintf(w, "%s: %s %s\n", server, step, status)
		return
	}
	fmt.Fprintf(w, "%s: %s %s %s\n", server, step, status, detail)
}

func skip(w io.Writer, server, reason string, steps ...string) {
	for _, step := range steps {
		report(w, server, step, "SKIPPED", reason)
	}
}

func oneLine(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > 240 {
		return value[:240] + "..."
	}
	return value
}
