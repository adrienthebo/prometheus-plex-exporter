package plextv

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testPINID   = 564964751
	testPINCode = "8lzjqnq8lye02n52jq3fqxf8e"
	testToken   = "account-token"
)

// fakePlexTV serves the two PIN endpoints of plex.tv. The PIN stays
// unclaimed for the first unclaimedPolls checks, then carries testToken.
// Responses follow the examples in "Authenticating with Plex", where an
// unclaimed PIN has a null authToken.
type fakePlexTV struct {
	t              *testing.T
	unclaimedPolls int

	mu        sync.Mutex
	polls     int
	clientIDs map[string]bool
}

func (f *fakePlexTV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r.Header.Get("Accept") != "application/json" {
		f.t.Errorf("%s %s: Accept = %q", r.Method, r.URL.Path, r.Header.Get("Accept"))
	}
	if r.Header.Get("X-Plex-Product") != "test-product" {
		f.t.Errorf("%s %s: X-Plex-Product = %q", r.Method, r.URL.Path, r.Header.Get("X-Plex-Product"))
	}
	f.clientIDs[r.Header.Get("X-Plex-Client-Identifier")] = true

	authToken := any(nil)
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v2/pins":
		if r.URL.Query().Get("strong") != "true" {
			f.t.Errorf("create PIN: strong = %q", r.URL.Query().Get("strong"))
		}
	case r.Method == http.MethodGet && r.URL.Path == "/api/v2/pins/564964751":
		if r.URL.Query().Get("code") != testPINCode {
			f.t.Errorf("check PIN: code = %q", r.URL.Query().Get("code"))
		}
		f.polls++
		if f.polls > f.unclaimedPolls {
			authToken = testToken
		}
	default:
		http.NotFound(w, r)
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":        testPINID,
		"code":      testPINCode,
		"expiresIn": 1800,
		"authToken": authToken,
	})
}

func newTestLogin(t *testing.T, handler http.Handler) *Login {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	login, err := NewLogin("test-product")
	if err != nil {
		t.Fatal(err)
	}
	login.APIURL = srv.URL
	login.PollInterval = time.Millisecond

	return login
}

func TestLoginReturnsTokenOnceClaimed(t *testing.T) {
	fake := &fakePlexTV{t: t, unclaimedPolls: 3, clientIDs: map[string]bool{}}
	login := newTestLogin(t, fake)
	ctx := context.Background()

	pin, err := login.CreatePIN(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pin.ID != testPINID || pin.Code != testPINCode {
		t.Fatalf("CreatePIN = %+v", pin)
	}

	token, err := login.WaitForToken(ctx, pin)
	if err != nil {
		t.Fatal(err)
	}
	if token != testToken {
		t.Errorf("token = %q, want %q", token, testToken)
	}
	if fake.polls != 4 {
		t.Errorf("polls = %d, want 4", fake.polls)
	}
	if len(fake.clientIDs) != 1 || !fake.clientIDs[login.ClientID] {
		t.Errorf("client IDs sent = %v, want only %q", fake.clientIDs, login.ClientID)
	}
}

func TestWaitForTokenFailsWhenPlexRejectsPIN(t *testing.T) {
	login := newTestLogin(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))

	_, err := login.WaitForToken(context.Background(), &PIN{ID: testPINID, Code: testPINCode})
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("err = %v, want a 404 error", err)
	}
}

func TestWaitForTokenStopsWhenContextEnds(t *testing.T) {
	fake := &fakePlexTV{t: t, unclaimedPolls: 1 << 30, clientIDs: map[string]bool{}}
	login := newTestLogin(t, fake)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_, err := login.WaitForToken(ctx, &PIN{ID: testPINID, Code: testPINCode})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestURLCarriesClientIDCodeAndProduct(t *testing.T) {
	login := &Login{Product: "My Cool Plex App", ClientID: "client-1", AuthAppURL: DefaultAuthAppURL}

	got := login.URL(&PIN{Code: testPINCode})

	prefix := "https://app.plex.tv/auth#?"
	if !strings.HasPrefix(got, prefix) {
		t.Fatalf("URL = %q, want prefix %q", got, prefix)
	}
	params, err := url.ParseQuery(strings.TrimPrefix(got, prefix))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"clientID":                 "client-1",
		"code":                     testPINCode,
		"context[device][product]": "My Cool Plex App",
	}
	for key, value := range want {
		if params.Get(key) != value {
			t.Errorf("%s = %q, want %q", key, params.Get(key), value)
		}
	}
}

func TestNewLoginUsesDistinctClientIDs(t *testing.T) {
	first, err := NewLogin("p")
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewLogin("p")
	if err != nil {
		t.Fatal(err)
	}
	if first.ClientID == second.ClientID {
		t.Errorf("both logins use client ID %q", first.ClientID)
	}
}
