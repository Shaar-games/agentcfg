// Package bootstrap discovers existing user-level harness configuration without
// executing commands or changing files. The caller owns confirmation and writes.
package bootstrap

import (
	"os"
	"slices"

	"agentcfg/internal/config"
)

// Plan is a reviewable import inventory. Discover never applies it. Selected
// fields are initial suggestions; the confirmation UI may change them.
type Plan struct {
	Home                  string
	Harnesses             []Harness
	Servers               []ServerCandidate
	Skills                []SkillCandidate
	Warnings              []Warning
	sourceHashes          map[string][32]byte
	ambiguousSourceHashes map[string]bool
	homeIdentity          os.FileInfo
	budget                *scanBudget
	inactiveOrigins       map[string][]Origin
}

type Harness struct {
	Name     string
	Detected bool
	Selected bool
	Evidence []string
}

// Origin preserves the pairing between a native path and its harness. Sources
// and Harnesses are unions after deduplication and must not be cross-joined.
type Origin struct {
	Harness    string
	Source     string
	Target     string `json:",omitempty"` // resolved skill source captured before prompting
	Layout     string `json:",omitempty"` // nested link bindings captured independently of content
	Inactive   bool   `json:",omitempty"`
	PolicyOnly bool   `json:",omitempty"`
}

// Server contains only definitions that can be represented canonically.
// Unsupported native entries are omitted and reported in Warnings. Credentials
// and variable expressions are retained, with informational advisories only.
// Different definitions sharing a native name retain separate canonical names.
type ServerCandidate struct {
	ID              string
	Name            string
	NativeName      string
	Source          string
	Sources         []string
	Harnesses       []string
	Origins         []Origin
	Server          config.Server
	Selected        bool
	Warnings        []string
	CanonicalSHA256 string
}

// Source is an absolute skill directory. SKILL.md and its assets are never
// rewritten. Fingerprint identifies the validated tree; the caller must
// revalidate after confirmation before copying from a possibly changed source.
type SkillCandidate struct {
	ID          string
	Name        string
	Source      string
	Sources     []string
	Harnesses   []string
	Origins     []Origin
	Selected    bool
	Warnings    []string
	Fingerprint string
	TreeSHA256  string
}

type Warning struct {
	Harness string
	Source  string
	Message string
	Kind    WarningKind `json:",omitempty"`
	Server  string      `json:",omitempty"`
}

type WarningKind string

const (
	WarningSkill         WarningKind = "skill"
	WarningInactive      WarningKind = "inactive"
	WarningNativeRuntime WarningKind = "native-runtime"
	WarningManagedProxy  WarningKind = "managed-proxy"
	WarningAdvisory      WarningKind = "advisory"
)

func (w Warning) BlocksInit(harnesses []string) bool {
	if w.Kind == WarningInactive || w.Kind == WarningNativeRuntime || w.Kind == WarningAdvisory {
		return false
	}
	return w.Kind == WarningSkill || slices.Contains(harnesses, w.Harness)
}
