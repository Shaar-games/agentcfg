package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
)

func TestInteractiveExplicitUsesSavedCredentialsBeforeChallenge(t *testing.T) {
	for _, refresh := range []bool{false, true} {
		name := "valid"
		if refresh {
			name = "expired with refresh"
		}
		t.Run(name, func(t *testing.T) {
			f := newOAuthFixture(t)
			store := testStore(t)
			f.authorize(t, store)
			if refresh {
				expireRecord(t, store, CredentialKey(f.server))
			}
			var prompts atomic.Int32
			h, err := NewInteractiveHandler(t.Context(), f.server, Options{Store: store, AuthorizationCodeFetcher: func(ctx context.Context, args *sdkauth.AuthorizationArgs) (*sdkauth.AuthorizationResult, error) {
				prompts.Add(1)
				return f.fetch(ctx, args)
			}})
			if err != nil {
				t.Fatal(err)
			}
			assertInteractiveToken(t, h)
			wantRefreshes := int32(0)
			if refresh {
				wantRefreshes = 1
			}
			if prompts.Load() != 0 || f.refreshes.Load() != wantRefreshes {
				t.Fatalf("initial credentials prompted or refreshed incorrectly: prompts=%d refreshes=%d", prompts.Load(), f.refreshes.Load())
			}
			state := h.(*interactiveHandler)
			if state.AuthorizationPending() || state.AuthorizationAttempts() != uint64(wantRefreshes) {
				t.Fatalf("only a refresh should extend discovery after a credential lookup: pending=%t attempts=%d", state.AuthorizationPending(), state.AuthorizationAttempts())
			}
		})
	}
}

type delayedCredentialStore struct {
	*fileStore
	started chan struct{}
	release chan struct{}
}

func (s *delayedCredentialStore) Load(ctx context.Context, key string) ([]byte, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return s.fileStore.Load(ctx, key)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestInteractiveCredentialLookupIsNotPendingAuthorization(t *testing.T) {
	f := newOAuthFixture(t)
	store := &delayedCredentialStore{fileStore: testStore(t), started: make(chan struct{}, 1), release: make(chan struct{})}
	f.authorize(t, store.fileStore)
	h, err := NewInteractiveHandler(t.Context(), f.server, Options{Store: store})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		source, err := h.TokenSource(ctx)
		if err == nil && source == nil {
			err = fmt.Errorf("lookup did not return the saved grant")
		}
		finished <- err
	}()
	select {
	case <-store.started:
	case <-ctx.Done():
		t.Fatal("lookup did not read the store")
	}
	state := h.(*interactiveHandler)
	if state.AuthorizationPending() || state.AuthorizationAttempts() != 0 {
		t.Fatal("a blocked cache read was counted as authorization")
	}
	close(store.release)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("credentials did not load after releasing the store")
	}
}

func TestInteractiveExplicitCredentialErrorsBeforeChallenge(t *testing.T) {
	for _, name := range []string{"missing", "expired without refresh", "corrupt", "wrong key"} {
		t.Run(name, func(t *testing.T) {
			f := newOAuthFixture(t)
			original := testStore(t)
			var store Store = original
			key := CredentialKey(f.server)
			if name != "missing" {
				f.authorize(t, store)
			}
			var want error
			switch name {
			case "expired without refresh":
				expireRecord(t, store, key)
				record, err := loadRecord(t.Context(), store, key)
				if err != nil {
					t.Fatal(err)
				}
				record.Token.RefreshToken = ""
				if err := saveRecord(t.Context(), store, key, record); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := store.Save(t.Context(), key, []byte("invalid credential record")); err != nil {
					t.Fatal(err)
				}
				want = ErrStoreCorrupt
			case "wrong key":
				var err error
				store, err = NewEncryptedFileStore(original.home, bytes.Repeat([]byte{0x32}, 32))
				if err != nil {
					t.Fatal(err)
				}
				want = ErrStoreCorrupt
			}
			var before []byte
			if name != "missing" {
				var err error
				before, err = os.ReadFile(original.filename(key, ".json"))
				if err != nil {
					t.Fatal(err)
				}
			}
			h, err := NewInteractiveHandler(t.Context(), f.server, Options{Store: store})
			if err != nil {
				t.Fatal(err)
			}
			source, err := h.TokenSource(t.Context())
			if source != nil || !errors.Is(err, want) {
				t.Fatalf("initial credential result: source=%T err=%v want=%v", source, err, want)
			}
			if name != "missing" {
				after, err := os.ReadFile(original.filename(key, ".json"))
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("unusable credentials were replaced: %v", err)
				}
			}
		})
	}
}

func TestInteractiveExplicitInvalidSystemKeyDoesNotDowngrade(t *testing.T) {
	t.Setenv("AGENTCFG_OAUTH_KEY", "invalid-key")
	f := newOAuthFixture(t)
	h, err := NewInteractiveHandler(t.Context(), f.server, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if source, err := h.TokenSource(t.Context()); source != nil || err == nil || needsInteractiveConsent(err) {
		t.Fatalf("invalid key was treated as anonymous access or missing consent: %T %v", source, err)
	}
}

func TestInteractiveExplicitMissingSystemKeyRemainsUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has a native secure store without an explicit key")
	}
	t.Setenv("AGENTCFG_OAUTH_KEY", "")
	if err := os.Unsetenv("AGENTCFG_OAUTH_KEY"); err != nil {
		t.Fatal(err)
	}
	f := newOAuthFixture(t)
	h, err := NewInteractiveHandler(t.Context(), f.server, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if source, err := h.TokenSource(t.Context()); source != nil || !errors.Is(err, ErrSecureStoreUnavailable) {
		t.Fatalf("unavailable secure store was treated as anonymous access: %T %v", source, err)
	}
}
