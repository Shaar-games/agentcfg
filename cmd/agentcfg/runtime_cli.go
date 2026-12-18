package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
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

func runRestart(ctx context.Context, home string, args []string) error {
	if len(args) != 1 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: agentcfg restart <server>")
	}
	return broker.Restart(ctx, home, args[0])
}

func runReload(ctx context.Context, home string, args []string) error {
	changed := false
	for _, arg := range args {
		switch arg {
		case "--changed":
			changed = true
		case "--help", "-h":
			return errors.New("usage: agentcfg reload [--changed]")
		default:
			return errors.New("usage: agentcfg reload [--changed]")
		}
	}
	return broker.Reload(ctx, home, changed)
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
	if flags.NArg() != 0 {
		return errors.New("usage: agentcfg logs [--server name] [--follow] [--errors] [--since 1h]")
	}
	var window time.Duration
	if *since != "" {
		parsed, err := time.ParseDuration(*since)
		if err != nil || parsed <= 0 {
			return fmt.Errorf("invalid --since %q; use a duration such as 1h or 30m", *since)
		}
		window = parsed
	}
	path, err := broker.LogPath(home)
	if err != nil {
		return err
	}
	filter := logFilter{server: *server, errorsOnly: *errorsOnly, since: window, now: time.Now()}
	var offset int64
	announced := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		next, err := writeLog(path, offset, filter, output)
		if err != nil {
			return err
		}
		if next == 0 && !announced {
			fmt.Fprintln(diagnostics, "no broker log yet")
			announced = true
		}
		offset = next
		if !*follow {
			return nil
		}
		timer := time.NewTimer(300 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

type logFilter struct {
	server     string
	errorsOnly bool
	since      time.Duration
	now        time.Time
}

func writeLog(path string, offset int64, filter logFilter, output io.Writer) (int64, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return offset, nil
	}
	if err != nil {
		return offset, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return offset, err
	}
	if info.Size() < offset {
		offset = 0
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return offset, err
	}
	reader := bufio.NewReader(file)
	var wrote int64
	unstamped := 0
	stamped := 0
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			wrote += int64(len(line))
			if keepLogLine(line, filter, &stamped, &unstamped) {
				if _, writeErr := io.WriteString(output, line); writeErr != nil {
					return offset, writeErr
				}
				if !strings.HasSuffix(line, "\n") {
					if _, writeErr := io.WriteString(output, "\n"); writeErr != nil {
						return offset, writeErr
					}
				}
			}
		}
		if err == io.EOF {
			return offset + wrote, nil
		}
		if err != nil {
			return offset, err
		}
	}
}

func keepLogLine(line string, filter logFilter, stamped, unstamped *int) bool {
	if filter.server != "" && !strings.Contains(line, filter.server) {
		return false
	}
	if filter.errorsOnly {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, "error") && !strings.Contains(lower, "fail") && !strings.Contains(lower, "fatal") {
			return false
		}
	}
	if filter.since <= 0 {
		return true
	}
	when, ok := logTimestamp(line)
	if !ok {
		*unstamped++
		return true
	}
	*stamped++
	return !when.Before(filter.now.Add(-filter.since))
}

func logTimestamp(line string) (time.Time, bool) {
	fields := strings.Fields(line)
	for i, field := range fields {
		if when, err := time.Parse(time.RFC3339, strings.Trim(field, "[]")); err == nil {
			return when, true
		}
		if i+1 < len(fields) {
			combined := field + " " + strings.Trim(fields[i+1], "[]")
			if when, err := time.Parse("2006/01/02 15:04:05", combined); err == nil {
				return when, true
			}
		}
	}
	return time.Time{}, false
}
