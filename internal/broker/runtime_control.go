package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"agentcfg/internal/config"
	"agentcfg/internal/ipc"
	"agentcfg/internal/wire"
)

func brokerLog(endpoint ipc.Endpoint) string {
	return filepath.Join(endpoint.Directory, "broker.log")
}

// Restart closes every backend for one configured server and clears that
// server's start suspension. It does not stop the broker. A broker that is
// not already running returns an error and is not started.
func Restart(ctx context.Context, root, server string) error {
	if strings.TrimSpace(server) == "" {
		return fmt.Errorf("MCP server name is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	connection, err := open(ctx, root)
	if err != nil {
		return fmt.Errorf("broker is not reachable: %w", err)
	}
	defer connection.Close()
	request := hello("restart")
	request["server"] = wire.Raw(server)
	_, _, err = exchange(ctx, connection, request)
	return err
}

// Authenticated resumes retries after an explicit login. Login also works
// without a running broker, in which case there is no suspension to reset.
func Authenticated(ctx context.Context, root, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := open(ctx, root)
	if err != nil {
		return ctx.Err()
	}
	defer conn.Close()
	request := hello("authenticated")
	request["server"] = wire.Raw(name)
	_, _, err = exchange(ctx, conn, request)
	return err
}

// Reload rereads canonical configuration and applies idle and request timeouts.
// changedOnly closes backends whose stored configuration identity differs from
// the current definition. A configuration load failure changes nothing. A
// broker that is not already running returns an error and is not started.
func Reload(ctx context.Context, root string, changedOnly bool) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	connection, err := open(ctx, root)
	if err != nil {
		return fmt.Errorf("broker is not reachable: %w", err)
	}
	defer connection.Close()
	request := hello("reload")
	request["changedOnly"] = wire.Raw(changedOnly)
	_, _, err = exchange(ctx, connection, request)
	return err
}

func (s *server) restart(writer *wire.Writer, hello wire.Message) {
	var name string
	if json.Unmarshal(hello["server"], &name) != nil || strings.TrimSpace(name) == "" {
		_ = writer.Write(wire.Message{"error": wire.Raw("restart requires a server name")})
		return
	}
	cfg, err := config.Load(s.root)
	if err != nil {
		_ = writer.Write(wire.Message{"error": wire.Raw(err.Error())})
		return
	}
	if _, ok := cfg.Servers[name]; !ok {
		_ = writer.Write(wire.Message{"error": wire.Raw("unknown MCP server: " + name)})
		return
	}
	s.mu.Lock()
	s.clearSuspensionLocked(name)
	s.invalidateStartsLocked(func(server, _ string) bool { return server == name })
	closing := s.takeMatchingLocked(func(b *backend) bool { return b.name == name })
	s.mu.Unlock()
	closeBackends(closing)
	s.events.add(name, "restart requested", false)
	_ = writer.Write(wire.Message{"ok": wire.Raw(true)})
}

func (s *server) reload(writer *wire.Writer, hello wire.Message) {
	changedOnly, ok := boolField(hello, "changedOnly")
	if !ok {
		_ = writer.Write(wire.Message{"error": wire.Raw("reload changedOnly must be a boolean")})
		return
	}
	cfg, err := config.Load(s.root)
	if err != nil {
		_ = writer.Write(wire.Message{"error": wire.Raw(err.Error())})
		return
	}
	if changedOnly && len(cfg.LoadFaults) != 0 {
		_ = writer.Write(wire.Message{"error": wire.Raw("configuration incomplete; repair plugin errors before reloading changed backends")})
		return
	}
	idle := duration(cfg.Settings.Runtime.IdleTimeout, 5*time.Minute)
	timeout := duration(cfg.Settings.Runtime.RequestTimeout, 5*time.Minute)
	identities := map[string]string{}
	if changedOnly {
		for name, server := range cfg.Servers {
			id, err := ConfigID(server)
			if err != nil {
				_ = writer.Write(wire.Message{"error": wire.Raw("cannot compare server configuration")})
				return
			}
			identities[name] = id
		}
	}
	s.mu.Lock()
	s.idle = idle
	s.timeout = timeout
	s.clearSuspensionLocked("")
	changed := func(name, id string) bool {
		return changedOnly && identities[name] != id
	}
	s.invalidateStartsLocked(changed)
	closing := s.takeMatchingLocked(func(b *backend) bool { return changed(b.name, b.configID) })
	for _, b := range s.backends {
		b.setRequestTimeout(timeout)
	}
	s.mu.Unlock()
	for _, b := range closing {
		s.events.add(b.name, "configuration changed", false)
	}
	closeBackends(closing)
	_ = writer.Write(wire.Message{"ok": wire.Raw(true)})
}

func (s *server) invalidateStartsLocked(match func(string, string) bool) {
	for key, call := range s.inflight {
		if match(call.name, call.configID) {
			call.cancel()
			delete(s.inflight, key)
		}
	}
}

func (s *server) takeMatchingLocked(match func(*backend) bool) []*backend {
	var closing []*backend
	for key, b := range s.backends {
		if match(b) {
			delete(s.backends, key)
			closing = append(closing, b)
		}
	}
	return closing
}

func closeBackends(backends []*backend) {
	for _, b := range backends {
		b.close()
	}
}

func boolField(message wire.Message, name string) (bool, bool) {
	raw, ok := message[name]
	if !ok || len(raw) == 0 {
		return false, true
	}
	if string(raw) == "null" {
		return false, false
	}
	var value bool
	if json.Unmarshal(raw, &value) != nil {
		return false, false
	}
	return value, true
}
