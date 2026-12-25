// Package plextv signs in to a plex.tv account to obtain an access token.
//
// It follows Plex's PIN flow, described in "Authenticating with Plex"
// (https://forums.plex.tv/t/authenticating-with-plex/609370): create a PIN,
// send the user to the Auth App to claim it, then poll the PIN until it
// carries the account's token.
package plextv

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	DefaultAPIURL     = "https://plex.tv"
	DefaultAuthAppURL = "https://app.plex.tv/auth"
)

// Login holds the identity a sign-in presents to plex.tv. Product is the
// name shown in the account's Authorized Devices, and ClientID identifies
// this device; every request in one sign-in must send the same ClientID.
type Login struct {
	Product      string
	ClientID     string
	APIURL       string
	AuthAppURL   string
	PollInterval time.Duration
	HTTPClient   *http.Client
}

// PIN is a sign-in request that the user claims in the Auth App. AuthToken
// is empty until they do.
type PIN struct {
	ID        int    `json:"id"`
	Code      string `json:"code"`
	AuthToken string `json:"authToken"`
}

// NewLogin returns a Login against plex.tv with a random client ID, so
// each sign-in appears as its own device that can be revoked alone.
func NewLogin(product string) (*Login, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}

	return &Login{
		Product:      product,
		ClientID:     hex.EncodeToString(id),
		APIURL:       DefaultAPIURL,
		AuthAppURL:   DefaultAuthAppURL,
		PollInterval: time.Second,
		HTTPClient:   http.DefaultClient,
	}, nil
}

// CreatePIN asks plex.tv for a new PIN.
func (l *Login) CreatePIN(ctx context.Context) (*PIN, error) {
	return l.do(ctx, http.MethodPost, "/api/v2/pins", url.Values{"strong": {"true"}})
}

// URL returns the Auth App address where the user claims pin.
func (l *Login) URL(pin *PIN) string {
	params := url.Values{
		"clientID":                 {l.ClientID},
		"code":                     {pin.Code},
		"context[device][product]": {l.Product},
	}

	return l.AuthAppURL + "#?" + params.Encode()
}

// WaitForToken polls pin until the user claims it and returns the token.
// It stops with an error when plex.tv rejects the PIN, which it does once
// the PIN expires, or when ctx ends.
func (l *Login) WaitForToken(ctx context.Context, pin *PIN) (string, error) {
	ticker := time.NewTicker(l.PollInterval)
	defer ticker.Stop()

	path := "/api/v2/pins/" + strconv.Itoa(pin.ID)
	query := url.Values{"code": {pin.Code}}

	for {
		checked, err := l.do(ctx, http.MethodGet, path, query)
		if err != nil {
			return "", err
		}
		if checked.AuthToken != "" {
			return checked.AuthToken, nil
		}

		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func (l *Login) do(ctx context.Context, method, path string, query url.Values) (*PIN, error) {
	req, err := http.NewRequestWithContext(ctx, method, l.APIURL+path+"?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Product", l.Product)
	req.Header.Set("X-Plex-Client-Identifier", l.ClientID)

	resp, err := l.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%s %s: plex.tv returned %s", method, path, resp.Status)
	}

	var pin PIN
	if err := json.NewDecoder(resp.Body).Decode(&pin); err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}

	return &pin, nil
}
