package plex

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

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
