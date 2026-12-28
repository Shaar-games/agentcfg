package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExplainAndDuplicatesDoNotCreateCanonicalFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	var output, diagnostics bytes.Buffer
	err := run(context.Background(), []string{"explain", "skill", "missing"}, strings.NewReader(""), &output, &diagnostics)
	if err == nil || !strings.Contains(err.Error(), "unknown skill") {
		t.Fatalf("explain missing skill: %v\n%s\n%s", err, output.String(), diagnostics.String())
	}
	output.Reset()
	diagnostics.Reset()
	if err := run(context.Background(), []string{"duplicates"}, strings.NewReader(""), &output, &diagnostics); err != nil {
		t.Fatalf("duplicates on an empty home: %v\n%s", err, diagnostics.String())
	}
	output.Reset()
	diagnostics.Reset()
	if err := run(context.Background(), []string{"test", "--all"}, strings.NewReader(""), &output, &diagnostics); err != nil {
		t.Fatalf("test --all with no servers: %v\n%s\n%s", err, output.String(), diagnostics.String())
	}
	output.Reset()
	diagnostics.Reset()
	if err := run(context.Background(), []string{"doctor"}, strings.NewReader(""), &output, &diagnostics); err != nil {
		t.Fatalf("doctor on an empty home: %v\n%s", err, diagnostics.String())
	}
	if !strings.Contains(output.String(), "AgentCFG Doctor") {
		t.Fatalf("doctor report missing title:\n%s", output.String())
	}
	output.Reset()
	diagnostics.Reset()
	if err := run(context.Background(), []string{"plugin", "list"}, strings.NewReader(""), &output, &diagnostics); err != nil {
		t.Fatalf("plugin list on an empty home: %v\n%s", err, diagnostics.String())
	}
	output.Reset()
	diagnostics.Reset()
	if err := run(context.Background(), []string{"export"}, strings.NewReader(""), &output, &diagnostics); err == nil || !strings.Contains(err.Error(), "redacted") {
		t.Fatalf("export without --redacted: %v\n%s", err, output.String())
	}
	output.Reset()
	diagnostics.Reset()
	if err := run(context.Background(), []string{"sync", "--only", "mcp", "--plain"}, strings.NewReader(""), &output, &diagnostics); err != nil {
		t.Fatalf("selective sync preview: %v\n%s\n%s", err, output.String(), diagnostics.String())
	}
	output.Reset()
	diagnostics.Reset()
	if err := run(context.Background(), []string{"logs"}, strings.NewReader(""), &output, &diagnostics); err != nil {
		t.Fatalf("logs without a broker: %v\n%s", err, diagnostics.String())
	}
	if err := run(context.Background(), []string{"restart"}, strings.NewReader(""), &output, &diagnostics); err == nil || !strings.Contains(err.Error(), "usage:") {
		t.Fatalf("restart without a server: %v", err)
	}
	if err := run(context.Background(), []string{"restart", "missing"}, strings.NewReader(""), &output, &diagnostics); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("restart without a broker: %v", err)
	}
	if err := run(context.Background(), []string{"reload", "--changed"}, strings.NewReader(""), &output, &diagnostics); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("reload without a broker: %v", err)
	}
	if !strings.Contains(diagnostics.String(), "no broker log") {
		t.Fatalf("missing log was silent: %s", diagnostics.String())
	}
	if _, err := os.Lstat(filepath.Join(home, ".agentcfg")); !os.IsNotExist(err) {
		t.Fatalf("inspection created a canonical directory: %v", err)
	}
}

func TestEmptySyncSelectorCannotApplyFullPlan(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{"only", "server", "plugin", "skill", "harness"} {
		var output, diagnostics bytes.Buffer
		err := run(context.Background(), []string{"sync", "--apply", "--" + name + "="}, strings.NewReader(""), &output, &diagnostics)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("empty --%s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".agentcfg")); !os.IsNotExist(err) {
		t.Fatal("empty selector modified home")
	}
}
