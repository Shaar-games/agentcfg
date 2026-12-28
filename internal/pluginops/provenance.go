package pluginops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agentcfg/internal/config"
	"agentcfg/internal/pathutil"
)

// provenancePath is <root>/.agentcfg/plugin-sources.json.
// It is the only place install state is recorded. Plugin trees and plugin.json
// stay free of provenance, and the file never stores tokens.
func provenancePath(root string) string {
	return filepath.Join(root, ".agentcfg", "plugin-sources.json")
}

type provenance struct {
	Plugins []record `json:"plugins"`
}

type record struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	URL       string `json:"url,omitempty"`
	Path      string `json:"path,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Commit    string `json:"commit,omitempty"`
	Installed string `json:"installed"`
}

func (p provenance) find(name string) (record, bool) {
	for _, rec := range p.Plugins {
		if rec.Name == name {
			return rec, true
		}
	}
	return record{}, false
}

func loadProvenance(root string) (provenance, error) {
	data, err := os.ReadFile(provenancePath(root))
	if os.IsNotExist(err) {
		return provenance{}, nil
	}
	if err != nil {
		return provenance{}, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return provenance{}, nil
	}
	var doc provenance
	if err := json.Unmarshal(data, &doc); err != nil {
		return provenance{}, fmt.Errorf("plugin provenance: %w", err)
	}
	seen := map[string]bool{}
	for _, rec := range doc.Plugins {
		if !config.ValidPluginName(rec.Name) {
			return provenance{}, fmt.Errorf("plugin provenance: invalid name %q", rec.Name)
		}
		if seen[rec.Name] {
			return provenance{}, fmt.Errorf("plugin provenance: duplicate name %q", rec.Name)
		}
		seen[rec.Name] = true
		if rec.Kind != kindGit && rec.Kind != kindLink {
			return provenance{}, fmt.Errorf("plugin provenance: %s has unknown kind %q", rec.Name, rec.Kind)
		}
	}
	sort.Slice(doc.Plugins, func(i, j int) bool {
		return doc.Plugins[i].Name < doc.Plugins[j].Name
	})
	return doc, nil
}

func saveProvenance(root string, doc provenance) error {
	sort.Slice(doc.Plugins, func(i, j int) bool {
		return doc.Plugins[i].Name < doc.Plugins[j].Name
	})
	if doc.Plugins == nil {
		doc.Plugins = []record{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	path := provenancePath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".plugin-sources-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func upsertProvenance(root string, rec record) error {
	if rec.Installed == "" {
		rec.Installed = time.Now().UTC().Format(time.RFC3339)
	}
	doc, err := loadProvenance(root)
	if err != nil {
		return err
	}
	replaced := false
	for i := range doc.Plugins {
		if doc.Plugins[i].Name == rec.Name {
			doc.Plugins[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		doc.Plugins = append(doc.Plugins, rec)
	}
	return saveProvenance(root, doc)
}

func deleteProvenance(root, name string) error {
	doc, err := loadProvenance(root)
	if err != nil {
		return err
	}
	next := doc.Plugins[:0]
	found := false
	for _, rec := range doc.Plugins {
		if rec.Name == name {
			found = true
			continue
		}
		next = append(next, rec)
	}
	if !found {
		return fmt.Errorf("plugin %q is not installed", name)
	}
	doc.Plugins = next
	return saveProvenance(root, doc)
}

func installedNow() string {
	return time.Now().UTC().Format(time.RFC3339)
}

func moveDir(src, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("destination already exists: %s", dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(src, dest); err != nil {
		return fmt.Errorf("publish plugin: %w", err)
	}
	return nil
}

func removeClone(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if pathutil.IsRedirected(info) {
		return fmt.Errorf("refusing to remove git install %s: destination is a link", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("refusing to remove git install %s: not a directory", path)
	}
	if err := unlinkRedirects(path); err != nil {
		return err
	}
	return os.RemoveAll(path)
}

func checkLink(path, expected string) error {
	target, err := os.Readlink(path)
	if err != nil {
		return fmt.Errorf("expected a managed link at %s: %w", path, err)
	}
	if target == expected {
		return nil
	}
	actual, err := os.Stat(path)
	original, originalErr := os.Stat(expected)
	if err != nil || originalErr != nil || !os.SameFile(actual, original) {
		return fmt.Errorf("refusing to modify %s: link target has changed", path)
	}
	return nil
}

func removeLink(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !pathutil.IsRedirected(info) {
		return fmt.Errorf("refusing to remove %s: expected a link or junction", path)
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("link still exists: %s", path)
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func unlinkRedirects(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if pathutil.IsRedirected(info) {
		return os.Remove(path)
	}
	if !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	var errs error
	for _, entry := range entries {
		if err := unlinkRedirects(filepath.Join(path, entry.Name())); err != nil {
			errs = errors.Join(errs, err)
		}
	}
	return errs
}

func safeWork(root, work string) bool {
	base := filepath.Join(root, ".agentcfg")
	rel, err := filepath.Rel(base, work)
	if err != nil || rel == "." || rel == "" || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return strings.HasPrefix(filepath.Base(work), "plugin-work-")
}

func removeWork(root, work string) {
	if !safeWork(root, work) {
		return
	}
	_ = unlinkRedirects(work)
	_ = os.RemoveAll(work)
}
