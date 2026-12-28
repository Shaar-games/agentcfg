package config

import "slices"

// Config is the resolved, validated canonical configuration of one source root.
type Config struct {
	Root     string
	Servers  map[string]Server
	Skills   []Skill
	Settings Settings
	Warnings []string
	// LoadFaults are plugin or component loads that failed. Synchronization
	// must not treat the resulting absence as an intentional deletion.
	LoadFaults     []string
	InvalidServers []string
	// Plugins describes every discovered plugin directory, including failures.
	Plugins []PluginSummary
}

// PluginSummary is safe to print. It records hook event names only, never
// hook commands or other executable text.
type PluginSummary struct {
	Name              string
	DisplayName       string
	Description       string
	PrivacyPolicyURL  string
	TermsOfServiceURL string
	Version           string
	Schema            string
	Path              string
	License           string
	Icon              string
	Hooks             []string
	Unsupported       []string
	Fault             string
	InstalledFrom     string
}

// Server is resolved before execution. Plugin paths and variables are expanded
// by discovery, never by a shell. Name is the stable identifier in a harness.
type Server struct {
	Name      string            `json:"-"`
	Plugin    string            `json:"-"`
	Type      string            `json:"type"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Cwd       string            `json:"cwd,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Harnesses []string          `json:"harnesses,omitempty"`
	Sharing   string            `json:"sharing,omitempty"`
	OAuth     *OAuthConfig      `json:"oauth,omitempty"`
	Source    string            `json:"-"`
}

type Skill struct {
	Name      string
	Path      string
	File      string // resolved SKILL.md binding, including explicit source links
	Harnesses []string
}

type Settings struct {
	Harnesses       []string            `json:"harnesses"`
	Runtime         Runtime             `json:"runtime,omitempty"`
	OAuth           OAuthSettings       `json:"oauth,omitempty"`
	ServerOverrides map[string]Override `json:"serverOverrides,omitempty"`
}

// OAuthSettings controls interaction by the stdio proxy, independently of each
// server's OAuth client settings. Browser authorization is opt-in.
type OAuthSettings struct {
	AutoOpenBrowser bool `json:"autoOpenBrowser,omitempty"`
}

type Runtime struct {
	IdleTimeout    string `json:"idleTimeout,omitempty"`
	RequestTimeout string `json:"requestTimeout,omitempty"`
}

type Override struct {
	Proxy     map[string]string `json:"proxy,omitempty"`
	Harnesses []string          `json:"harnesses,omitempty"`
	Sharing   string            `json:"sharing,omitempty"`
	OAuth     *OAuthConfig      `json:"oauth,omitempty"`
}

// HarnessEnabled checks the global selection. An empty selection disables
// all registered harnesses but leaves direct CLI connections available.
func HarnessEnabled(selected []string, harness string) bool {
	return harness == "" || slices.Contains(selected, harness)
}

// Allows reports whether an item is enabled for the named harness. An empty
// harness denotes a direct CLI connection; an empty filter means all harnesses.
// A "none" filter disables every named harness, including when an invalid
// programmatically constructed filter also contains other names.
func Allows(filter []string, harness string) bool {
	if len(filter) == 0 || harness == "" {
		return true
	}
	allowed := false
	for _, value := range filter {
		if value == "none" {
			return false
		}
		if value == harness {
			allowed = true
		}
	}
	return allowed
}
