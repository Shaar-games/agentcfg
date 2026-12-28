package doctor

import (
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"agentcfg/internal/config"
)

const redactedValue = "[redacted]"

var (
	bearerPattern = regexp.MustCompile(`(?i)\bbearer\s+\S+`)
	urlPattern    = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s]+`)
)

// secretKey reports keys whose values must be removed from a diagnostic report.
// Matching is case-insensitive. Underscores, hyphens and spaces are ignored so
// api_key, api-key and apikey are the same kind of key.
func secretKey(key string) bool {
	compact := strings.ToLower(strings.NewReplacer("_", "", "-", "", " ", "").Replace(key))
	for _, part := range []string{"token", "secret", "password", "apikey", "authorization", "credential"} {
		if strings.Contains(compact, part) {
			return true
		}
	}
	return false
}

func redactString(value string) string {
	value = bearerPattern.ReplaceAllString(value, "Bearer "+redactedValue)
	return urlPattern.ReplaceAllStringFunc(value, redactURL)
}

// A token can occur in any path segment, query parameter or fragment.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Scheme == "" {
		return redactedValue
	}
	if config.SupportedPluginSchema(raw) {
		return raw
	}
	return u.Scheme + "://" + u.Host + "/" + redactedValue
}

func urlHost(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	if port := parsed.Port(); port != "" {
		return net.JoinHostPort(parsed.Hostname(), port)
	}
	return parsed.Hostname()
}

type pair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func redactMap(values map[string]string) []pair {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]pair, 0, len(keys))
	for _, key := range keys {
		out = append(out, pair{Name: key, Value: redactedValue})
	}
	return out
}

func relativePath(root, path string) string {
	if path == "" {
		return ""
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Base(path)
	}
	return rel
}

type cleaner struct {
	root string
	home string
}

func (c cleaner) apply(value string) string {
	value = replacePath(value, c.root, ".")
	if c.home != "" && c.home != c.root {
		value = replacePath(value, c.home, "~")
	}
	return redactString(value)
}

func replacePath(text, path, with string) string {
	if path == "" {
		return text
	}
	text = strings.ReplaceAll(text, path, with)
	slash := filepath.ToSlash(path)
	if slash != path {
		text = strings.ReplaceAll(text, slash, with)
	}
	return text
}
