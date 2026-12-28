package config

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpproxy"
)

func parseProxy(raw json.RawMessage) (map[string]string, error) {
	values, err := stringMap(raw, "proxy")
	if err != nil {
		return nil, err
	}
	for _, key := range sortedKeys(values) {
		value := values[key]
		if strings.ContainsAny(value, "\r\n\x00") {
			return nil, fmt.Errorf("invalid proxy value for %s", key)
		}
		switch key {
		case "HTTP_PROXY", "HTTPS_PROXY":
			if value == "" {
				continue
			}
			u, err := url.Parse(value)
			if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") ||
				u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
				return nil, fmt.Errorf("invalid %s proxy URL", key)
			}
		case "NO_PROXY":
		default:
			return nil, fmt.Errorf("unknown proxy setting %q", key)
		}
	}
	return values, nil
}

// ProxyForServer uses the same bypass and CGI rules as net/http without
// changing process-wide environment variables or caching another server's settings.
func ProxyForServer(server Server) func(*http.Request) (*url.URL, error) {
	cfg := httpproxy.FromEnvironment()
	if value, ok := server.Env["HTTP_PROXY"]; ok {
		cfg.HTTPProxy = value
	}
	if value, ok := server.Env["HTTPS_PROXY"]; ok {
		cfg.HTTPSProxy = value
	}
	if value, ok := server.Env["NO_PROXY"]; ok {
		cfg.NoProxy = value
	}
	resolve := cfg.ProxyFunc()
	return func(req *http.Request) (*url.URL, error) { return resolve(req.URL) }
}
