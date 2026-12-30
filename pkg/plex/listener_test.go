package plex

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/gorilla/websocket"
	dto "github.com/prometheus/client_model/go"
)

const testToken = "test-token"

// Notification frames as Plex Media Server sends them on
// /:/websockets/notifications. Each wraps a NotificationContainer whose
// type names the array it carries.
//
// PlaySessionStateNotification fields follow the Plex Media Server OpenAPI
// spec. The spec's state enum lists playing, paused and stopped; Plex also
// sends buffering in practice, which Tautulli handles in its activity
// handler. The transcodeSession field holds the ID that transcode
// notifications use in their key, /transcode/sessions/<id>.
//
// The spec doesn't document transcodeSession.update; its TranscodeSession
// fields match the spec's TranscodeSession object, where speed 1.0 is real
// time.
const (
	bufferingFrame = `{"NotificationContainer":{"type":"playing","size":1,"PlaySessionStateNotification":[
		{"sessionKey":"12","clientIdentifier":"roku-1","guid":"","ratingKey":"5001","url":"","key":"/library/metadata/5001",
		 "viewOffset":120000,"playQueueItemID":42,"playQueueID":7,"state":"buffering","transcodeSession":"abc123"}]}}`

	playingFrame = `{"NotificationContainer":{"type":"playing","size":1,"PlaySessionStateNotification":[
		{"sessionKey":"12","clientIdentifier":"roku-1","guid":"","ratingKey":"5001","url":"","key":"/library/metadata/5001",
		 "viewOffset":125000,"playQueueItemID":42,"playQueueID":7,"state":"playing","transcodeSession":"abc123"}]}}`

	stoppedFrame = `{"NotificationContainer":{"type":"playing","size":1,"PlaySessionStateNotification":[
		{"sessionKey":"12","clientIdentifier":"roku-1","guid":"","ratingKey":"5001","url":"","key":"/library/metadata/5001",
		 "viewOffset":130000,"playQueueItemID":42,"playQueueID":7,"state":"stopped","transcodeSession":"abc123"}]}}`

	transcodeUpdateFrame = `{"NotificationContainer":{"type":"transcodeSession.update","size":1,"TranscodeSession":[
		{"key":"/transcode/sessions/abc123","throttled":false,"complete":false,"progress":12.5,"size":-22,"speed":3.2,"maxOffsetAvailable":150.5,
		 "error":false,"duration":2580000,"context":"streaming","sourceVideoCodec":"hevc","sourceAudioCodec":"eac3",
		 "videoDecision":"transcode","audioDecision":"transcode","protocol":"dash","container":"mp4","videoCodec":"h264",
		 "audioCodec":"aac","audioChannels":2,"transcodeHwRequested":true}]}}`

	transcodeThrottledFrame = `{"NotificationContainer":{"type":"transcodeSession.update","size":1,"TranscodeSession":[
		{"key":"/transcode/sessions/abc123","throttled":true,"complete":false,"progress":40,"speed":0,"maxOffsetAvailable":185,
		 "context":"streaming","videoDecision":"transcode","audioDecision":"transcode","protocol":"dash"}]}}`

	// An event the exporter doesn't subscribe to.
	activityFrame = `{"NotificationContainer":{"type":"activity","size":1,"ActivityNotification":[
		{"event":"updated","uuid":"b7a0","Activity":{"uuid":"b7a0","type":"library.update.section","cancellable":false,
		 "userID":1,"title":"Scanning TV Shows","subtitle":"","progress":50}}]}}`

	sessionsBody = `{"MediaContainer":{"size":1,"Metadata":[
		{"sessionKey":"12","ratingKey":"5001","key":"/library/metadata/5001","type":"episode",
		 "title":"Good News About Hell","parentTitle":"Season 1","grandparentTitle":"Severance","librarySectionID":"1",
		 "Media":[{"bitrate":4000,"videoResolution":"720","Part":[{"decision":"transcode"}]}],
		 "User":{"id":"1","title":"alice"},
		 "Player":{"device":"Roku Ultra","product":"Plex for Roku","state":"playing","local":false},
		 "Session":{"id":"a1b2","bandwidth":9500,"location":"wan"},
		 "TranscodeSession":{"key":"/transcode/sessions/abc123","throttled":false,"speed":3.2}}]}}`

	noSessionsBody = `{"MediaContainer":{"size":0}}`

	metadataBody = `{"MediaContainer":{"size":1,"Metadata":[
		{"ratingKey":"5001","key":"/library/metadata/5001","type":"episode","title":"Good News About Hell",
		 "parentTitle":"Season 1","grandparentTitle":"Severance","librarySectionID":1,
		 "Media":[{"bitrate":12000,"videoResolution":"1080"}]}]}}`
)

// fakePlex serves the parts of the Plex Media Server API the listener uses.
type fakePlex struct {
	t      *testing.T
	frames chan string
	conns  chan struct{}
	drop   chan struct{}

	rejected atomic.Int32

	mtx      sync.Mutex
	sessions string
}

func newFakePlexWith(t *testing.T, f *fakePlex) *httptest.Server {
	f.t = t
	f.frames = make(chan string)
	f.conns = make(chan struct{}, 1)
	f.drop = make(chan struct{})
	f.sessions = sessionsBody

	mux := http.NewServeMux()
	mux.HandleFunc("/:/websockets/notifications", f.notifications)
	mux.HandleFunc("/status/sessions", func(w http.ResponseWriter, r *http.Request) {
		f.mtx.Lock()
		defer f.mtx.Unlock()
		_, _ = w.Write([]byte(f.sessions))
	})
	mux.HandleFunc("/library/metadata/5001", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(metadataBody))
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakePlex) setSessions(body string) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.sessions = body
}

func (f *fakePlex) notifications(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Plex-Token") != testToken {
		f.rejected.Add(1)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		f.t.Errorf("upgrade: %v", err)
		return
	}
	defer c.Close()

	// The client pings with a text message every second. Reading also
	// answers its close frame when the listener shuts down.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	}()

	f.conns <- struct{}{}

	for {
		select {
		case frame := <-f.frames:
			if err := c.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
				f.t.Errorf("write: %v", err)
				return
			}
		case <-f.drop:
			msg := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")
			if err := c.WriteControl(websocket.CloseMessage, msg, time.Now().Add(time.Second)); err != nil {
				f.t.Errorf("write close: %v", err)
			}
			return
		case <-closed:
			return
		}
	}
}

// waitForConnection waits for the listener to open a websocket to f.
func waitForConnection(t *testing.T, f *fakePlex, listenErr <-chan error) {
	t.Helper()

	select {
	case <-f.conns:
	case err := <-listenErr:
		t.Fatalf("Listen returned before connecting: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("listener never connected")
	}
}

// stopListening cancels Listen and checks that it returns without an error.
func stopListening(t *testing.T, cancel context.CancelFunc, listenErr <-chan error) {
	t.Helper()

	cancel()
	select {
	case err := <-listenErr:
		if err != nil {
			t.Fatalf("Listen: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Listen didn't return after cancel")
	}
}

// eventually polls cond until it holds or a deadline passes.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestListen_NotificationsDriveSessionMetrics(t *testing.T) {
	f := &fakePlex{}
	srv := newFakePlexWith(t, f)

	serverURL, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	server := newTestServer()
	server.URL = serverURL
	server.Token = testToken

	ctx, cancel := context.WithCancel(context.Background())
	listenErr := make(chan error, 1)
	go func() {
		listenErr <- server.Listen(ctx, log.NewNopLogger())
	}()

	waitForConnection(t, f, listenErr)

	// Listen sets server.listener under the lock before dialing; taking
	// the lock orders that write before Collect reads it.
	server.mtx.Lock()
	server.mtx.Unlock() //nolint:staticcheck // SA2001: the empty critical section is the ordering described above.

	sample := func(name string) *dto.Metric {
		return find(gather(t, server), name, testSessionKey)
	}
	waitFor := func(name string, want float64) {
		t.Helper()
		eventually(t, name, func() bool {
			m := sample(name)
			return m != nil && value(m) == want
		})
	}
	send := func(frame string) {
		t.Helper()
		select {
		case f.frames <- frame:
		case <-time.After(5 * time.Second):
			t.Fatal("websocket handler stopped accepting frames")
		}
	}

	send(bufferingFrame)
	waitFor("buffer_events_total", 1)
	if m := sample("plays_total"); m != nil {
		t.Fatalf("plays_total before playback started: %v", m)
	}

	send(transcodeUpdateFrame)
	waitFor("transcode_speed", 3.2)
	waitFor("transcode_throttled", 0)
	waitFor("transcode_lead_seconds", 30.5)

	send(activityFrame)
	send(playingFrame)
	waitFor("plays_total", 1)
	waitFor("buffer_events_total", 1)
	waitFor("transcode_lead_seconds", 25.5)

	m := sample("session_bandwidth_kbps")
	if m == nil || value(m) != 9500 {
		t.Fatalf("session_bandwidth_kbps = %v, want 9500", m)
	}
	if got := label(m, "location"); got != "wan" {
		t.Fatalf("location = %q, want wan", got)
	}
	if got := label(m, "stream_file_resolution"); got != "1080" {
		t.Fatalf("stream_file_resolution = %q, want 1080 from library metadata", got)
	}

	send(transcodeThrottledFrame)
	waitFor("transcode_throttled", 1)
	waitFor("transcode_speed", 0)

	send(bufferingFrame)
	waitFor("buffer_events_total", 2)
	waitFor("transcode_lead_seconds", 65)

	f.setSessions(noSessionsBody)
	send(stoppedFrame)
	eventually(t, "gauges to drop after stop", func() bool {
		return sample("session_bandwidth_kbps") == nil && sample("transcode_speed") == nil &&
			sample("transcode_lead_seconds") == nil
	})
	waitFor("buffer_events_total", 2)
	waitFor("plays_total", 1)

	stopListening(t, cancel, listenErr)
}

// Plex closes the notification websocket when it restarts. The listener
// reconnects instead of returning.
func TestListen_ReconnectsAfterPlexClosesWebsocket(t *testing.T) {
	f := &fakePlex{}
	srv := newFakePlexWith(t, f)

	serverURL, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	server := newTestServer()
	server.URL = serverURL
	server.Token = testToken

	ctx, cancel := context.WithCancel(context.Background())
	listenErr := make(chan error, 1)
	go func() {
		listenErr <- server.Listen(ctx, log.NewNopLogger())
	}()

	waitForConnection(t, f, listenErr)
	f.drop <- struct{}{}
	waitForConnection(t, f, listenErr)

	stopListening(t, cancel, listenErr)
}

// Plex, or a proxy in front of it, can reject the websocket handshake while
// Plex restarts. The listener keeps retrying instead of returning.
func TestListen_RetriesRejectedHandshake(t *testing.T) {
	f := &fakePlex{}
	srv := newFakePlexWith(t, f)

	serverURL, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	server := newTestServer()
	server.URL = serverURL
	server.Token = "wrong"

	ctx, cancel := context.WithCancel(context.Background())
	listenErr := make(chan error, 1)
	go func() {
		listenErr <- server.Listen(ctx, log.NewNopLogger())
	}()

	eventually(t, "a second handshake attempt", func() bool {
		return f.rejected.Load() >= 2
	})

	stopListening(t, cancel, listenErr)
}
