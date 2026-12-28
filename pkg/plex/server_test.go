package plex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/grafana/plexporter/pkg/metrics"
	dto "github.com/prometheus/client_model/go"
)

// Plex returns the same bandwidth entries on every refresh until it records
// new traffic, so a refresh with nothing newer must not count them again.
func TestRefreshBandwidth_UnchangedEntriesCountOnce(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"MediaContainer":{"StatisticsBandwidth":[
			{"at":1000,"lan":false,"bytes":100},
			{"at":1001,"lan":false,"bytes":100}
		]}}`)
	}))
	defer api.Close()

	client, err := NewClient(api.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{ID: "bandwidth-id", Name: "bandwidth", Client: client, lastBandwidthAt: 999}
	// The counter is global, so drop what earlier runs (-count) added.
	metrics.MetricTransmittedBytesTotal.DeleteLabelValues("plex", server.Name, server.ID)

	for range 3 {
		if err := server.refreshBandwidth(); err != nil {
			t.Fatal(err)
		}
	}

	m := &dto.Metric{}
	if err := metrics.MetricTransmittedBytesTotal.WithLabelValues("plex", server.Name, server.ID).Write(m); err != nil {
		t.Fatal(err)
	}
	if got := value(m); got != 200 {
		t.Fatalf("transmit_bytes_total = %v, want 200", got)
	}
}

// After a Plex upgrade, server_info reports only the version now running.
func TestRefreshServerInfo_UpgradeReplacesVersion(t *testing.T) {
	var version atomic.Value
	version.Store("1.40.0")
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"MediaContainer":{"version":%q,"platform":"Linux","platformVersion":"6.1"}}`, version.Load())
	}))
	defer api.Close()

	client, err := NewClient(api.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{ID: "info-id", Name: "info", Client: client}

	if err := server.refreshServerInfo(); err != nil {
		t.Fatal(err)
	}
	version.Store("1.41.0")
	if err := server.refreshServerInfo(); err != nil {
		t.Fatal(err)
	}

	var versions []string
	for _, mf := range gather(t, metrics.ServerInfo) {
		for _, m := range mf.GetMetric() {
			versions = append(versions, label(m, "version"))
		}
	}
	if len(versions) != 1 || versions[0] != "1.41.0" {
		t.Fatalf("server_info versions = %v, want [1.41.0]", versions)
	}
}

// plexUp reads the plex_up gauge.
func plexUp(t *testing.T) float64 {
	t.Helper()

	m := &dto.Metric{}
	if err := metrics.PlexUp.Write(m); err != nil {
		t.Fatal(err)
	}
	return value(m)
}

// Plex may be restarting when the exporter starts. NewServer retries until
// Plex answers.
func TestNewServer_RetriesUntilPlexAnswers(t *testing.T) {
	var attempts atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/media/providers":
			if attempts.Add(1) == 1 {
				http.Error(w, "restarting", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"MediaContainer":{"friendlyName":"laurel","machineIdentifier":"server-id"}}`)
		case "/":
			fmt.Fprint(w, `{"MediaContainer":{"version":"1.41.0"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server, err := NewServer(ctx, api.URL, "token", log.NewNopLogger())
	if err != nil {
		t.Fatal(err)
	}

	if got := attempts.Load(); got != 2 {
		t.Fatalf("refresh attempts = %d, want 2", got)
	}
	server.mtx.Lock()
	name := server.Name
	server.mtx.Unlock()
	if name != "laurel" {
		t.Fatalf("server name = %q, want laurel", name)
	}
	if got := plexUp(t); got != 1 {
		t.Fatalf("plex_up = %v, want 1", got)
	}
}

// An error status fails the refresh even when its body is valid JSON, so
// metrics keep the last known server labels.
func TestRefresh_ErrorStatusWithJSONBodyFails(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"MediaContainer":{}}`)
	}))
	defer api.Close()

	client, err := NewClient(api.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{ID: "server-id", Name: "laurel", Client: client}
	metrics.PlexUp.Set(1)

	if err := server.refresh(); err == nil {
		t.Fatal("refresh succeeded, want an error")
	}
	if server.Name != "laurel" || server.ID != "server-id" {
		t.Fatalf("server = %q/%q, want laurel/server-id", server.Name, server.ID)
	}
	if got := plexUp(t); got != 0 {
		t.Fatalf("plex_up = %v, want 0", got)
	}
}

// Retrying can't fix a rejected token, so NewServer fails at once.
func TestNewServer_RejectedTokenFails(t *testing.T) {
	var attempts atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer api.Close()

	_, err := NewServer(context.Background(), api.URL, "wrong", log.NewNopLogger())
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("NewServer error = %v, want ErrUnauthorized", err)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("refresh attempts = %d, want 1", got)
	}
}

// Shutting down while Plex is unreachable stops the retries.
func TestNewServer_StopsRetryingOnShutdown(t *testing.T) {
	attempted := make(chan struct{}, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case attempted <- struct{}{}:
		default:
		}
		http.Error(w, "restarting", http.StatusServiceUnavailable)
	}))
	defer api.Close()

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := NewServer(ctx, api.URL, "token", log.NewNopLogger())
		result <- err
	}()

	select {
	case <-attempted:
	case <-time.After(5 * time.Second):
		t.Fatal("NewServer never contacted Plex")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("NewServer error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("NewServer didn't return after shutdown")
	}
	if got := plexUp(t); got != 0 {
		t.Fatalf("plex_up = %v, want 0", got)
	}
}
