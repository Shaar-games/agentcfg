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

// LogPath is the broker log file for this source root. The broker creates the
// file when it starts; this does not start a broker or create the file.
func LogPath(root string) (string, error) {
	endpoint, err := ipc.ForRoot(root)
	if err != nil {
		return "", err
	}
	return brokerLog(endpoint), nil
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
	closing := s.takeMatchingLocked(func(b *backend) bool { return b.name == name })
	s.mu.Unlock()
	closeBackends(closing)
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
	idle := duration(cfg.Settings.Runtime.IdleTimeout, 5*time.Minute)
	timeout := duration(cfg.Settings.Runtime.RequestTimeout, 5*time.Minute)
	identities := map[string]configIdentity{}
	if changedOnly {
		for name, server := range cfg.Servers {
			id, err := ConfigID(server)
			if err != nil {
				identities[name] = configIdentity{comparable: false}
				continue
			}
			identities[name] = configIdentity{id: id, comparable: true}
		}
	}
	s.mu.Lock()
	s.idle = idle
	s.timeout = timeout
	s.clearSuspensionLocked("")
	var closing []*backend
	var kept []*backend
	for key, b := range s.backends {
		if changedOnly && staleBackend(b, identities) {
			delete(s.backends, key)
			closing = append(closing, b)
			continue
		}
		kept = append(kept, b)
	}
	s.mu.Unlock()
	for _, b := range kept {
		b.setRequestTimeout(timeout)
	}
	closeBackends(closing)
	_ = writer.Write(wire.Message{"ok": wire.Raw(true)})
}

type configIdentity struct {
	id         string
	comparable bool
}

func staleBackend(b *backend, identities map[string]configIdentity) bool {
	identity, ok := identities[b.name]
	if !ok {
		return true
	}
	if !identity.comparable {
		return false
	}
	return identity.id != b.configID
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
