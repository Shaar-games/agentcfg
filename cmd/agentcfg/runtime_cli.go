package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"agentcfg/internal/broker"
)

type repeatedFlag []string

func (f *repeatedFlag) String() string { return strings.Join(*f, ",") }

func (f *repeatedFlag) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return errors.New("empty --only value")
		}
		*f = append(*f, part)
	}
	return nil
}

func runLogs(ctx context.Context, home string, args []string, output, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	server := flags.String("server", "", "show lines for one MCP server")
	follow := flags.Bool("follow", false, "keep reading until interrupted")
	errorsOnly := flags.Bool("errors", false, "show lines that report an error")
	since := flags.String("since", "", "keep recent lines, for example 1h or 30m")
	if err := parse(flags, args); err != nil {
		return helpResult(err)
	}
	var after time.Time
	if *since != "" {
		window, err := time.ParseDuration(*since)
		if err != nil || window <= 0 {
			return fmt.Errorf("invalid --since %q, use a duration such as 1h or 30m", *since)
		}
		after = time.Now().Add(-window)
	}
	for initial := true; ; initial = false {
		events, err := broker.ReadLogs(ctx, home, after)
		if err != nil {
			return err
		}
		if initial && len(events) == 0 {
			fmt.Fprintln(diagnostics, "no broker log events in this time range")
		}
		for _, event := range events {
			after = event.Time
			if (*server != "" && event.Server != *server) || (*errorsOnly && !event.Error) {
				continue
			}
			level := "INFO"
			if event.Error {
				level = "ERROR"
			}
			if _, err := fmt.Fprintf(output, "%s %s %s %s\n", event.Time.Format(time.RFC3339Nano), level, event.Server, event.Message); err != nil {
				return err
			}
		}
		if !*follow {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
