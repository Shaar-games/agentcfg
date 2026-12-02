package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"agentcfg/internal/config"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Status is a local inspection, not a remote token-validity or identity claim.
// Authenticated means the stored access token has not expired (including the
// oauth2 refresh safety window). CanRefresh only indicates a stored refresh token.
type Status struct {
	Enabled       bool
	Stored        bool
	Authenticated bool
	CanRefresh    bool
	Account       string
	Expiry        time.Time
	Scopes        []string
	// AuthorizationObserved records an actual OAuth challenge or saved grant,
	// never a prediction based only on an HTTP URL.
	AuthorizationObserved bool
	LoginRequired         bool
	RequiredScopes        []string
}

// Inspect does no networking, refresh, directory creation or login.
func Inspect(ctx context.Context, server config.Server, opts Options) (Status, error) {
	result := Status{Enabled: server.OAuth != nil}
	if server.OAuth == nil {
		return result, nil
	}
	result.Account = server.OAuth.Account
	if err := validateServer(server); err != nil {
		return result, err
	}
	store, _, err := resolveStore(opts)
	if err != nil {
		return result, err
	}
	key := CredentialKey(server)
	record, err := loadRecord(ctx, store, key)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return result, err
	}
	requirement, err := loadAuthorizationRequirement(ctx, store, key)
	if err != nil {
		return result, err
	}
	result.AuthorizationObserved = record != nil || requirement != nil
	if record != nil {
		result.Stored = true
		result.Authenticated = !record.RefreshInProgress && record.Token.Valid()
		result.CanRefresh = !record.RefreshInProgress && record.Token.RefreshToken != ""
		result.Expiry = record.Token.Expiry
		result.Scopes = append([]string(nil), record.Scopes...)
		result.LoginRequired = !result.Authenticated && !result.CanRefresh
	}
	if requirementApplies(requirement, record) || record == nil && requirement != nil {
		result.LoginRequired = true
		result.RequiredScopes = append([]string(nil), requirement.Scopes...)
	}
	return result, nil
}

// Logout removes only this account/server's locally cached credentials. It
// does not claim to revoke a grant at the provider. Existing token sources
// notice deletion on their next Token call.
func Logout(ctx context.Context, server config.Server, opts Options) error {
	if server.OAuth == nil {
		return nil
	}
	if err := validateServer(server); err != nil {
		return err
	}
	store, locker, err := resolveStore(opts)
	if err != nil {
		return err
	}
	key := CredentialKey(server)
	// A missing store should not be created by a logout command.
	value, err := store.Load(ctx, key)
	clear(value)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	unlock, err := locker.Lock(ctx, key)
	if err != nil {
		return err
	}
	defer unlock()
	if err := store.Delete(ctx, key); err != nil {
		return err
	}
	// Keep the observed discovery location so login still works for servers
	// that challenge only protected tools. Drop the rejected grant and scopes.
	previous, err := loadAuthorizationRequirement(ctx, store, key)
	if err != nil {
		return err
	}
	requirement := &authorizationRequirement{
		Version: 1, Identity: key, Required: true,
	}
	if previous != nil {
		requirement.ResourceMetadataURL = previous.ResourceMetadataURL
	}
	return saveAuthorizationRequirement(ctx, store, requirement)
}

// Login initializes a real MCP connection through the official SDK. It succeeds
// only after credentials are securely persisted and MCP initialization succeeds.
// The caller implements the explicit browser/manual callback UI using Fetcher;
// this package never creates an HTTP listener or opens a browser.
func Login(ctx context.Context, server config.Server, opts Options) error {
	if opts.AuthorizationCodeFetcher == nil {
		return ErrLoginRequired
	}
	if err := validateServer(server); err != nil {
		return err
	}
	store, _, err := resolveStore(opts)
	if err != nil {
		return err
	}
	opts.Store = store
	key := CredentialKey(server)
	record, err := loadRecord(ctx, store, key)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	requirement, err := loadAuthorizationRequirement(ctx, store, key)
	if err != nil {
		return err
	}
	pending := requirementApplies(requirement, record)
	if pending {
		// A tools/call scope challenge must survive a separate manual login,
		// whose initialize request may require fewer scopes than the failed tool.
		opts.requiredScopes = unionScopes(opts.requiredScopes, requirement.Scopes)
	}
	// Explicit login starts a fresh authorization, retaining the existing
	// encrypted record until a replacement grant has been safely persisted.
	h, err := newHandler(ctx, server, opts, false)
	if err != nil {
		return err
	}
	if h == nil {
		return fmt.Errorf("OAuth is not configured for this server")
	}
	client, err := newHTTPClient(server, opts.HTTPClient)
	if err != nil {
		return err
	}
	u, _ := url.Parse(server.URL)
	client.Transport = &resourceTransport{next: client.Transport, origin: u.Scheme + "://" + u.Host, headers: server.Headers}
	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "agentcfg-auth", Version: "1"}, nil)
	session, err := mcpClient.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: client, OAuthHandler: h}, nil)
	if err != nil {
		return safeError("OAuth MCP login", err)
	}
	closeErr := session.Close()
	handler := h.(*handler)
	if !handler.persisted.Load() && pending && closeErr == nil {
		// Some servers allow anonymous initialization and challenge only
		// protected operations. Reuse the observed discovery parameters for
		// this explicit login without resending the rejected operation.
		request := (&http.Request{Method: http.MethodPost, URL: u}).WithContext(ctx)
		if err := handler.authorize(ctx, request, requirement.response(), requirement.Scopes); err != nil {
			return err
		}
	}
	status, err := Inspect(ctx, server, opts)
	if err != nil {
		return err
	}
	if !handler.persisted.Load() || !status.Stored {
		return fmt.Errorf("server completed MCP initialization without a new OAuth grant; no new login was recorded")
	}
	if status.LoginRequired {
		return fmt.Errorf("OAuth authorization did not grant the required permissions: %w", ErrLoginRequired)
	}
	if closeErr != nil {
		return safeError("close OAuth MCP login session", closeErr)
	}
	return nil
}

// ParseAuthorizationResponse validates a caller-supplied complete redirect URL.
// The official SDK subsequently validates state and issuer against its flow.
// A bare code is insufficient: callers must preserve state and optional iss.
func ParseAuthorizationResponse(redirectURL, responseURL string) (*sdkauth.AuthorizationResult, error) {
	if err := allowedURL(redirectURL, config.Server{URL: redirectURL}); err != nil {
		return nil, fmt.Errorf("invalid configured OAuth redirect URL")
	}
	if len(responseURL) > 16384 {
		return nil, fmt.Errorf("OAuth response URL exceeds size limit")
	}
	expected, err := url.Parse(redirectURL)
	if err != nil || expected.Host == "" || expected.RawQuery != "" || expected.ForceQuery || expected.Fragment != "" || expected.User != nil {
		return nil, fmt.Errorf("invalid configured OAuth redirect URL")
	}
	actual, err := url.Parse(responseURL)
	if err != nil || actual.User != nil || strings.Contains(responseURL, "#") ||
		actual.Scheme != expected.Scheme || !strings.EqualFold(actual.Host, expected.Host) ||
		actual.EscapedPath() != expected.EscapedPath() || actual.Opaque != "" {
		return nil, fmt.Errorf("OAuth response URL does not match the configured redirect")
	}
	query, err := url.ParseQuery(actual.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("invalid OAuth response query")
	}
	for _, name := range []string{"code", "state", "iss", "error", "error_description"} {
		if len(query[name]) > 1 {
			return nil, fmt.Errorf("OAuth response repeats %s", name)
		}
	}
	if query.Has("error") {
		return nil, fmt.Errorf("OAuth provider declined authorization")
	}
	if query.Get("code") == "" || query.Get("state") == "" {
		return nil, fmt.Errorf("OAuth response requires code and state")
	}
	return &sdkauth.AuthorizationResult{Code: query.Get("code"), State: query.Get("state"), Iss: query.Get("iss")}, nil
}
