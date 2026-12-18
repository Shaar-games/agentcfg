package broker

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"agentcfg/internal/config"
)

// ProxySnapshot reports whether a proxy is configured without revealing URLs,
// usernames or passwords. NoProxy is a host list, not a credential.
type ProxySnapshot struct {
	HTTPProxy  bool   `json:"httpProxy"`
	HTTPSProxy bool   `json:"httpsProxy"`
	NoProxy    string `json:"noProxy,omitempty"`
}

// CurrentProxy reads the process environment. It does not open a connection.
func CurrentProxy() ProxySnapshot {
	set := func(keys ...string) bool {
		for _, key := range keys {
			if strings.TrimSpace(os.Getenv(key)) != "" {
				return true
			}
		}
		return false
	}
	return ProxySnapshot{
		HTTPProxy:  set("HTTP_PROXY", "http_proxy"),
		HTTPSProxy: set("HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"),
		NoProxy:    firstEnv("NO_PROXY", "no_proxy"),
	}
}

func firstEnv(keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return ""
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
