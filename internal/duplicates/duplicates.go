// Package duplicates reports duplicate skills and MCP definitions.
// It reads canonical configuration and prints recommendations. It never
// writes configuration and never deletes or rewrites a skill or server.
package duplicates

import (
	"context"
	"fmt"
	"io"
	"strings"

	"agentcfg/internal/bootstrap"
	"agentcfg/internal/config"
)

const usageText = "usage: duplicates [--skills] [--mcp]"

// Execute reads configuration under root and writes guided duplicate
// recommendations to stdout. Duplicate findings still return nil. Unknown
// arguments, including --apply, return an error. The command never mutates
// files under root.
func Execute(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	opts, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	scan := bootstrap.DiscoverServers
	if opts.skills {
		scan = bootstrap.Discover
	}
	native, err := scan(cfg.Root)
	if err != nil {
		return err
	}
	var report strings.Builder
	if opts.skills {
		section, err := skillSection(ctx, cfg, native)
		if err != nil {
			return err
		}
		report.WriteString(section)
	}
	if opts.mcp {
		if err := ctx.Err(); err != nil {
			return err
		}
		report.WriteString(mcpSection(cfg, native))
	}
	_, err = io.WriteString(stdout, report.String())
	return err
}

type options struct {
	skills bool
	mcp    bool
}

func parseArgs(args []string) (options, error) {
	var opts options
	saw := false
	for _, arg := range args {
		switch arg {
		case "--skills":
			opts.skills = true
			saw = true
		case "--mcp":
			opts.mcp = true
			saw = true
		case "--apply":
			return options{}, fmt.Errorf("duplicates does not accept --apply\n%s", usageText)
		default:
			if strings.HasPrefix(arg, "-") {
				return options{}, fmt.Errorf("unknown flag %q\n%s", arg, usageText)
			}
			return options{}, fmt.Errorf("unexpected argument %q\n%s", arg, usageText)
		}
	}
	if !saw {
		opts.skills = true
		opts.mcp = true
	}
	return opts, nil
}
