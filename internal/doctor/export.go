package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// Export writes the redacted diagnostic report to stdout.
// Without --redacted it returns an error; diagnostics go to stderr.
func Export(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	if stdout == nil || stderr == nil {
		return errors.New("usage: export requires stdout and stderr")
	}
	if len(args) > 0 && args[0] == "export" {
		args = args[1:]
	}
	redacted := false
	help := false
	var extra []string
	for _, arg := range args {
		switch arg {
		case "--help", "-help", "-h", "help":
			help = true
		case "--redacted":
			redacted = true
		default:
			extra = append(extra, arg)
		}
	}
	if help {
		_, err := fmt.Fprintln(stdout, "Usage: agentcfg export --redacted\nWrite a redacted diagnostic report to stdout.")
		return err
	}
	if !redacted {
		return errors.New("only a redacted export is supported")
	}
	if len(extra) > 0 {
		return errors.New("usage: agentcfg export --redacted")
	}
	return run(ctx, root, options{report: true}, stdout, stderr)
}
