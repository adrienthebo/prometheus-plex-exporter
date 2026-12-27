package plex

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jrudio/go-plex-client"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/grafana/plexporter/pkg/metrics"
)

type sessionState string

const (
	statePlaying   sessionState = "playing"
	stateStopped   sessionState = "stopped"
	statePaused    sessionState = "paused"
	stateBuffering sessionState = "buffering"

	mediaTypeEpisode = "episode"

	// How long metrics for sessions are kept after the last update.
	// This is used to prune prometheus metrics and keep cardinality
	// down.
	sessionTimeout = time.Minute

	// Transcode session notifications identify a transcode by this path
	// followed by the ID that playing notifications carry.
	transcodeKeyPrefix = "/transcode/sessions/"
)

type session struct {
	session        plex.Metadata
	media          plex.Metadata
	state          sessionState
	lastUpdate     time.Time
	playStarted    time.Time
	prevPlayedTime time.Duration

	bufferStarted    time.Time
	prevBufferedTime time.Duration
	bufferEvents     int

	// playhead is the position in the media the player last reported.
	playhead time.Duration

	transcodeKey string
}

type sessions struct {
	mtx                            sync.Mutex
	sessions                       map[string]session
	transcodes                     map[string]plex.TranscodeSession
	server                         *Server
	totalEstimatedTransmittedKBits float64
	now                            func() time.Time
}

func NewSessions(ctx context.Context, server *Server, pollSessions func() (plex.CurrentSessions, error)) *sessions {
	s := &sessions{
		sessions:   map[string]session{},
		transcodes: map[string]plex.TranscodeSession{},
		server:     server,
		now:        time.Now,
	}

	ticker := time.NewTicker(time.Minute)
	go func() {
		for {
			select {
			case <-ticker.C:
				s.pruneOldSessions()
				s.reconcileFromLive(pollSessions)
			case <-ctx.Done():
				ticker.Stop()
				return
			}
		}
	}()

	return s
}

func (s *sessions) reconcileFromLive(pollSessions func() (plex.CurrentSessions, error)) {
	if pollSessions == nil {
		return
	}

	live, err := pollSessions()
	if err != nil {
		return
	}

	liveSessionKeys := make(map[string]struct{}, len(live.MediaContainer.Metadata))
	for _, session := range live.MediaContainer.Metadata {
		liveSessionKeys[session.SessionKey] = struct{}{}
	}

	s.ReconcileActive(liveSessionKeys)
}

func (s *sessions) pruneOldSessions() {
	s.mtx.Lock()
	defer s.mtx.Unlock()

	now := s.now()
	for k, v := range s.sessions {
		if v.state == stateStopped && now.Sub(v.lastUpdate) > sessionTimeout {
			delete(s.sessions, k)
		}
	}

	linked := map[string]struct{}{}
	for _, v := range s.sessions {
		linked[v.transcodeKey] = struct{}{}
	}
	for k := range s.transcodes {
		if _, ok := linked[k]; !ok {
			delete(s.transcodes, k)
		}
	}
}

func (s *sessions) ReconcileActive(liveSessionKeys map[string]struct{}) {
	s.mtx.Lock()
	defer s.mtx.Unlock()

	for id, ss := range s.sessions {
		if ss.state == stateStopped {
			continue
		}
		if _, ok := liveSessionKeys[id]; ok {
			continue
		}

		s.transition(&ss, stateStopped)
		s.sessions[id] = ss
	}
}

func (s *sessions) Update(sessionID string, newState sessionState, newSession *plex.Metadata, media *plex.Metadata) {
	s.mtx.Lock()
	defer s.mtx.Unlock()

	ss := s.sessions[sessionID]

	if newSession != nil {
		ss.session = *newSession
	}

	if media != nil {
		ss.media = *media
	}

	s.transition(&ss, newState)
	s.sessions[sessionID] = ss
}

// transition moves a session to newState, accumulating the time it spent
// playing or buffering in the state it leaves.
func (s *sessions) transition(ss *session, newState sessionState) {
	now := s.now()

	if ss.state == statePlaying && newState != statePlaying {
		// If the session was playing but now is not, then flatten
		// the play time into the total.
		ss.prevPlayedTime += now.Sub(ss.playStarted)
		s.totalEstimatedTransmittedKBits += now.Sub(ss.playStarted).Seconds() * float64(ss.session.Media[0].Bitrate)
	}

	if ss.state != statePlaying && newState == statePlaying {
		// Started playing
		ss.playStarted = now
	}

	if ss.state == stateBuffering && newState != stateBuffering {
		ss.prevBufferedTime += now.Sub(ss.bufferStarted)
	}

	if ss.state != stateBuffering && newState == stateBuffering {
		ss.bufferStarted = now
		ss.bufferEvents++
	}

	ss.state = newState
	ss.lastUpdate = now
}

// LinkTranscode records which transcode serves a session. transcodeID is
// the transcodeSession field of a playing notification; it is empty when
// the session isn't transcoding.
func (s *sessions) LinkTranscode(sessionID, transcodeID string) {
	s.mtx.Lock()
	defer s.mtx.Unlock()

	ss, ok := s.sessions[sessionID]
	if !ok {
		return
	}

	ss.transcodeKey = ""
	if transcodeID != "" {
		ss.transcodeKey = transcodeKeyPrefix + strings.TrimPrefix(transcodeID, transcodeKeyPrefix)
	}
	s.sessions[sessionID] = ss
}

// UpdatePlayhead records the position in the media that the player
// reported in a playing notification.
func (s *sessions) UpdatePlayhead(sessionID string, position time.Duration) {
	s.mtx.Lock()
	defer s.mtx.Unlock()

	ss, ok := s.sessions[sessionID]
	if !ok {
		return
	}

	ss.playhead = position
	s.sessions[sessionID] = ss
}

// UpdateTranscode stores the latest state of a transcode from a
// transcodeSession.update notification.
func (s *sessions) UpdateTranscode(t plex.TranscodeSession) {
	s.mtx.Lock()
	defer s.mtx.Unlock()

	s.transcodes[t.Key] = t
}

func (s *sessions) extrapolatedTransmittedBytes() float64 {

	total := s.totalEstimatedTransmittedKBits

	now := s.now()
	for _, ss := range s.sessions {
		if ss.state == statePlaying {
			total += now.Sub(ss.playStarted).Seconds() * float64(ss.session.Media[0].Bitrate)
		}
	}

	return total * 128.0 // Kbits -> Bytes, 1024 / 8
}

func (s *sessions) Describe(ch chan<- *prometheus.Desc) {
	ch <- metrics.MetricPlayCountDesc
	ch <- metrics.MetricPlaySecondsTotalDesc

	ch <- metrics.MetricBufferEventsTotalDesc
	ch <- metrics.MetricBufferingSecondsTotalDesc
	ch <- metrics.MetricSessionBandwidthDesc
	ch <- metrics.MetricTranscodeSpeedDesc
	ch <- metrics.MetricTranscodeThrottledDesc
	ch <- metrics.MetricTranscodeLeadDesc

	ch <- metrics.MetricEstimatedTransmittedBytesTotal
}

func (s *sessions) Collect(ch chan<- prometheus.Metric) {
	s.mtx.Lock()
	defer s.mtx.Unlock()

	now := s.now()
	for id, session := range s.sessions {
		// A stop notification for a session we never saw carries no
		// metadata to label it with.
		if !session.hasMetadata() {
			continue
		}

		library := s.server.Library(session.media.LibrarySectionID.String())
		if library == nil {
			continue
		}

		labelValues := session.labelValues(s.server, library, id)

		if !session.playStarted.IsZero() {
			totalPlayTime := session.prevPlayedTime
			if session.state == statePlaying {
				totalPlayTime += now.Sub(session.playStarted)
			}

			ch <- prometheus.MustNewConstMetric(metrics.MetricPlayCountDesc, prometheus.CounterValue, 1.0, labelValues...)
			ch <- prometheus.MustNewConstMetric(metrics.MetricPlaySecondsTotalDesc, prometheus.CounterValue, totalPlayTime.Seconds(), labelValues...)
		}

		totalBufferedTime := session.prevBufferedTime
		if session.state == stateBuffering {
			totalBufferedTime += now.Sub(session.bufferStarted)
		}

		ch <- prometheus.MustNewConstMetric(metrics.MetricBufferEventsTotalDesc, prometheus.CounterValue, float64(session.bufferEvents), labelValues...)
		ch <- prometheus.MustNewConstMetric(metrics.MetricBufferingSecondsTotalDesc, prometheus.CounterValue, totalBufferedTime.Seconds(), labelValues...)

		if session.state == stateStopped {
			continue
		}

		ch <- prometheus.MustNewConstMetric(metrics.MetricSessionBandwidthDesc, prometheus.GaugeValue, float64(session.session.Session.Bandwidth), labelValues...)

		if transcode, ok := s.transcodes[session.transcodeKey]; ok {
			throttled := 0.0
			if transcode.Throttled {
				throttled = 1.0
			}

			ch <- prometheus.MustNewConstMetric(metrics.MetricTranscodeSpeedDesc, prometheus.GaugeValue, transcode.Speed, labelValues...)
			ch <- prometheus.MustNewConstMetric(metrics.MetricTranscodeThrottledDesc, prometheus.GaugeValue, throttled, labelValues...)

			// maxOffsetAvailable is the end, in seconds of media, of
			// what the transcode has produced so far.
			lead := transcode.MaxOffsetAvailable - session.playhead.Seconds()
			ch <- prometheus.MustNewConstMetric(metrics.MetricTranscodeLeadDesc, prometheus.GaugeValue, lead, labelValues...)
		}
	}

	ch <- prometheus.MustNewConstMetric(metrics.MetricEstimatedTransmittedBytesTotal, prometheus.CounterValue, s.extrapolatedTransmittedBytes(), "plex", s.server.Name,
		s.server.ID)
}

func (ss session) hasMetadata() bool {
	return len(ss.session.Media) > 0 && len(ss.session.Media[0].Part) > 0 && len(ss.media.Media) > 0
}

// labelValues returns the session's values for metrics.PlayLabels, in order.
func (ss session) labelValues(server *Server, library *Library, id string) []string {
	title, season, episode := labels(ss.media)

	return []string{
		"plex",
		server.Name,
		server.ID,
		library.Type,
		library.Name,
		library.ID,
		ss.media.Type,
		title,
		season,
		episode,
		ss.session.Media[0].Part[0].Decision, // stream type
		ss.session.Media[0].VideoResolution,  // stream res
		ss.media.Media[0].VideoResolution,    // file res
		strconv.Itoa(ss.session.Media[0].Bitrate), // bitrate
		ss.session.Player.Device,                  // device
		ss.session.Player.Product,                 // device type
		ss.session.Session.Location,               // lan or wan
		ss.session.User.Title,
		id,
	}
}

func labels(m plex.Metadata) (title, season, episodeTitle string) {
	if m.Type == mediaTypeEpisode {
		return m.GrandparentTitle, m.ParentTitle, m.Title
	}
	return m.Title, "", ""
}
