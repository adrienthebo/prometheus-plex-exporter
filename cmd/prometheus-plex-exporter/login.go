package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/go-kit/log/level"

	"github.com/grafana/plexporter/pkg/plextv"
)

const (
	loginProduct = "prometheus-plex-exporter"
	loginTimeout = 5 * time.Minute
)

// login signs in to plex.tv and prints the account's token on stdout, so
// it can be captured into PLEX_TOKEN. Instructions go to stderr.
func login(ctx context.Context) int {
	l, err := plextv.NewLogin(loginProduct)
	if err != nil {
		level.Error(log).Log("msg", "cannot create plex.tv login", "error", err)
		return 1
	}

	pin, err := l.CreatePIN(ctx)
	if err != nil {
		level.Error(log).Log("msg", "cannot create plex.tv PIN", "error", err)
		return 1
	}

	fmt.Fprintf(os.Stderr, "Sign in as the Plex server administrator at:\n\n  %s\n\nWaiting up to %s.\n", l.URL(pin), loginTimeout)

	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()

	token, err := l.WaitForToken(ctx, pin)
	if err != nil {
		level.Error(log).Log("msg", "plex.tv sign-in did not complete", "error", err)
		return 1
	}

	fmt.Println(token)
	return 0
}
