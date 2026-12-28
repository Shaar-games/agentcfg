package doctor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentcfg/internal/broker"
	"agentcfg/internal/config"
)

func TestNetworkProxyConfiguration(t *testing.T) {
	clearProxyEnv(t)
	// Windows stores HTTP_PROXY and http_proxy as one variable, so the
	// lowercase name must not be cleared after the value is set.
	t.Setenv("HTTP_PROXY", "http://leakuser:SUPERSECRETVALUE@127.0.0.1:8080")
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	root := t.TempDir()
	t.Setenv("SSL_CERT_FILE", filepath.Join(root, "profile", "alice", "corp.pem"))
	t.Setenv("SSL_CERT_DIR", "")
	t.Setenv("REQUESTS_CA_BUNDLE", "")
	writeFile(t, filepath.Join(root, ".agentcfg", "mcp.json"), `{
		"mcpServers": {
			"alpha": {
				"command": "node",
				"env": {"HTTP_PROXY": "http://otheruser:SUPERSECRETVALUE@127.0.0.1:9090"}
			}
		}
	}`)
	writeFile(t, filepath.Join(root, ".cursor", "mcp.json"), `{"mcpServers":{"alpha":{"command":"node","env":{"HTTP_PROXY":"http://internal:PRIVATE@native.example"}}}}`)
	stdout, stderr, err := runDoctor(t, root, "network")
	if err != nil {
		t.Fatal(err)
	}
	combined := stdout + "\n" + stderr
	forbid(t, "proxy", combined, "SUPERSECRETVALUE", "leakuser", "otheruser", "alice", "http://", "PRIVATE", "native.example")
	for _, part := range []string{
		"detached process environment was not observed",
		"proxy configuration only; servers were not contacted",
		"process HTTP proxy: set",
		"process HTTPS proxy: unset",
		"cursor native alpha differs in HTTP_PROXY",
		"process NO_PROXY: localhost,127.0.0.1",
		"SSL_CERT_FILE: set (corp.pem)",
		"SSL_CERT_DIR: unset",
		"REQUESTS_CA_BUNDLE: unset",
		"alpha HTTP_PROXY: server set (127.0.0.1:9090), process set (127.0.0.1:8080), hosts differ",
		"alpha NO_PROXY: server unset, process set (localhost,127.0.0.1)",
	} {
		if !strings.Contains(stdout, part) {
			t.Fatalf("missing %q\n%s", part, stdout)
		}
	}
	noURL, _, err := runDoctor(t, root, "network", "--server", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(noURL, "server has no URL; no request was sent") {
		t.Fatal(noURL)
	}
	forbid(t, "no url", noURL, "SUPERSECRETVALUE", "leakuser", "otheruser", "alice")
}

func TestNetworkProbeClasses(t *testing.T) {
	clearProxyEnv(t)
	t.Run("proxy status", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("authorization header was sent")
			}
			w.WriteHeader(http.StatusProxyAuthRequired)
			_, _ = w.Write([]byte("SUPERSECRETVALUE"))
		}))
		defer server.Close()
		result := probeServer(context.Background(), config.Server{Name: "remote", URL: server.URL})
		if result.Class != "proxy" || strings.Contains(result.Detail, "SUPERSECRETVALUE") {
			t.Fatalf("%+v", result)
		}
	})
	t.Run("tls", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()
		result := probeServer(context.Background(), config.Server{Name: "remote", URL: server.URL})
		if result.Class != "tls" {
			t.Fatalf("%+v", result)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer server.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		started := time.Now()
		result := probeServer(ctx, config.Server{Name: "slow", URL: server.URL})
		if time.Since(started) > 4*time.Second {
			t.Fatal("probe waited for the full client timeout")
		}
		if result.Class != "timeout" {
			t.Fatalf("%+v", result)
		}
	})
	t.Run("credential redirect", func(t *testing.T) {
		var secondHits atomic.Int32
		second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			secondHits.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer second.Close()
		target, err := url.Parse(second.URL)
		if err != nil {
			t.Fatal(err)
		}
		var firstHits atomic.Int32
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			firstHits.Add(1)
			http.Redirect(w, r, "http://leakuser:SUPERSECRETVALUE@"+target.Host+"/taken", http.StatusFound)
		}))
		defer first.Close()
		result := probeServer(context.Background(), config.Server{Name: "remote", URL: first.URL})
		if result.Class != "http" || !strings.Contains(result.Detail, "redirect containing credentials was not followed") {
			t.Fatalf("%+v", result)
		}
		if strings.Contains(result.Detail, "SUPERSECRETVALUE") || strings.Contains(result.Detail, "leakuser") {
			t.Fatal(result.Detail)
		}
		if firstHits.Load() != 1 || secondHits.Load() != 0 {
			t.Fatalf("redirect hits first=%d second=%d", firstHits.Load(), secondHits.Load())
		}
	})
}

func TestClassifyProbeWithoutDialing(t *testing.T) {
	dnsErr := &url.Error{Op: "Get", URL: "https://mcp.test/mcp", Err: &net.DNSError{Err: "no such host", Name: "mcp.test", IsNotFound: true}}
	if classifyProbe(nil, dnsErr) != "dns" {
		t.Fatal("dns")
	}
	if classifyProbe(nil, context.DeadlineExceeded) != "timeout" {
		t.Fatal("timeout")
	}
	if classifyProbe(nil, timeoutNetError{}) != "timeout" {
		t.Fatal("net timeout")
	}
	if classifyProbe(nil, errors.New("proxyconnect tcp: dial tcp 127.0.0.1:9: connectex")) != "proxy" {
		t.Fatal("proxy connect")
	}
	if classifyProbe(&http.Response{StatusCode: 204}, nil) != "ok" {
		t.Fatal("ok")
	}
	if classifyProbe(&http.Response{StatusCode: 500}, nil) != "http" {
		t.Fatal("http")
	}
	if classifyProbe(&http.Response{StatusCode: 407}, nil) != "proxy" {
		t.Fatal("407")
	}
	if classifyProbe(nil, errCredentialRedirect) != "http" {
		t.Fatal("credential redirect")
	}
}

func TestProxyDiff(t *testing.T) {
	diffs := proxyDiffs(
		broker.ProxySnapshot{HTTPProxy: true, HTTPSProxy: false, NoProxy: "localhost"},
		broker.ProxySnapshot{HTTPProxy: false, HTTPSProxy: false, NoProxy: "localhost"},
	)
	if len(diffs) != 1 || !strings.Contains(diffs[0], "HTTP proxy process set, broker unset") {
		t.Fatal(diffs)
	}
	if proxyDiffs(broker.ProxySnapshot{NoProxy: "localhost"}, broker.ProxySnapshot{NoProxy: "localhost"}) != nil {
		t.Fatal("matching snapshots differ")
	}
}

func TestNetworkProbeUsesServerProxyAndExclusions(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("REQUEST_METHOD", "")
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Hostname() != "mcp.example" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected proxy request or credentials")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer proxy.Close()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, ".agentcfg", "mcp.json"), `{"mcpServers":{
		"remote":{"url":"http://mcp.example/mcp?code=PRIVATE","headers":{"Authorization":"PRIVATE"}},
		"bypass":{"url":"http://mcp.example/mcp"}
	}}`)
	writeFile(t, filepath.Join(root, ".agentcfg", "agentcfg.json"), fmt.Sprintf(`{"serverOverrides":{
		"remote":{"proxy":{"HTTP_PROXY":%q}},
		"bypass":{"proxy":{"HTTP_PROXY":%q,"NO_PROXY":".example"}}
	}}`, proxy.URL, proxy.URL))
	out, diagnostics, err := runDoctor(t, root, "network", "--server", "remote", "--json")
	if err != nil || hits.Load() != 1 || !strings.Contains(out, `"class": "ok"`) {
		t.Fatalf("proxy hits %d: %v %s", hits.Load(), err, out)
	}
	forbid(t, "proxy route", out+diagnostics, "PRIVATE")
	out, _, err = runDoctor(t, root, "network")
	if err != nil || hits.Load() != 1 || !strings.Contains(out, "bypass route: direct") {
		t.Fatalf("NO_PROXY ignored or unexpected probe: %v %s", err, out)
	}
}

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "i/o timeout" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return true }
