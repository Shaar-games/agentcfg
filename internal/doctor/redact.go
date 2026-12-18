package doctor

import (
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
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
	return urlPattern.ReplaceAllStringFunc(value, func(match string) string {
		trimmed := strings.TrimRight(match, ".,;)]}\"'")
		return redactURL(trimmed) + match[len(trimmed):]
	})
}

// redactURL removes userinfo and secret query values. A URL that cannot be
// parsed is returned unchanged so this helper can be reapplied safely.
func redactURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return raw
	}
	hadUser := parsed.User != nil
	parsed.User = nil
	if query := parsed.Query(); len(query) > 0 {
		for key, values := range query {
			for i, value := range values {
				if secretKey(key) {
					values[i] = redactedValue
					continue
				}
				values[i] = bearerPattern.ReplaceAllString(value, "Bearer "+redactedValue)
			}
			query[key] = values
		}
		parsed.RawQuery = query.Encode()
	}
	rendered := parsed.String()
	if hadUser {
		rendered = strings.Replace(rendered, "://", "://"+redactedValue+"@", 1)
	}
	return bearerPattern.ReplaceAllString(rendered, "Bearer "+redactedValue)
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

func proxyHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	return urlHost(raw)
}

// safeNoProxy prints a host list. Entries that look like URLs keep only the host.
func safeNoProxy(raw string) string {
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
		if strings.Contains(part, "@") || strings.Contains(part, "://") {
			host := proxyHost(part)
			if host == "" {
				out = append(out, redactedValue)
				continue
			}
			out = append(out, host)
			continue
		}
		out = append(out, part)
	}
	return strings.Join(out, ",")
}

type pair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func redactMap(values map[string]string, clean func(string) string) []pair {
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
		value := redactedValue
		if !secretKey(key) {
			value = clean(values[key])
		}
		out = append(out, pair{Name: key, Value: value})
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
