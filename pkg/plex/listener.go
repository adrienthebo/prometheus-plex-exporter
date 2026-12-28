package plex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/jrudio/go-plex-client"
)

var (
	ErrAlreadyListening = errors.New("already listening")
)

type plexListener struct {
	server         *Server
	conn           *plex.Plex
	activeSessions *sessions
	log            log.Logger
}

// minRetryDelay and maxRetryDelay bound the wait between attempts to reach
// Plex: the first refresh at startup, and reconnecting the notification
// websocket. The wait doubles after each failed attempt and starts over once
// an attempt succeeds.
const (
	minRetryDelay = time.Second
	maxRetryDelay = 30 * time.Second
)

// Listen subscribes to Plex's notification websocket and updates session
// metrics from its events until ctx is done. When the websocket closes or
// can't connect, as when Plex restarts, Listen reconnects with backoff.
func (s *Server) Listen(ctx context.Context, log log.Logger) error {
	s.mtx.Lock()
	if s.listener != nil {
		s.mtx.Unlock()
		return ErrAlreadyListening
	}

	conn, err := plex.New(s.URL.String(), s.Token)
	if err != nil {
		s.mtx.Unlock()
		return fmt.Errorf("failed to connect to %s: %w", s.URL.String(), err)
	}

	s.listener = &plexListener{
		server:         s,
		conn:           conn,
		activeSessions: NewSessions(ctx, s, conn.GetSessions),
		log:            log,
	}

	s.mtx.Unlock()

	// forward context completion to jrudio/go-plex-client
	ctrlC := make(chan os.Signal, 1)
	go func() {
		<-ctx.Done()
		close(ctrlC)
	}()

	events := plex.NewNotificationEvents()
	events.OnPlaying(s.listener.onPlayingHandler)
	events.OnTranscodeUpdate(s.listener.onTranscodeUpdate)

	delay := minRetryDelay
	for {
		connected, err := s.listener.subscribe(events, ctrlC)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			delay = minRetryDelay
		}

		level.Warn(log).Log("msg", "plex websocket disconnected, reconnecting", "err", err, "delay", delay)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
		delay = min(2*delay, maxRetryDelay)
	}
}

// subscribe connects to Plex's notification websocket and blocks until the
// connection closes. It reports whether the connection was established, and
// the error that ended it.
func (l *plexListener) subscribe(events *plex.NotificationEvents, interrupt <-chan os.Signal) (bool, error) {
	// SubscribeToNotifications reports errors only through this callback,
	// and calls it once per subscription.
	closed := make(chan error, 1)
	l.conn.SubscribeToNotifications(events, interrupt, func(err error) { closed <- err })

	// A failed dial calls the callback before SubscribeToNotifications returns.
	select {
	case err := <-closed:
		return false, err
	default:
	}

	level.Info(l.log).Log("msg", "Successfully connected", "machineID", l.server.ID, "server", l.server.Name)

	return true, <-closed
}

func getSessionByID(sessions plex.CurrentSessions, sessionID string) *plex.Metadata {
	for _, session := range sessions.MediaContainer.Metadata {
		if sessionID == session.SessionKey {
			return &session
		}
	}
	return nil
}

func (l *plexListener) onPlayingHandler(c plex.NotificationContainer) {
	err := l.onPlaying(c)
	if err != nil {
		level.Error(l.log).Log("msg", "error handling OnPlaying event", "event", c, "err", err)
	}
}

func (l *plexListener) onPlaying(c plex.NotificationContainer) error {
	sessions, err := l.conn.GetSessions()
	if err != nil {
		return fmt.Errorf("error fetching sessions: %w", err)
	}

	liveSessionKeys := make(map[string]struct{}, len(sessions.MediaContainer.Metadata))
	for _, session := range sessions.MediaContainer.Metadata {
		liveSessionKeys[session.SessionKey] = struct{}{}
	}
	l.activeSessions.ReconcileActive(liveSessionKeys)

	for _, n := range c.PlaySessionStateNotification {
		if sessionState(n.State) == stateStopped {
			// When the session is stopped we can't look up the user info or media anymore.
			l.activeSessions.Update(n.SessionKey, sessionState(n.State), nil, nil)
			continue
		}

		session := getSessionByID(sessions, n.SessionKey)
		if session == nil {
			return fmt.Errorf("error getting session with key %s %+v", n.SessionKey, n)
		}

		metadata, err := l.conn.GetMetadata(n.RatingKey)
		if err != nil {
			return fmt.Errorf("error fetching metadata for key %s: %w", n.RatingKey, err)
		}

		level.Info(l.log).Log("msg", "Received PlaySessionStateNotification",
			"SessionKey", n.SessionKey,
			"userName", session.User.Title,
			"userID", session.User.ID,
			"state", n.State,
			"mediaTitle", metadata.MediaContainer.Metadata[0].Title,
			"mediaID", metadata.MediaContainer.Metadata[0].RatingKey,
			"timestamp", time.Duration(time.Millisecond)*time.Duration(n.ViewOffset))

		l.activeSessions.Update(n.SessionKey, sessionState(n.State), session, &metadata.MediaContainer.Metadata[0])
		l.activeSessions.UpdatePlayhead(n.SessionKey, time.Duration(n.ViewOffset)*time.Millisecond)
		l.activeSessions.LinkTranscode(n.SessionKey, n.TranscodeSession)
	}

	return nil
}

func (l *plexListener) onTranscodeUpdate(c plex.NotificationContainer) {
	for _, t := range c.TranscodeSession {
		l.activeSessions.UpdateTranscode(t)
	}
}
