// Package doctor reports read-only configuration, runtime, and authentication
// findings. It does not modify configuration. Network access is limited to the
// explicit network subcommand.
package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"agentcfg/internal/auth"
	"agentcfg/internal/broker"
	"agentcfg/internal/config"
	"agentcfg/internal/syncer"
)

const doctorUsage = "usage: agentcfg doctor [--server name] [--harness name] [--json] [--report] [network]"

const (
	markOK   = "[ok]"
	markBad  = "[!!]"
	markInfo = "[--]"
)

// Execute runs agentcfg doctor. A nil error means the report was written.
// Usage mistakes and a configuration that cannot be read return an error.
// Individual server findings do not.
func Execute(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	if stdout == nil || stderr == nil {
		return errors.New("usage: doctor requires stdout and stderr")
	}
	opt, err := parseDoctorArgs(args)
	if err != nil {
		return err
	}
	if opt.help {
		_, err = fmt.Fprintln(stdout, doctorUsage)
		return err
	}
	return run(ctx, root, opt, stdout, stderr)
}

type options struct {
	server     string
	harness    string
	json       bool
	report     bool
	network    bool
	help       bool
	serverSet  bool
	harnessSet bool
}

func parseDoctorArgs(args []string) (options, error) {
	if len(args) > 0 && args[0] == "doctor" {
		args = args[1:]
	}
	var opt options
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "network":
			if opt.network {
				return options{}, errors.New(doctorUsage)
			}
			opt.network = true
		case "--help", "-help", "-h", "help":
			opt.help = true
		case "--json", "-json", "--json=true", "-json=true":
			if opt.json {
				return options{}, errors.New(doctorUsage)
			}
			opt.json = true
		case "--json=false", "-json=false":
			opt.json = false
		case "--report", "-report", "--report=true", "-report=true":
			if opt.report {
				return options{}, errors.New(doctorUsage)
			}
			opt.report = true
		case "--report=false", "-report=false":
			opt.report = false
		default:
			name, value, ok, err := takeValue(arg, &i, args)
			if err != nil {
				return options{}, err
			}
			if !ok {
				return options{}, errors.New(doctorUsage)
			}
			switch name {
			case "server":
				if opt.serverSet {
					return options{}, errors.New(doctorUsage)
				}
				opt.serverSet = true
				opt.server = value
			case "harness":
				if opt.harnessSet {
					return options{}, errors.New(doctorUsage)
				}
				opt.harnessSet = true
				opt.harness = value
			default:
				return options{}, errors.New(doctorUsage)
			}
		}
	}
	if opt.serverSet && strings.TrimSpace(opt.server) == "" {
		return options{}, errors.New("usage: agentcfg doctor --server requires a name")
	}
	if opt.harnessSet && strings.TrimSpace(opt.harness) == "" {
		return options{}, errors.New("usage: agentcfg doctor --harness requires a name")
	}
	opt.server = strings.TrimSpace(opt.server)
	opt.harness = strings.TrimSpace(opt.harness)
	return opt, nil
}

func takeValue(arg string, index *int, args []string) (string, string, bool, error) {
	for _, name := range []string{"server", "harness"} {
		for _, prefix := range []string{"--" + name + "=", "-" + name + "="} {
			if value, ok := strings.CutPrefix(arg, prefix); ok {
				if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") {
					return "", "", false, fmt.Errorf("usage: agentcfg doctor --%s requires a name", name)
				}
				return name, value, true, nil
			}
		}
		if arg == "--"+name || arg == "-"+name {
			if *index+1 >= len(args) {
				return "", "", false, fmt.Errorf("usage: agentcfg doctor --%s requires a name", name)
			}
			*index++
			value := args[*index]
			if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") {
				return "", "", false, fmt.Errorf("usage: agentcfg doctor --%s requires a name", name)
			}
			return name, value, true, nil
		}
	}
	return "", "", false, nil
}

func run(ctx context.Context, root string, opt options, stdout, stderr io.Writer) error {
	report, notes, err := diagnose(ctx, root, opt)
	var writeErr error
	for _, note := range notes {
		if _, noteErr := fmt.Fprintln(stderr, note); noteErr != nil && writeErr == nil {
			writeErr = noteErr
		}
	}
	if err != nil {
		return err
	}
	if writeErr != nil {
		return writeErr
	}
	if opt.json {
		return writeJSON(stdout, report)
	}
	return writeText(stdout, report, opt.report)
}

type report struct {
	Title         string              `json:"title"`
	ServerFilter  string              `json:"server,omitempty"`
	HarnessFilter string              `json:"harness,omitempty"`
	Configuration configurationReport `json:"configuration"`
	Runtime       runtimeReport       `json:"runtime"`
	Servers       []serverReport      `json:"servers"`
	Actions       []string            `json:"suggestedActions"`
	Network       *networkReport      `json:"network,omitempty"`
}

type configurationReport struct {
	Loaded   bool           `json:"loaded"`
	Warnings []string       `json:"warnings"`
	Faults   []string       `json:"pluginFaults"`
	Plugins  []pluginReport `json:"plugins"`
	Plan     planReport     `json:"plan"`
}

type pluginReport struct {
	Name          string   `json:"name"`
	DisplayName   string   `json:"displayName,omitempty"`
	Version       string   `json:"version,omitempty"`
	Schema        string   `json:"schema,omitempty"`
	Path          string   `json:"path,omitempty"`
	License       string   `json:"license,omitempty"`
	Hooks         []string `json:"hooks,omitempty"`
	Unsupported   []string `json:"unsupported,omitempty"`
	Fault         string   `json:"fault,omitempty"`
	InstalledFrom string   `json:"installedFrom,omitempty"`
}

type planReport struct {
	Built   bool   `json:"built"`
	Error   string `json:"error,omitempty"`
	Changes int    `json:"changes"`
}

type runtimeReport struct {
	Broker   string          `json:"broker"`
	Detail   string          `json:"detail,omitempty"`
	PID      int             `json:"pid,omitempty"`
	Backends []backendReport `json:"backends"`
}

type backendReport struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
}

type serverReport struct {
	Name        string   `json:"name"`
	Status      string   `json:"status"`
	Type        string   `json:"type,omitempty"`
	Host        string   `json:"host,omitempty"`
	URL         string   `json:"url,omitempty"`
	Command     string   `json:"command,omitempty"`
	Args        []string `json:"args,omitempty"`
	Env         []pair   `json:"env,omitempty"`
	Headers     []pair   `json:"headers,omitempty"`
	AuthState   string   `json:"authState,omitempty"`
	AuthMessage string   `json:"authMessage,omitempty"`
	Generation  string   `json:"generation,omitempty"`
	Actions     []string `json:"actions,omitempty"`
}

func diagnose(ctx context.Context, root string, opt options) (report, []string, error) {
	if err := ctx.Err(); err != nil {
		return report{}, nil, err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return report{}, nil, fmt.Errorf("read configuration: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return report{}, nil, err
	}
	home, _ := os.UserHomeDir()
	clean := cleaner{root: cfg.Root, home: home}.apply
	// BuildPlan's zero Options are the read-only default. Apply is never called.
	plan, planErr := syncer.BuildPlan(cfg, syncer.Options{})
	if err = ctx.Err(); err != nil {
		return report{}, nil, err
	}
	status, statusErr := broker.GetStatus(ctx, cfg.Root)
	if statusErr != nil && ctx.Err() != nil {
		return report{}, nil, ctx.Err()
	}

	warnings := make([]string, 0, len(cfg.Warnings))
	for _, warning := range cfg.Warnings {
		warnings = append(warnings, clean(warning))
	}
	faults := make([]string, 0, len(cfg.LoadFaults))
	for _, fault := range cfg.LoadFaults {
		faults = append(faults, clean(fault))
	}
	plugins := make([]pluginReport, 0, len(cfg.Plugins))
	for _, plugin := range cfg.Plugins {
		plugins = append(plugins, pluginReport{
			Name:          clean(plugin.Name),
			DisplayName:   clean(plugin.DisplayName),
			Version:       clean(plugin.Version),
			Schema:        clean(plugin.Schema),
			Path:          clean(relativePath(cfg.Root, plugin.Path)),
			License:       clean(plugin.License),
			Hooks:         cleanList(clean, plugin.Hooks),
			Unsupported:   cleanList(clean, plugin.Unsupported),
			Fault:         clean(plugin.Fault),
			InstalledFrom: clean(plugin.InstalledFrom),
		})
	}
	sort.Slice(plugins, func(i, j int) bool { return plugins[i].Name < plugins[j].Name })

	brokerState := "stopped"
	switch {
	case statusErr != nil:
		brokerState = "unavailable"
	case status.Running:
		brokerState = "running"
	}
	view := report{
		Title:         "AgentCFG Doctor",
		ServerFilter:  opt.server,
		HarnessFilter: opt.harness,
		Configuration: configurationReport{
			Loaded:   true,
			Warnings: warnings,
			Faults:   faults,
			Plugins:  plugins,
			Plan:     planReport{Built: planErr == nil},
		},
		Runtime: runtimeReport{Broker: brokerState, Backends: []backendReport{}},
		Servers: []serverReport{},
		Actions: []string{},
	}
	if planErr == nil && plan != nil {
		view.Configuration.Plan.Changes = len(plan.Changes)
	}
	if planErr != nil {
		view.Configuration.Plan.Error = clean(planErr.Error())
	}
	if status.Running {
		view.Runtime.PID = status.PID
		view.Runtime.Detail = fmt.Sprintf("pid %d, %d backend(s)", status.PID, len(status.Backends))
	}
	if statusErr != nil {
		view.Runtime.Detail = clean(statusErr.Error())
	}

	notes := make([]string, 0, len(warnings)+2)
	for _, warning := range warnings {
		notes = append(notes, "warning: "+warning)
	}
	for _, fault := range faults {
		notes = append(notes, "plugin fault: "+fault)
	}
	if planErr != nil {
		notes = append(notes, "sync plan: "+view.Configuration.Plan.Error)
	}
	if statusErr != nil {
		notes = append(notes, "broker status: "+view.Runtime.Detail)
	}

	servers, absent, filtered := chooseServers(cfg, opt)
	backends := map[string]broker.BackendStatus{}
	if statusErr == nil {
		for _, backend := range status.Backends {
			backends[backend.Name] = backend
		}
	}
	if !filtered {
		view.Servers = append(view.Servers, absent)
	} else {
		for _, server := range servers {
			if err = ctx.Err(); err != nil {
				return report{}, notes, err
			}
			summary, summaryErr := auth.InspectSummary(ctx, server, auth.Options{Home: cfg.Root})
			if summaryErr != nil {
				if ctx.Err() != nil {
					return report{}, notes, ctx.Err()
				}
				summary = auth.Summary{
					State:   auth.SummaryStoreError,
					Label:   "credential status unavailable",
					Message: "OAuth credentials could not be inspected.",
				}
			}
			var backend *broker.BackendStatus
			if found, ok := backends[server.Name]; ok {
				backend = &found
			}
			view.Servers = append(view.Servers, presentServer(server, summary, backend, clean))
		}
	}
	if statusErr == nil {
		loaded := map[string]bool{}
		for name := range cfg.Servers {
			loaded[name] = true
		}
		for _, backend := range status.Backends {
			if opt.server != "" && backend.Name != opt.server {
				continue
			}
			if loaded[backend.Name] {
				continue
			}
			view.Runtime.Backends = append(view.Runtime.Backends, backendReport{
				Name: backend.Name,
				Note: "running backend has no loaded server",
			})
		}
	}
	for _, server := range view.Servers {
		view.Actions = append(view.Actions, server.Actions...)
	}
	if view.Actions == nil {
		view.Actions = []string{}
	}
	if opt.network {
		network, networkErr := collectNetwork(ctx, status, statusErr, opt, servers, filtered, absent)
		if networkErr != nil {
			return report{}, notes, networkErr
		}
		view.Network = &network
		if network.Contact != "" {
			notes = append(notes, "network: "+network.Contact)
		}
		if network.Probe != nil && network.Probe.Class != "" {
			notes = append(notes, "network probe "+network.Probe.Server+": "+network.Probe.Class)
		}
	}
	return view, notes, nil
}

func chooseServers(cfg *config.Config, opt options) ([]config.Server, serverReport, bool) {
	if opt.server != "" {
		server, found := cfg.Servers[opt.server]
		if !found {
			return nil, serverReport{
				Name:        opt.server,
				Status:      "NOT FOUND",
				AuthMessage: "no loaded server matches this filter",
			}, false
		}
		if !config.Allows(server.Harnesses, opt.harness) {
			return nil, serverReport{
				Name:        opt.server,
				Status:      "NOT ENABLED",
				AuthMessage: "server is not enabled for this harness",
			}, false
		}
		return []config.Server{server}, serverReport{}, true
	}
	names := make([]string, 0, len(cfg.Servers))
	for name := range cfg.Servers {
		names = append(names, name)
	}
	sort.Strings(names)
	servers := make([]config.Server, 0, len(names))
	for _, name := range names {
		server := cfg.Servers[name]
		if config.Allows(server.Harnesses, opt.harness) {
			servers = append(servers, server)
		}
	}
	return servers, serverReport{}, true
}

func presentServer(server config.Server, summary auth.Summary, backend *broker.BackendStatus, clean func(string) string) serverReport {
	status, actions, generation := serverStatus(server, summary, backend)
	view := serverReport{
		Name:       server.Name,
		Status:     status,
		Type:       server.Type,
		AuthState:  string(summary.State),
		Generation: generation,
		Actions:    actions,
		Command:    clean(server.Command),
		Args:       cleanList(clean, server.Args),
		Env:        redactMap(server.Env, clean),
		Headers:    redactMap(server.Headers, clean),
	}
	if summary.State != auth.SummaryNotManaged {
		view.AuthMessage = clean(summary.Message)
	}
	if server.URL != "" {
		view.Host = urlHost(server.URL)
		view.URL = clean(redactURL(server.URL))
	}
	return view
}

func cleanList(clean func(string) string, values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = clean(value)
	}
	return out
}

// serverStatus maps local auth evidence and a running backend's config id.
// An empty config id means the generation is unknown, not that it is stale.
func serverStatus(server config.Server, summary auth.Summary, backend *broker.BackendStatus) (string, []string, string) {
	var labels []string
	var actions []string
	switch summary.State {
	case auth.SummaryLoginRequired:
		labels = append(labels, "LOGIN REQUIRED")
		command := summary.LoginCommand
		if command == "" {
			command = "agentcfg auth login " + server.Name
		}
		actions = append(actions, command)
	case auth.SummaryStoreUnavailable, auth.SummaryStoreError:
		label := strings.ToUpper(summary.Label)
		if label == "" {
			label = "AUTH UNAVAILABLE"
		}
		labels = append(labels, label)
	}
	generation := ""
	if backend != nil {
		switch {
		case backend.ConfigID == "":
			generation = "unknown"
		default:
			id, err := broker.ConfigID(server)
			if err != nil || id == backend.ConfigID {
				if err != nil {
					generation = "unknown"
				} else {
					generation = "current"
				}
			} else {
				generation = "stale"
				labels = append(labels, "RESTART REQUIRED")
				actions = append(actions, "agentcfg restart "+server.Name)
			}
		}
	}
	if len(labels) == 0 {
		return "HEALTHY", nil, generation
	}
	return strings.Join(labels, ", "), actions, generation
}

func writeJSON(w io.Writer, view report) error {
	data, err := json.Marshal(view)
	if err != nil {
		return err
	}
	var generic any
	if err = json.Unmarshal(data, &generic); err != nil {
		return err
	}
	data, err = json.MarshalIndent(scrubAny(generic), "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

func scrubAny(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if secretKey(key) {
				typed[key] = redactedValue
				continue
			}
			typed[key] = scrubAny(child)
		}
		return typed
	case []any:
		for i, child := range typed {
			typed[i] = scrubAny(child)
		}
		return typed
	case string:
		return redactString(typed)
	default:
		return value
	}
}

func writeText(w io.Writer, view report, full bool) error {
	var b strings.Builder
	fmt.Fprintf(&b, "AgentCFG Doctor\n\n")
	writeConfiguration(&b, view)
	writeRuntime(&b, view)
	writeServers(&b, view, full)
	writeActions(&b, view)
	if view.Network != nil {
		writeNetwork(&b, *view.Network)
	}
	_, err := io.WriteString(w, redactString(b.String()))
	return err
}

func writeConfiguration(b *strings.Builder, view report) {
	fmt.Fprintf(b, "Configuration\n")
	if view.ServerFilter != "" {
		fmt.Fprintf(b, "  %s server filter: %s\n", markInfo, view.ServerFilter)
	}
	if view.HarnessFilter != "" {
		fmt.Fprintf(b, "  %s harness filter: %s\n", markInfo, view.HarnessFilter)
	}
	if view.Configuration.Loaded {
		fmt.Fprintf(b, "  %s configuration loaded\n", markOK)
	} else {
		fmt.Fprintf(b, "  %s configuration was not loaded\n", markBad)
	}
	if len(view.Configuration.Plugins) == 0 {
		fmt.Fprintf(b, "  %s plugins: none\n", markInfo)
	}
	for _, plugin := range view.Configuration.Plugins {
		mark := markOK
		if plugin.Fault != "" {
			mark = markBad
		}
		label := plugin.Name
		if label == "" {
			label = plugin.Path
		}
		if label == "" {
			label = "unnamed"
		}
		fmt.Fprintf(b, "  %s plugin %s", mark, label)
		if plugin.Version != "" {
			fmt.Fprintf(b, " %s", plugin.Version)
		}
		fmt.Fprintln(b)
		if plugin.Fault != "" {
			fmt.Fprintf(b, "       fault: %s\n", plugin.Fault)
		}
		if len(plugin.Hooks) > 0 {
			fmt.Fprintf(b, "       hooks: %s\n", strings.Join(plugin.Hooks, ", "))
		}
	}
	for _, fault := range view.Configuration.Faults {
		fmt.Fprintf(b, "  %s plugin fault: %s\n", markBad, fault)
	}
	for _, warning := range view.Configuration.Warnings {
		fmt.Fprintf(b, "  %s warning: %s\n", markBad, warning)
	}
	if view.Configuration.Plan.Built {
		fmt.Fprintf(b, "  %s sync plan can be built (%d changes)\n", markOK, view.Configuration.Plan.Changes)
	} else {
		fmt.Fprintf(b, "  %s sync plan cannot be built\n", markBad)
		if view.Configuration.Plan.Error != "" {
			fmt.Fprintf(b, "       %s\n", view.Configuration.Plan.Error)
		}
	}
}

func writeRuntime(b *strings.Builder, view report) {
	fmt.Fprintf(b, "\nRuntime\n")
	switch view.Runtime.Broker {
	case "running":
		fmt.Fprintf(b, "  %s broker running\n", markOK)
	case "unavailable":
		fmt.Fprintf(b, "  %s broker status unavailable\n", markBad)
	default:
		fmt.Fprintf(b, "  %s broker stopped\n", markOK)
	}
	if view.Runtime.Detail != "" {
		fmt.Fprintf(b, "       %s\n", view.Runtime.Detail)
	}
	for _, backend := range view.Runtime.Backends {
		fmt.Fprintf(b, "  %s backend %s: %s\n", markBad, backend.Name, backend.Note)
	}
}

func writeServers(b *strings.Builder, view report, full bool) {
	fmt.Fprintf(b, "\nMCP Servers\n")
	if len(view.Servers) == 0 {
		fmt.Fprintf(b, "  %s none\n", markInfo)
		return
	}
	for _, server := range view.Servers {
		mark := markOK
		if server.Status != "HEALTHY" {
			mark = markBad
		}
		fmt.Fprintf(b, "  %s %s  %s\n", mark, server.Name, server.Status)
		if server.Type != "" {
			fmt.Fprintf(b, "       type: %s\n", server.Type)
		}
		if server.Host != "" {
			fmt.Fprintf(b, "       host: %s\n", server.Host)
		}
		if server.Generation == "unknown" {
			fmt.Fprintf(b, "       generation unknown\n")
		}
		if server.AuthMessage != "" {
			fmt.Fprintf(b, "       %s\n", server.AuthMessage)
		}
		for _, action := range server.Actions {
			fmt.Fprintf(b, "       suggested: %s\n", action)
		}
		if !full {
			continue
		}
		if server.URL != "" {
			fmt.Fprintf(b, "       url: %s\n", server.URL)
		}
		if server.Command != "" {
			fmt.Fprintf(b, "       command: %s\n", server.Command)
		}
		for _, arg := range server.Args {
			fmt.Fprintf(b, "       arg: %s\n", arg)
		}
		for _, item := range server.Env {
			fmt.Fprintf(b, "       env %s=%s\n", item.Name, item.Value)
		}
		for _, item := range server.Headers {
			fmt.Fprintf(b, "       header %s=%s\n", item.Name, item.Value)
		}
	}
}

func writeActions(b *strings.Builder, view report) {
	fmt.Fprintf(b, "\nSuggested actions\n")
	if len(view.Actions) == 0 {
		fmt.Fprintf(b, "  %s none\n", markInfo)
		return
	}
	for _, action := range view.Actions {
		fmt.Fprintf(b, "  - %s\n", action)
	}
}

func writeNetwork(b *strings.Builder, network networkReport) {
	fmt.Fprintf(b, "\nNetwork\n")
	fmt.Fprintf(b, "  %s process HTTP proxy: %s\n", markInfo, onOff(network.ProcessHTTP))
	fmt.Fprintf(b, "  %s process HTTPS proxy: %s\n", markInfo, onOff(network.ProcessHTTPS))
	if network.ProcessNoProxy == "" {
		fmt.Fprintf(b, "  %s process NO_PROXY: unset\n", markInfo)
	} else {
		fmt.Fprintf(b, "  %s process NO_PROXY: %s\n", markInfo, network.ProcessNoProxy)
	}
	mark := markInfo
	if network.ProxyDiffers {
		mark = markBad
	} else if network.BrokerObserved {
		mark = markOK
	}
	fmt.Fprintf(b, "  %s %s\n", mark, network.BrokerNote)
	for _, diff := range network.Differences {
		fmt.Fprintf(b, "       %s\n", diff)
	}
	for _, cert := range network.Certificates {
		if cert.Set {
			fmt.Fprintf(b, "  %s %s: set (%s)\n", markInfo, cert.Name, cert.BaseName)
			continue
		}
		fmt.Fprintf(b, "  %s %s: unset\n", markInfo, cert.Name)
	}
	for _, server := range network.ServerProxies {
		for _, variable := range server.Variables {
			fmt.Fprintf(b, "  %s %s %s: server %s, process %s", markInfo, server.Name, variable.Name, endpointText(variable.Server, variable.ServerHost), endpointText(variable.Process, variable.ProcessHost))
			if variable.HostsDiffer {
				fmt.Fprintf(b, ", hosts differ")
			}
			fmt.Fprintln(b)
		}
	}
	if network.Contact != "" {
		fmt.Fprintf(b, "  %s %s\n", markInfo, network.Contact)
	}
	if network.Probe != nil {
		mark = markBad
		if network.Probe.Class == "ok" {
			mark = markOK
		}
		if network.Probe.Class == "" {
			mark = markInfo
		}
		fmt.Fprintf(b, "  %s probe %s", mark, network.Probe.Server)
		if network.Probe.Class != "" {
			fmt.Fprintf(b, ": %s", network.Probe.Class)
		}
		fmt.Fprintln(b)
		if network.Probe.Detail != "" {
			fmt.Fprintf(b, "       %s\n", network.Probe.Detail)
		}
	}
}

func endpointText(state, host string) string {
	if state == "unset" {
		return "unset"
	}
	if host == "" {
		return "set"
	}
	return "set (" + host + ")"
}
