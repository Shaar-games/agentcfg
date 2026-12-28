package doctor

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentcfg/internal/bootstrap"
	"agentcfg/internal/broker"
	"agentcfg/internal/config"
)

const probeTimeout = 5 * time.Second

var errCredentialRedirect = errors.New("redirect adds credentials")

type networkReport struct {
	ProcessHTTP    bool          `json:"processHttpProxy"`
	ProcessHTTPS   bool          `json:"processHttpsProxy"`
	ProcessNoProxy string        `json:"processNoProxy,omitempty"`
	BrokerObserved bool          `json:"brokerObserved"`
	BrokerNote     string        `json:"brokerNote"`
	ProxyDiffers   bool          `json:"proxyDiffers,omitempty"`
	Differences    []string      `json:"differences,omitempty"`
	Certificates   []certInfo    `json:"certificates"`
	ServerProxies  []serverProxy `json:"serverProxies"`
	Probe          *probeResult  `json:"probe,omitempty"`
	Contact        string        `json:"contact,omitempty"`
}

type certInfo struct {
	Name     string `json:"name"`
	Set      bool   `json:"set"`
	Status   string `json:"status,omitempty"`
	BaseName string `json:"baseName,omitempty"`
}

type serverProxy struct {
	Name      string         `json:"name"`
	Route     string         `json:"route,omitempty"`
	Variables []proxyCompare `json:"variables"`
}

type proxyCompare struct {
	Name        string `json:"name"`
	Server      string `json:"server"`
	Process     string `json:"process"`
	HostsDiffer bool   `json:"hostsDiffer,omitempty"`
	ServerHost  string `json:"serverHost,omitempty"`
	ProcessHost string `json:"processHost,omitempty"`
}

type probeResult struct {
	Server string `json:"server"`
	Class  string `json:"class,omitempty"`
	Status int    `json:"status,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func collectNetwork(ctx context.Context, home string, status broker.Status, statusErr error, opt options, servers []config.Server, matched bool, miss serverReport) (networkReport, error) {
	if err := ctx.Err(); err != nil {
		return networkReport{}, err
	}
	process := broker.CurrentProxy()
	report := networkReport{
		ProcessHTTP:    process.HTTPProxy,
		ProcessHTTPS:   process.HTTPSProxy,
		ProcessNoProxy: broker.SafeNoProxy(process.NoProxy),
		Certificates:   certificateInfo(),
		ServerProxies:  make([]serverProxy, 0, len(servers)),
		Differences:    []string{},
	}
	if statusErr == nil && status.Running {
		report.BrokerObserved = true
		report.Differences = proxyDiffs(process, status.Proxy)
		report.ProxyDiffers = len(report.Differences) > 0
		if report.ProxyDiffers {
			report.BrokerNote = "broker proxy differs from this process"
		} else {
			report.BrokerNote = "broker proxy matches this process"
		}
	} else if statusErr != nil {
		report.BrokerNote = "broker status unavailable; the detached process environment was not observed"
	} else {
		report.BrokerNote = "broker stopped; the detached process environment was not observed"
	}
	selected := make(map[string]config.Server, len(servers))
	for _, server := range servers {
		selected[server.Name] = server
		report.ServerProxies = append(report.ServerProxies, compareServerProxy(server))
	}
	native, err := bootstrap.DiscoverServers(home)
	if err != nil {
		report.Differences = append(report.Differences, "native configuration unavailable")
	} else {
		for _, candidate := range native.Servers {
			server, ok := selected[candidate.NativeName]
			if !ok {
				continue
			}
			var changes []string
			if server.Type != candidate.Server.Type || urlHost(server.URL) != urlHost(candidate.Server.URL) {
				changes = append(changes, "transport or host")
			}
			for _, key := range proxyVariables {
				if envValue(server.Env, key) != envValue(candidate.Server.Env, key) {
					changes = append(changes, key)
				}
			}
			if len(changes) == 0 {
				continue
			}
			for _, origin := range candidate.Origins {
				if !origin.Inactive && (opt.harness == "" || origin.Harness == opt.harness) {
					report.Differences = append(report.Differences, fmt.Sprintf("%s native %s differs in %s", origin.Harness, server.Name, strings.Join(changes, ", ")))
				}
			}
		}
	}
	switch {
	case opt.server != "" && !matched:
		if miss.Status == "NOT ENABLED" {
			report.Contact = "server is not enabled for this harness; no request was sent"
		} else {
			report.Contact = "server was not found; no request was sent"
		}
	case opt.server == "":
		report.Contact = "proxy configuration only; servers were not contacted"
	case len(servers) == 1 && strings.TrimSpace(servers[0].URL) == "":
		report.Contact = "server has no URL; no request was sent"
	default:
		report.Contact = "one server was probed"
		result := probeServer(ctx, servers[0])
		if err := ctx.Err(); err != nil {
			return networkReport{}, err
		}
		report.Probe = &result
	}
	return report, nil
}

func certificateInfo() []certInfo {
	names := []string{"SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE"}
	out := make([]certInfo, 0, len(names))
	for _, name := range names {
		value := strings.TrimSpace(os.Getenv(name))
		item := certInfo{Name: name, Set: value != ""}
		if item.Set {
			item.BaseName = filepath.Base(value)
			info, err := os.Stat(value)
			switch {
			case err != nil:
				item.Status = "unavailable"
			case name == "SSL_CERT_DIR" && info.IsDir():
				item.Status = "directory found"
			case !info.Mode().IsRegular() || info.Size() > 8<<20:
				item.Status = "not a regular CA bundle under 8 MiB"
			default:
				pem, err := os.ReadFile(value)
				if err != nil || !x509.NewCertPool().AppendCertsFromPEM(pem) {
					item.Status = "no readable PEM certificates"
				} else {
					item.Status = "contains PEM certificates"
				}
			}
		}
		out = append(out, item)
	}
	return out
}

func proxyDiffs(process, brokerSnap broker.ProxySnapshot) []string {
	var diffs []string
	if process.HTTPProxy != brokerSnap.HTTPProxy {
		diffs = append(diffs, fmt.Sprintf("HTTP proxy process %s, broker %s", onOff(process.HTTPProxy), onOff(brokerSnap.HTTPProxy)))
	} else if process.HTTPHost != brokerSnap.HTTPHost {
		diffs = append(diffs, "HTTP proxy hosts differ")
	}
	if process.HTTPSProxy != brokerSnap.HTTPSProxy {
		diffs = append(diffs, fmt.Sprintf("HTTPS proxy process %s, broker %s", onOff(process.HTTPSProxy), onOff(brokerSnap.HTTPSProxy)))
	} else if process.HTTPSHost != brokerSnap.HTTPSHost {
		diffs = append(diffs, "HTTPS proxy hosts differ")
	}
	processNo := broker.SafeNoProxy(process.NoProxy)
	brokerNo := broker.SafeNoProxy(brokerSnap.NoProxy)
	if processNo != brokerNo {
		diffs = append(diffs, fmt.Sprintf("NO_PROXY process %q, broker %q", displayNoProxy(processNo), displayNoProxy(brokerNo)))
	}
	return diffs
}

func onOff(set bool) string {
	if set {
		return "set"
	}
	return "unset"
}

func displayNoProxy(value string) string {
	if value == "" {
		return "unset"
	}
	return value
}

var proxyVariables = []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY"}

func compareServerProxy(server config.Server) serverProxy {
	compared := serverProxy{Name: server.Name, Variables: make([]proxyCompare, 0, len(proxyVariables))}
	for _, name := range proxyVariables {
		serverSet, serverHost := endpointState(name, envValue(server.Env, name))
		processSet, processHost := endpointState(name, processEnv(name))
		item := proxyCompare{
			Name:    name,
			Server:  onOff(serverSet),
			Process: onOff(processSet),
		}
		if serverSet {
			item.ServerHost = serverHost
		}
		if processSet {
			item.ProcessHost = processHost
		}
		if serverSet && processSet && serverHost != processHost {
			item.HostsDiffer = true
		}
		compared.Variables = append(compared.Variables, item)
	}
	if server.URL != "" {
		req, err := http.NewRequest(http.MethodGet, server.URL, nil)
		compared.Route = "invalid"
		if err == nil {
			if proxy, err := config.ProxyForServer(server)(req); err == nil {
				compared.Route = "direct"
				if proxy != nil {
					compared.Route = "proxy " + proxy.Host
				}
			}
		}
	}
	return compared
}

func endpointState(name, raw string) (bool, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, ""
	}
	if name == "NO_PROXY" {
		return true, broker.SafeNoProxy(raw)
	}
	return true, broker.ProxyHost(raw)
}

func envValue(env map[string]string, key string) string {
	if len(env) == 0 {
		return ""
	}
	if value, ok := env[key]; ok {
		return value
	}
	for name, value := range env {
		if strings.EqualFold(name, key) {
			return value
		}
	}
	return ""
}

func processEnv(key string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return strings.TrimSpace(os.Getenv(strings.ToLower(key)))
}

func probeServer(ctx context.Context, server config.Server) probeResult {
	result := probeResult{Server: server.Name}
	requested, strippedUser, err := requestURL(server.URL)
	if err != nil {
		result.Class = "http"
		result.Detail = "request was not sent"
		return result
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, requested, nil)
	if err != nil {
		result.Class = "http"
		result.Detail = "request was not sent"
		return result
	}
	request.Header.Del("Authorization")
	request.Header.Del("Proxy-Authorization")
	transport := &http.Transport{Proxy: config.ProxyForServer(server)}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: probeTimeout, CheckRedirect: safeRedirect}
	response, err := client.Do(request)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	result.Class = classifyProbe(response, err)
	switch {
	case errors.Is(err, errCredentialRedirect):
		result.Detail = "redirect containing credentials was not followed"
	case response != nil:
		result.Status = response.StatusCode
		result.Detail = fmt.Sprintf("HTTP %d", response.StatusCode)
	}
	if strippedUser {
		if result.Detail != "" {
			result.Detail += "; "
		}
		result.Detail += "URL credentials were not sent"
	}
	return result
}

func requestURL(raw string) (string, bool, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", false, errors.New("invalid probe URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", false, errors.New("invalid probe URL")
	}
	stripped := parsed.User != nil || parsed.RawQuery != ""
	parsed.User, parsed.RawQuery, parsed.Fragment = nil, "", ""
	return parsed.String(), stripped, nil
}

func safeRedirect(request *http.Request, _ []*http.Request) error {
	if request.URL != nil && request.URL.User != nil {
		return errCredentialRedirect
	}
	return http.ErrUseLastResponse
}

func classifyProbe(response *http.Response, err error) string {
	if response != nil && response.StatusCode == http.StatusProxyAuthRequired {
		return "proxy"
	}
	if errors.Is(err, errCredentialRedirect) {
		return "http"
	}
	if err != nil {
		switch {
		case isTimeout(err):
			return "timeout"
		case isDNS(err):
			return "dns"
		case isTLS(err):
			return "tls"
		case isProxyErr(err):
			return "proxy"
		default:
			return "http"
		}
	}
	if response == nil {
		return "http"
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return "ok"
	}
	return "http"
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func isDNS(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr)
}

func isTLS(err error) bool {
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	var roots x509.SystemRootsError
	var record *tls.RecordHeaderError
	if errors.As(err, &unknown) || errors.As(err, &invalid) || errors.As(err, &host) || errors.As(err, &roots) || errors.As(err, &record) {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "tls:") || strings.Contains(message, "x509:")
}

func isProxyErr(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "proxyconnect") || strings.Contains(message, "proxy authentication required")
}
