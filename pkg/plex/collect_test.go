package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jrudio/go-plex-client"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

const testSessionKey = "12"

type testClock struct {
	t time.Time
}

func (c *testClock) now() time.Time {
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.t = c.t.Add(d)
}

func newTestServer() *Server {
	server := &Server{ID: "server-id", Name: "laurel"}
	server.libraries = []*Library{
		{ID: "1", Name: "TV Shows", Type: "show", Server: server},
	}
	return server
}

func newCollectingSessions() (*sessions, *testClock) {
	clock := &testClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	s := NewSessions(context.Background(), newTestServer(), nil)
	s.now = clock.now
	return s, clock
}

// testSession is a session as /status/sessions describes it.
func testSession() *plex.Metadata {
	return &plex.Metadata{
		SessionKey: testSessionKey,
		Media: []plex.Media{{
			Bitrate:         4000,
			VideoResolution: "720",
			Part:            []plex.Part{{Decision: "transcode"}},
		}},
		Player:  plex.Player{Device: "Roku Ultra", Product: "Plex for Roku"},
		Session: plex.Session{ID: "a1b2", Bandwidth: 9500, Location: "wan"},
		User:    plex.User{Title: "alice"},
	}
}

// testEpisode is an item as /library/metadata/<ratingKey> describes it.
func testEpisode() *plex.Metadata {
	return &plex.Metadata{
		Type:             "episode",
		GrandparentTitle: "Severance",
		ParentTitle:      "Season 1",
		Title:            "Good News About Hell",
		LibrarySectionID: json.Number("1"),
		Media:            []plex.Media{{VideoResolution: "1080"}},
	}
}

func (s *sessions) set(state sessionState) {
	s.Update(testSessionKey, state, testSession(), testEpisode())
}

// gather collects c through a pedantic registry, which also checks that
// every metric matches a descriptor from Describe.
func gather(t *testing.T, c prometheus.Collector) []*dto.MetricFamily {
	t.Helper()

	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(c)

	mfs, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	return mfs
}

// find returns the metric named name for the given session, if any.
func find(mfs []*dto.MetricFamily, name, sessionKey string) *dto.Metric {
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			if label(m, "session") == sessionKey {
				return m
			}
		}
	}
	return nil
}

func label(m *dto.Metric, name string) string {
	for _, l := range m.GetLabel() {
		if l.GetName() == name {
			return l.GetValue()
		}
	}
	return ""
}

func value(m *dto.Metric) float64 {
	if m.Counter != nil {
		return m.Counter.GetValue()
	}
	return m.Gauge.GetValue()
}

func requireValue(t *testing.T, mfs []*dto.MetricFamily, name string, want float64) {
	t.Helper()

	m := find(mfs, name, testSessionKey)
	if m == nil {
		t.Fatalf("%s: no sample for session %s", name, testSessionKey)
	}
	if got := value(m); got != want {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func requireAbsent(t *testing.T, mfs []*dto.MetricFamily, name string) {
	t.Helper()

	if m := find(mfs, name, testSessionKey); m != nil {
		t.Fatalf("%s: unexpected sample %v", name, m)
	}
}

func TestCollect_BufferingCountsEventsAndSeconds(t *testing.T) {
	s, clock := newCollectingSessions()

	s.set(statePlaying)
	clock.advance(10 * time.Second)
	s.set(stateBuffering)
	clock.advance(3 * time.Second)
	s.set(statePlaying)
	clock.advance(20 * time.Second)
	s.set(stateBuffering)
	clock.advance(2 * time.Second)

	mfs := gather(t, s)
	requireValue(t, mfs, "buffer_events_total", 2)
	// The second buffering period is still in progress and counts so far.
	requireValue(t, mfs, "buffering_seconds_total", 5)
	requireValue(t, mfs, "play_seconds_total", 30)
}

// Plex repeats buffering notifications while a client stays stalled, so a
// buffering notification for a session that is already buffering
// continues the same stall.
func TestCollect_RepeatedBufferingNotificationsAreOneEvent(t *testing.T) {
	s, clock := newCollectingSessions()

	s.set(statePlaying)
	s.set(stateBuffering)
	clock.advance(time.Second)
	s.set(stateBuffering)
	clock.advance(time.Second)
	s.set(stateBuffering)
	clock.advance(time.Second)
	s.set(statePlaying)

	mfs := gather(t, s)
	requireValue(t, mfs, "buffer_events_total", 1)
	requireValue(t, mfs, "buffering_seconds_total", 3)
}

// Plex can flip a stalled session between paused and buffering.
func TestCollect_PauseBetweenBufferingIsTwoEvents(t *testing.T) {
	s, clock := newCollectingSessions()

	s.set(stateBuffering)
	clock.advance(time.Second)
	s.set(statePaused)
	clock.advance(time.Minute)
	s.set(stateBuffering)
	clock.advance(time.Second)
	s.set(statePlaying)

	mfs := gather(t, s)
	requireValue(t, mfs, "buffer_events_total", 2)
	requireValue(t, mfs, "buffering_seconds_total", 2)
}

func TestCollect_StopWhileBufferingEndsTheStall(t *testing.T) {
	tests := map[string]func(s *sessions){
		"stopped notification": func(s *sessions) {
			s.Update(testSessionKey, stateStopped, nil, nil)
		},
		"missing from live sessions": func(s *sessions) {
			s.ReconcileActive(map[string]struct{}{})
		},
	}

	for name, stop := range tests {
		t.Run(name, func(t *testing.T) {
			s, clock := newCollectingSessions()

			s.set(statePlaying)
			s.set(stateBuffering)
			clock.advance(4 * time.Second)
			stop(s)
			clock.advance(10 * time.Second)

			mfs := gather(t, s)
			requireValue(t, mfs, "buffer_events_total", 1)
			requireValue(t, mfs, "buffering_seconds_total", 4)
		})
	}
}

// A client can buffer at startup and give up before playing anything.
func TestCollect_StartupBufferingWithoutPlay(t *testing.T) {
	s, clock := newCollectingSessions()

	s.set(stateBuffering)
	clock.advance(8 * time.Second)
	s.Update(testSessionKey, stateStopped, nil, nil)

	mfs := gather(t, s)
	requireValue(t, mfs, "buffer_events_total", 1)
	requireValue(t, mfs, "buffering_seconds_total", 8)
	requireAbsent(t, mfs, "plays_total")
	requireAbsent(t, mfs, "play_seconds_total")
}

func TestCollect_PlayWithoutBufferingReportsZero(t *testing.T) {
	s, clock := newCollectingSessions()

	s.set(statePlaying)
	clock.advance(time.Minute)

	mfs := gather(t, s)
	requireValue(t, mfs, "buffer_events_total", 0)
	requireValue(t, mfs, "buffering_seconds_total", 0)
}

func TestCollect_TranscodeGaugesFollowLinkedTranscode(t *testing.T) {
	s, _ := newCollectingSessions()

	s.set(statePlaying)
	s.LinkTranscode(testSessionKey, "abc")

	mfs := gather(t, s)
	requireAbsent(t, mfs, "transcode_speed")

	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/abc", Speed: 2.5, Throttled: true})
	mfs = gather(t, s)
	requireValue(t, mfs, "transcode_speed", 2.5)
	requireValue(t, mfs, "transcode_throttled", 1)

	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/abc", Speed: 0.8})
	mfs = gather(t, s)
	requireValue(t, mfs, "transcode_speed", 0.8)
	requireValue(t, mfs, "transcode_throttled", 0)

	// A playing notification with no transcodeSession means the session
	// switched to direct play or direct stream.
	s.LinkTranscode(testSessionKey, "")
	mfs = gather(t, s)
	requireAbsent(t, mfs, "transcode_speed")
	requireAbsent(t, mfs, "transcode_throttled")
}

func TestCollect_TranscodeUpdateBeforeLink(t *testing.T) {
	s, _ := newCollectingSessions()

	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/abc", Speed: 1.5})
	s.set(stateBuffering)
	s.LinkTranscode(testSessionKey, "abc")

	requireValue(t, gather(t, s), "transcode_speed", 1.5)
}

func TestCollect_TranscodeForOtherSessionIgnored(t *testing.T) {
	s, _ := newCollectingSessions()

	s.set(statePlaying)
	s.LinkTranscode(testSessionKey, "abc")
	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/other", Speed: 9})

	requireAbsent(t, gather(t, s), "transcode_speed")
}

func TestCollect_TranscodeLeadGrowsWhileBuffering(t *testing.T) {
	s, _ := newCollectingSessions()

	s.set(stateBuffering)
	s.UpdatePlayhead(testSessionKey, 120*time.Second)
	s.LinkTranscode(testSessionKey, "abc")

	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/abc", MaxOffsetAvailable: 150.5})
	requireValue(t, gather(t, s), "transcode_lead_seconds", 30.5)

	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/abc", MaxOffsetAvailable: 160.5})
	requireValue(t, gather(t, s), "transcode_lead_seconds", 40.5)
}

func TestCollect_TranscodeLeadNegativeWhenPlayerIsAhead(t *testing.T) {
	s, _ := newCollectingSessions()

	// After a seek, the player waits on a position the transcode
	// hasn't reached.
	s.set(stateBuffering)
	s.UpdatePlayhead(testSessionKey, 600*time.Second)
	s.LinkTranscode(testSessionKey, "abc")
	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/abc", MaxOffsetAvailable: 590})

	requireValue(t, gather(t, s), "transcode_lead_seconds", -10)
}

func TestUpdatePlayhead_UnknownSessionIgnored(t *testing.T) {
	s, _ := newCollectingSessions()

	s.UpdatePlayhead(testSessionKey, time.Minute)

	if _, ok := s.sessions[testSessionKey]; ok {
		t.Fatal("UpdatePlayhead created a session")
	}
}

func TestLinkTranscode_UnknownSessionIgnored(t *testing.T) {
	s, _ := newCollectingSessions()

	s.LinkTranscode("missing", "abc")

	if _, ok := s.sessions["missing"]; ok {
		t.Fatal("LinkTranscode created a session")
	}
}

func TestPruneOldSessions_DropsUnlinkedTranscodes(t *testing.T) {
	s, _ := newCollectingSessions()

	s.set(statePlaying)
	s.LinkTranscode(testSessionKey, "linked")
	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/linked"})
	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/orphan"})

	s.pruneOldSessions()

	if _, ok := s.transcodes["/transcode/sessions/linked"]; !ok {
		t.Error("pruned a transcode a session links to")
	}
	if _, ok := s.transcodes["/transcode/sessions/orphan"]; ok {
		t.Error("kept a transcode no session links to")
	}
}

func TestPruneOldSessions_DropsTranscodeWithItsSession(t *testing.T) {
	s, clock := newCollectingSessions()

	s.set(statePlaying)
	s.LinkTranscode(testSessionKey, "abc")
	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/abc"})
	s.Update(testSessionKey, stateStopped, nil, nil)
	clock.advance(sessionTimeout + time.Second)

	s.pruneOldSessions()

	if len(s.sessions) != 0 || len(s.transcodes) != 0 {
		t.Fatalf("expected nothing left, got %d sessions and %d transcodes", len(s.sessions), len(s.transcodes))
	}
}

func TestCollect_SessionBandwidthAndLocation(t *testing.T) {
	s, _ := newCollectingSessions()

	s.set(statePlaying)

	mfs := gather(t, s)
	requireValue(t, mfs, "session_bandwidth_kbps", 9500)
	if got := label(find(mfs, "session_bandwidth_kbps", testSessionKey), "location"); got != "wan" {
		t.Fatalf("location = %q, want wan", got)
	}
}

func TestCollect_StoppedSessionKeepsCountersAndDropsGauges(t *testing.T) {
	s, _ := newCollectingSessions()

	s.set(statePlaying)
	s.LinkTranscode(testSessionKey, "abc")
	s.UpdateTranscode(plex.TranscodeSession{Key: "/transcode/sessions/abc", Speed: 2})
	s.Update(testSessionKey, stateStopped, nil, nil)

	mfs := gather(t, s)
	requireValue(t, mfs, "plays_total", 1)
	requireValue(t, mfs, "buffer_events_total", 0)
	requireAbsent(t, mfs, "session_bandwidth_kbps")
	requireAbsent(t, mfs, "transcode_speed")
	requireAbsent(t, mfs, "transcode_throttled")
}

func TestCollect_PlayLabels(t *testing.T) {
	s, _ := newCollectingSessions()

	s.set(statePlaying)

	m := find(gather(t, s), "plays_total", testSessionKey)
	want := map[string]string{
		"server_type":            "plex",
		"server":                 "laurel",
		"server_id":              "server-id",
		"library_type":           "show",
		"library":                "TV Shows",
		"library_id":             "1",
		"media_type":             "episode",
		"title":                  "Severance",
		"child_title":            "Season 1",
		"grandchild_title":       "Good News About Hell",
		"stream_type":            "transcode",
		"stream_resolution":      "720",
		"stream_file_resolution": "1080",
		"stream_bitrate":         "4000",
		"device":                 "Roku Ultra",
		"device_type":            "Plex for Roku",
		"location":               "wan",
		"user":                   "alice",
		"session":                testSessionKey,
	}
	for name, v := range want {
		if got := label(m, name); got != v {
			t.Errorf("label %s = %q, want %q", name, got, v)
		}
	}
}

// A stopped notification for a session the exporter never saw leaves an
// entry with no metadata to label metrics with.
func TestCollect_SessionWithoutMetadataSkipped(t *testing.T) {
	s, _ := newCollectingSessions()

	s.Update("unseen", stateStopped, nil, nil)

	for _, mf := range gather(t, s) {
		if mf.GetName() != "estimated_transmit_bytes_total" {
			t.Errorf("unexpected metric %s", mf.GetName())
		}
	}
}

// A refresh waiting on an unresponsive Plex must not hold up scrapes, which
// keep reporting the libraries from the last successful refresh.
func TestCollect_ServesLastLibrariesWhileRefreshWaitsOnPlex(t *testing.T) {
	requested := make(chan struct{}, 1)
	release := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requested <- struct{}{}:
		default:
		}
		<-release
	}))
	defer api.Close()
	defer close(release)

	client, err := NewClient(api.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	server := newTestServer()
	server.Client = client

	go server.Refresh() //nolint:errcheck // The refresh waits on the stub until the test ends; only scrapes are under test.
	<-requested

	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(server)

	type gatherResult struct {
		mfs []*dto.MetricFamily
		err error
	}
	gathered := make(chan gatherResult, 1)
	go func() {
		mfs, err := registry.Gather()
		gathered <- gatherResult{mfs, err}
	}()

	select {
	case result := <-gathered:
		if result.err != nil {
			t.Fatalf("gather: %v", result.err)
		}
		for _, mf := range result.mfs {
			if mf.GetName() == "library_duration_total" && len(mf.GetMetric()) == 1 {
				return
			}
		}
		t.Fatalf("library_duration_total missing for the last known library")
	case <-time.After(time.Second):
		t.Fatalf("collect blocked behind a refresh waiting on Plex")
	}
}
