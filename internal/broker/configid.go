package broker

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpproxy"

	"agentcfg/internal/config"
)

// ProxySnapshot excludes credentials and URL paths from broker status.
type ProxySnapshot struct {
	HTTPProxy  bool   `json:"httpProxy"`
	HTTPSProxy bool   `json:"httpsProxy"`
	HTTPHost   string `json:"httpHost,omitempty"`
	HTTPSHost  string `json:"httpsHost,omitempty"`
	NoProxy    string `json:"noProxy,omitempty"`
}

// CurrentProxy reads the process environment. It does not open a connection.
func CurrentProxy() ProxySnapshot {
	p := httpproxy.FromEnvironment()
	return ProxySnapshot{
		HTTPProxy: p.HTTPProxy != "", HTTPSProxy: p.HTTPSProxy != "",
		HTTPHost: ProxyHost(p.HTTPProxy), HTTPSHost: ProxyHost(p.HTTPSProxy),
		NoProxy: SafeNoProxy(p.NoProxy),
	}
}

func ProxyHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// SafeNoProxy prints a host list. Entries that look like URLs keep only the host.
func SafeNoProxy(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.ContainsAny(part, "@?#=") || strings.Contains(part, "://") {
			host := ProxyHost(part)
			if host == "" {
				out = append(out, "[redacted]")
				continue
			}
			out = append(out, host)
			continue
		}
		out = append(out, part)
	}
	return strings.Join(out, ",")
}

// ConfigID is the process identity of one resolved server. Status and reload
// compare it with the running backend. The encoded document is never returned.
func ConfigID(server config.Server) (string, error) {
	encoded, err := json.Marshal(server)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded)), nil
}
