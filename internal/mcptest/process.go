package mcptest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"agentcfg/internal/config"
)

const (
	kindStdio = "stdio"
	kindHTTP  = "http"
)

// session is one stdio child. shutdown is safe to call once, including when
// start failed and the pointer is nil.
type session struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.Closer
	logs   <-chan struct{}
	cancel context.CancelFunc
	once   sync.Once
	err    error
}

func (s *session) shutdown() error {
	if s == nil {
		return nil
	}
	s.once.Do(func() {
		// Cancel is the per-server timeout context. CommandContext kills the
		// child when that context ends, and Kill below covers a process that
		// has already closed stdout and would otherwise keep sleeping.
		if s.cancel != nil {
			s.cancel()
		}
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		if s.cmd != nil && s.cmd.Process != nil {
			done := make(chan struct{})
			go func() {
				_ = s.cmd.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				s.err = errors.New("timed out waiting for child process to exit")
			}
			if s.err == nil && s.cmd.ProcessState == nil {
				s.err = errors.New("child process was not reaped")
			}
		}
		if s.stderr != nil {
			_ = s.stderr.Close()
		}
		if s.stdout != nil {
			_ = s.stdout.Close()
		}
		if s.logs != nil {
			select {
			case <-s.logs:
			case <-time.After(2 * time.Second):
				if s.err == nil {
					s.err = errors.New("child diagnostics did not drain")
				}
			}
		}
	})
	return s.err
}

// startChild launches server.Command with server.Args as separate arguments.
// The command string is never joined or passed to a shell.
func startChild(ctx context.Context, cancel context.CancelFunc, server config.Server, command string, stderr io.Writer) (*session, error) {
	if stderr == nil {
		stderr = io.Discard
	}
	env, err := mergeEnv(os.Environ(), server.Env)
	if err != nil {
		return nil, err
	}
	// Args stay a slice. exec.Command does not invoke cmd.exe or sh.
	cmd := exec.CommandContext(ctx, command, server.Args...)
	cmd.Env = env
	if server.Cwd != "" {
		cmd.Dir = server.Cwd
	}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
	configureProcess(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderrPipe.Close()
		return nil, fmt.Errorf("start process: %w", err)
	}
	logs := make(chan struct{})
	go func() {
		defer close(logs)
		_, _ = io.Copy(stderr, stderrPipe)
	}()
	return &session{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderrPipe, logs: logs, cancel: cancel}, nil
}

func validateConfiguration(server config.Server) error {
	switch kindOf(server) {
	case kindStdio:
		if strings.TrimSpace(server.Command) == "" {
			return errors.New("stdio transport requires command")
		}
		if strings.ContainsRune(server.Command, 0) {
			return errors.New("command contains NUL")
		}
		return nil
	case kindHTTP:
		if strings.TrimSpace(server.URL) == "" {
			return errors.New("streamable-http transport requires url")
		}
		return nil
	default:
		if strings.EqualFold(server.Type, "sse") {
			return errors.New("legacy sse transport is unsupported")
		}
		if server.Type == "" {
			return errors.New("transport type is missing")
		}
		return fmt.Errorf("unsupported transport %q", server.Type)
	}
}

func kindOf(server config.Server) string {
	switch strings.ToLower(strings.TrimSpace(server.Type)) {
	case "http", "streamable-http":
		return kindHTTP
	case "stdio":
		return kindStdio
	case "":
		if server.Command == "" && server.URL != "" {
			return kindHTTP
		}
		return kindStdio
	default:
		return "unsupported"
	}
}

// resolveExecutable accepts an absolute regular file or a PATH lookup.
// It does not split spaces, expand globs, or contact the network.
func resolveExecutable(command string) (string, error) {
	if strings.TrimSpace(command) == "" {
		return "", errors.New("command is empty")
	}
	if strings.ContainsAny(command, "\r\n\x00") {
		return "", errors.New("command contains a control character")
	}
	if filepath.IsAbs(command) {
		info, err := os.Stat(command)
		if err != nil {
			return "", fmt.Errorf("executable not found: %w", err)
		}
		if !info.Mode().IsRegular() {
			return "", errors.New("command is not a regular file")
		}
		return command, nil
	}
	path, err := exec.LookPath(command)
	if err != nil {
		return "", fmt.Errorf("executable not found: %w", err)
	}
	return path, nil
}

func mergeEnv(base []string, overrides map[string]string) ([]string, error) {
	values := make(map[string]string, len(base)+len(overrides))
	order := make([]string, 0, len(base)+len(overrides))
	add := func(key, entry string) {
		folded := envKey(key)
		if _, exists := values[folded]; !exists {
			order = append(order, folded)
		}
		values[folded] = entry
	}
	for _, entry := range base {
		key, ok := envEntryKey(entry)
		if !ok {
			continue
		}
		add(key, entry)
	}
	keys := make([]string, 0, len(overrides))
	for key := range overrides {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := overrides[key]
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("invalid environment variable %q", key)
		}
		add(key, key+"="+value)
	}
	out := make([]string, 0, len(order))
	for _, key := range order {
		out = append(out, values[key])
	}
	return out, nil
}

func envEntryKey(entry string) (string, bool) {
	if entry == "" {
		return "", false
	}
	// Windows includes drive working directories named "=C:".
	rest := entry
	separatorAt := 0
	if entry[0] == '=' {
		rest = entry[1:]
		separatorAt = 1
	}
	separator := strings.IndexByte(rest, '=')
	if separator < 0 {
		return "", false
	}
	return entry[:separatorAt+separator], true
}

func envKey(key string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

func sortStrings(values []string) {
	sort.Strings(values)
}
