package plex

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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
