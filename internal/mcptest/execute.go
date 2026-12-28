// Package mcptest exercises MCP servers on a dedicated, short-lived transport.
// Testing a remote endpoint requires an explicit --network.
package mcptest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"agentcfg/internal/auth"
	"agentcfg/internal/config"
	"agentcfg/internal/upstream"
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

	usageText = "usage: agentcfg test [--network] <server> | agentcfg test --all [--network]"
)

// Execute runs `test <server>` or `test --all` against canonical configuration
// loaded from root. Child output, URLs and remote errors may carry credentials.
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
	networkFlag := slices.Index(args, "--network")
	if networkFlag >= 0 {
		args = slices.Delete(slices.Clone(args), networkFlag, networkFlag+1)
	}
	if len(args) != 1 || args[0] == "" || (args[0] != "--all" && strings.HasPrefix(args[0], "-")) {
		return errors.New(usageText)
	}
	cfg, err := config.Load(root)
	if err != nil {
		return errors.New("cannot load configuration; run agentcfg validate")
	}
	if len(cfg.Warnings) != 0 {
		fmt.Fprintln(stderr, "configuration warnings; run agentcfg validate")
	}
	names := args
	if args[0] == "--all" {
		names = append(slices.Collect(maps.Keys(cfg.Servers)), cfg.InvalidServers...)
		slices.Sort(names)
		names = slices.Compact(names)
	}

	var failed []string
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			fmt.Fprintln(stdout, "FAIL")
			return err
		}
		server, ok := cfg.Servers[name]
		if !ok {
			reason := "server is not configured"
			if slices.Contains(cfg.InvalidServers, name) {
				reason = "invalid server definition; run agentcfg validate"
			}
			report(stdout, name, stepConfiguration, "FAIL", reason)
			skip(stdout, name, "previous step failed", stepExecutable, stepAuthentication, stepStartup, stepTransport, stepInitialization, stepTools)
			report(stdout, name, stepCleanup, "PASS", "no child process")
			failed = append(failed, name)
		} else if testServer(ctx, root, server, stdout, networkFlag >= 0) {
			failed = append(failed, name)
		}
	}
	if len(failed) > 0 {
		fmt.Fprintln(stdout, "FAIL")
		return fmt.Errorf("test failed: %s", strings.Join(failed, ", "))
	}
	fmt.Fprintln(stdout, "PASS")
	return nil
}

// testServer reports every step for one server. It returns true when a step
// other than local authentication failed.
func testServer(ctx context.Context, root string, server config.Server, stdout io.Writer, network bool) (failed bool) {
	ctx, cancel := context.WithTimeout(ctx, serverTimeout)
	defer cancel()

	var transport upstream.Transport
	defer func() {
		if transport == nil {
			report(stdout, server.Name, stepCleanup, "PASS", "no child process")
		} else if err := transport.Close(); err != nil {
			report(stdout, server.Name, stepCleanup, "FAIL", "could not close transport")
			failed = true
		} else {
			report(stdout, server.Name, stepCleanup, "PASS", "")
		}
	}()

	report(stdout, server.Name, stepConfiguration, "PASS", "")

	remote := server.Type == "streamable-http"
	if remote {
		report(stdout, server.Name, stepExecutable, "SKIPPED", "no local executable")
	} else if _, err := upstream.ResolveExecutable(server); err != nil {
		report(stdout, server.Name, stepExecutable, "FAIL", "executable missing or inaccessible")
		runAuthentication(ctx, root, server, stdout)
		skip(stdout, server.Name, "previous step failed", stepStartup, stepTransport, stepInitialization, stepTools)
		return true
	} else {
		report(stdout, server.Name, stepExecutable, "PASS", "")
	}

	if runAuthentication(ctx, root, server, stdout) {
		skip(stdout, server.Name, "previous step failed", stepStartup, stepTransport, stepInitialization, stepTools)
		return true
	}
	if remote && !network {
		reason := "HTTP URL not contacted (use --network)"
		skip(stdout, server.Name, reason, stepStartup, stepTransport, stepInitialization, stepTools)
		return false
	}

	var err error
	transport, err = upstream.StartWithOAuth(ctx, server, io.Discard, auth.Options{Home: root})
	if err != nil {
		report(stdout, server.Name, stepStartup, "FAIL", "could not start MCP transport")
		skip(stdout, server.Name, "previous step failed", stepTransport, stepInitialization, stepTools)
		return true
	}
	report(stdout, server.Name, stepStartup, "PASS", "")

	if err := transport.Write(rpcRequest(1, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "agentcfg", "version": "dev"},
	})); err != nil {
		report(stdout, server.Name, stepTransport, "FAIL", "could not send initialize")
		skip(stdout, server.Name, "previous step failed", stepInitialization, stepTools)
		return true
	}
	result, err := readResult(ctx, transport, 1)
	if remote && err != nil && !errors.Is(err, errMethodNotFound) {
		report(stdout, server.Name, stepTransport, "FAIL", err.Error())
		skip(stdout, server.Name, "previous step failed", stepInitialization, stepTools)
		return true
	}
	report(stdout, server.Name, stepTransport, "PASS", "")
	meta, err := initialize(ctx, transport, result, err)
	if err != nil {
		report(stdout, server.Name, stepInitialization, "FAIL", err.Error())
		skip(stdout, server.Name, "previous step failed", stepTools)
		return true
	}
	report(stdout, server.Name, stepInitialization, "PASS", "")

	if err := transport.Write(rpcRequest(3, "tools/list", meta)); err != nil {
		report(stdout, server.Name, stepTools, "FAIL", "could not send tools/list")
		return true
	}
	result, err = readResult(ctx, transport, 3)
	if err != nil {
		report(stdout, server.Name, stepTools, "FAIL", err.Error())
		return true
	}
	type tool struct{ Name string }
	var list struct{ Tools []tool }
	if json.Unmarshal(result, &list) != nil || list.Tools == nil || slices.Contains(list.Tools, tool{}) {
		report(stdout, server.Name, stepTools, "FAIL", "missing or invalid tools array")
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

var errMethodNotFound = errors.New("JSON-RPC method not found")

func initialize(ctx context.Context, transport upstream.Transport, result json.RawMessage, err error) (map[string]any, error) {
	if errors.Is(err, errMethodNotFound) {
		// Stateless servers have no initialize handshake. Only probe after an
		// explicit rejection, never in response to a transport failure.
		params := map[string]any{"_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion":    wire.ModernProtocolVersion,
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}}
		if err := transport.Write(rpcRequest(2, "server/discover", params)); err != nil {
			return nil, errors.New("could not send server/discover")
		}
		discovery, err := readResult(ctx, transport, 2)
		if err != nil {
			return nil, err
		}
		supported, err := wire.SupportsModern(discovery)
		if err != nil || !supported {
			return nil, errors.New("incompatible MCP discovery response")
		}
		return params, nil
	}
	if err != nil {
		return nil, err
	}
	var response struct{ ProtocolVersion string }
	if json.Unmarshal(result, &response) != nil || !slices.Contains([]string{"2024-11-05", "2025-03-26", "2025-06-18", protocolVersion}, response.ProtocolVersion) {
		return nil, errors.New("missing or unsupported MCP protocol version")
	}
	if err := transport.Write(wire.Notification("notifications/initialized", map[string]any{})); err != nil {
		return nil, errors.New("could not send initialized notification")
	}
	return map[string]any{}, nil
}

func readResult(ctx context.Context, transport upstream.Transport, id int) (json.RawMessage, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		message, err := transport.Read()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if errors.Is(err, io.EOF) {
				return nil, errors.New("process closed its output")
			}
			return nil, errors.New("invalid or unreadable MCP response")
		}
		if !message.HasID() {
			continue
		}
		if message.Method() != "" {
			reply := wire.Error(message.ID(), -32601, "method not found")
			if message.Method() == "ping" {
				reply = wire.Result(message.ID(), map[string]any{})
			}
			if err := transport.Write(reply); err != nil {
				return nil, errors.New("could not send MCP callback response")
			}
			continue
		}
		var got int
		if json.Unmarshal(message.ID(), &got) != nil || got != id {
			return nil, errors.New("JSON-RPC response id mismatch")
		}
		if raw := message["error"]; len(raw) > 0 && string(raw) != "null" {
			var failure struct{ Code int }
			if json.Unmarshal(raw, &failure) != nil {
				return nil, errors.New("invalid JSON-RPC error")
			}
			if failure.Code == -32601 {
				return nil, errMethodNotFound
			}
			return nil, fmt.Errorf("JSON-RPC error %d", failure.Code)
		}
		raw := message["result"]
		if len(raw) == 0 || string(raw) == "null" {
			return nil, errors.New("JSON-RPC response missing result")
		}
		return raw, nil
	}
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
