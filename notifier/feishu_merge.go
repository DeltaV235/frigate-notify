package notifier

import (
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
)

const (
	// How often a merge session re-checks whether it can send yet. Ending the wait
	// promptly matters more than the cost of the check, since it is a mutex & a clock read.
	feishuMergePollInterval = 250 * time.Millisecond

	// A review which has not ended within this long is dropped from the registry, so a
	// lost `end` message cannot make every later review on the same area wait for it.
	feishuMergeRecordTTL = 5 * time.Minute

	// Upper bound on remembered reviews, so a flood of alerts cannot grow the registry
	// without limit. Entries held by an open session are never evicted.
	feishuMergeRegistryMax = 500
)

// feishuMergeJoin reports what happened when a finished review was offered to a session
type feishuMergeJoin int

const (
	// feishuMergeJoined means the session was still waiting and took the review
	feishuMergeJoined feishuMergeJoin = iota
	// feishuMergeAlreadySent means the session had already sent this review
	feishuMergeAlreadySent
	// feishuMergeMissedBoat means the session moved on without it, so it sends alone
	feishuMergeMissedBoat
)

// feishuReviewRecord remembers a review which produced a Feishu alert, so a review from
// another camera covering the same area can be recognised as part of the same event.
type feishuReviewRecord struct {
	camera   string
	zones    []string
	start    float64
	end      float64 // Zero while the review is still in progress
	lastSeen time.Time
}

var (
	// feishuMergeMu guards the review registry and the session index. It is never held
	// while sending or while reading from Frigate - see feishuMergeStart.
	feishuMergeMu  sync.Mutex
	feishuRecords  = map[string]*feishuReviewRecord{}
	feishuSessions = map[string]*feishuMergeSession{}
)

// feishuTrackReview records a review which a profile has just been alerted for.
// This runs on the MQTT callback thread, so it must not do any I/O - zone names are
// only resolved later, when a review ends and merging is actually considered.
func feishuTrackReview(review models.Review) {
	if review.ID == "" || review.Camera == "" {
		return
	}
	feishuMergeMu.Lock()
	defer feishuMergeMu.Unlock()
	feishuMergeGC()
	feishuRecords[review.ID] = &feishuReviewRecord{
		camera:   review.Camera,
		zones:    slices.Clone(review.Data.Zones),
		start:    review.StartTime,
		end:      review.EndTime,
		lastSeen: time.Now(),
	}
}

// feishuReleaseReview forgets a review which has been sent, so it cannot be matched again
func feishuReleaseReview(reviewID string) {
	if reviewID == "" {
		return
	}
	feishuMergeMu.Lock()
	defer feishuMergeMu.Unlock()
	delete(feishuRecords, reviewID)
	delete(feishuSessions, reviewID)
}

// feishuMergeGC drops records which are too old to be part of a current event, then
// trims the registry down to its size limit. Callers must hold feishuMergeMu.
func feishuMergeGC() {
	cutoff := time.Now().Add(-feishuMergeRecordTTL)
	for id, record := range feishuRecords {
		if _, busy := feishuSessions[id]; busy {
			continue
		}
		if record.lastSeen.Before(cutoff) {
			delete(feishuRecords, id)
		}
	}

	excess := len(feishuRecords) - feishuMergeRegistryMax
	if excess <= 0 {
		return
	}
	candidates := make([]string, 0, len(feishuRecords))
	for id := range feishuRecords {
		if _, busy := feishuSessions[id]; busy {
			continue
		}
		candidates = append(candidates, id)
	}
	slices.SortFunc(candidates, func(a, b string) int {
		return feishuRecords[a].lastSeen.Compare(feishuRecords[b].lastSeen)
	})
	for _, id := range candidates[:min(excess, len(candidates))] {
		delete(feishuRecords, id)
	}
}

// feishuMergeReset clears the registry & any sessions, so a rebuilt cache starts clean
func feishuMergeReset() {
	feishuMergeMu.Lock()
	defer feishuMergeMu.Unlock()
	feishuRecords = map[string]*feishuReviewRecord{}
	feishuSessions = map[string]*feishuMergeSession{}
}

// feishuMergeWindow returns the longest wait any profile which was alerted for this
// review asked for. Zero means merging is disabled.
func feishuMergeWindow(reviewID string) time.Duration {
	state := feishuGetState(reviewID)
	if state == nil {
		return 0
	}
	profiles := config.ConfigData.Alerts.Feishu
	window := 0
	for _, target := range state.Alerted() {
		id := target.profileID
		if id < 0 || id >= len(profiles) {
			continue
		}
		if profiles[id].MergeWindow > window {
			window = profiles[id].MergeWindow
		}
	}
	return time.Duration(window) * time.Second
}

// feishuMergeAlive reports whether a review still has notifications to deliver. A review
// whose state has been dropped can no longer contribute media to a merged message.
func feishuMergeAlive(reviewID string) bool {
	state := feishuGetState(reviewID)
	if state == nil {
		return false
	}
	return state.Pending() > 0 || len(state.Alerted()) > 0
}

// feishuMergeSession collects the reviews which will be sent as one notification.
//
// The member set is frozen when the session is created - only the reviews known at that
// moment can join, and the deadline is never extended for a late arrival. Both keep the
// "wait at most merge_window" promise, and keep the send from racing a changing member set.
type feishuMergeSession struct {
	anchor string

	member   map[string]bool // Reviews expected to join, fixed at creation
	ended    map[string]models.Review
	sent     map[string]bool
	deadline time.Time

	mu     sync.Mutex
	closed bool
	wake   chan struct{}
}

// feishuMergeReviewEnd routes a finished review into a merge session, or starts one
// around it when no other camera has claimed it. Both are decided here so that a review
// can never end up in two sessions, which would send its media twice.
//
// created reports whether this call started the session, which the caller must give a
// driver to. A nil session means the review should be sent on its own.
func feishuMergeReviewEnd(review models.Review, window time.Duration) (session *feishuMergeSession, created bool) {
	feishuMergeMu.Lock()
	// A review which ended first may already be waiting for this one
	if waiting, ok := feishuSessions[review.ID]; ok && waiting != nil {
		join := waiting.offer(review)
		if join != feishuMergeMissedBoat {
			// Either the session's driver is sending it, or it already did
			feishuMergeMu.Unlock()
			return waiting, false
		}
		// The session sent without this review, so it has to send on its own. Leaving the
		// session reference in place would drop the notification entirely.
		delete(feishuSessions, review.ID)
	}
	feishuMergeMu.Unlock()

	if window <= 0 {
		return nil, false
	}

	// Zone names can need a request to Frigate, so they are resolved outside the lock -
	// a session waiting on one must never block other reviews from being matched
	keys := feishuZoneKeys(review.Camera, review.Data.Zones)

	feishuMergeMu.Lock()
	defer feishuMergeMu.Unlock()
	// The review may have been claimed while the zone names were resolved
	if waiting, ok := feishuSessions[review.ID]; ok && waiting != nil {
		if waiting.offer(review) != feishuMergeMissedBoat {
			return waiting, false
		}
		delete(feishuSessions, review.ID)
	}
	session = feishuMergeStart(review, keys, window)
	return session, session != nil
}

// feishuMergeStart freezes a session around the review which ended first, returning nil
// when no other camera covers the same area. Callers must hold feishuMergeMu.
func feishuMergeStart(review models.Review, keys []string, window time.Duration) *feishuMergeSession {
	feishuMergeGC()

	session := &feishuMergeSession{
		anchor:   review.ID,
		member:   map[string]bool{review.ID: true},
		ended:    map[string]models.Review{review.ID: review},
		sent:     map[string]bool{},
		deadline: time.Now().Add(window),
		wake:     make(chan struct{}, 1),
	}

	for id := range feishuRecords {
		if id == review.ID {
			continue
		}
		// Read the record before deciding, so a review with no window at all is skipped
		record := feishuRecords[id]
		if record.camera == review.Camera || record.camera == "" {
			continue
		}
		if _, busy := feishuSessions[id]; busy {
			continue
		}
		// An unfinished review counts as still running, so only its start matters
		if record.start >= review.EndTime {
			continue
		}
		if !feishuMergeSharesZone(feishuZoneKeysCached(record.camera, record.zones), keys) {
			continue
		}
		if !feishuMergeAlive(id) {
			continue
		}
		session.member[id] = true
	}

	if len(session.member) == 1 {
		// Nothing to merge with - let the caller send this review on its own
		return nil
	}

	// The anchor is never pulled into a later session, and neither are the members
	delete(feishuRecords, review.ID)
	for id := range session.member {
		feishuSessions[id] = session
	}
	log.Debug().
		Str("review_id", review.ID).
		Str("camera", review.Camera).
		Int("members", len(session.member)).
		Msg("Merging reviews covering the same area")
	return session
}

// offer adds an ended review to the session, or reports why it cannot join
func (s *feishuMergeSession) offer(review models.Review) feishuMergeJoin {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent[review.ID] {
		return feishuMergeAlreadySent
	}
	if s.closed || !s.member[review.ID] {
		return feishuMergeMissedBoat
	}
	s.ended[review.ID] = review
	s.signal()
	return feishuMergeJoined
}

// signal wakes the driver without ever blocking the caller
func (s *feishuMergeSession) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// run waits for the session's members to end, then sends everything as one notification.
// It must be started through feishuDispatch, which tracks it for shutdown.
func (s *feishuMergeSession) run() {
	for {
		s.mu.Lock()
		complete := len(s.ended) >= len(s.member)
		s.mu.Unlock()

		if complete || feishuShuttingDown() || time.Now().After(s.deadline) {
			break
		}
		select {
		case <-s.wake:
		case <-time.After(feishuMergePollInterval):
		}
	}

	reviews, sent := s.close()
	if len(reviews) < len(s.member) {
		log.Debug().
			Str("anchor", s.anchor).
			Int("ended", len(reviews)).
			Int("expected", len(s.member)).
			Msg("Merge window expired before every review ended")
	}
	feishuMergeFinish(s, sent)
	feishuSendReviews(reviews)
}

// close seals the session and reports which reviews made it in
func (s *feishuMergeSession) close() ([]models.Review, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true

	reviews := s.collectLocked()
	sent := make([]string, 0, len(reviews))
	for _, review := range reviews {
		s.sent[review.ID] = true
		sent = append(sent, review.ID)
	}
	return reviews, sent
}

// abandon seals a session which never got a driver, so its members are not left waiting
func (s *feishuMergeSession) abandon() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	feishuMergeFinish(s, []string{s.anchor})
}

// collectLocked returns the reviews collected so far, the one which ended first leading.
// Callers must hold s.mu.
func (s *feishuMergeSession) collectLocked() []models.Review {
	reviews := make([]models.Review, 0, len(s.ended))
	if review, ok := s.ended[s.anchor]; ok {
		reviews = append(reviews, review)
	}
	rest := make([]models.Review, 0, len(s.ended))
	for id, review := range s.ended {
		if id != s.anchor {
			rest = append(rest, review)
		}
	}
	slices.SortFunc(rest, func(a, b models.Review) int {
		return compareFloat(a.EndTime, b.EndTime)
	})
	return append(reviews, rest...)
}

// feishuMergeFinish releases a session's bookkeeping, so its members can take part in a
// later session. Reviews which were actually sent are forgotten entirely.
func feishuMergeFinish(session *feishuMergeSession, sent []string) {
	feishuMergeMu.Lock()
	defer feishuMergeMu.Unlock()
	for id := range session.member {
		if feishuSessions[id] == session {
			delete(feishuSessions, id)
		}
	}
	for _, id := range sent {
		delete(feishuRecords, id)
	}
}

// feishuMergeSharesZone reports whether a review's zone keys overlap with another's
func feishuMergeSharesZone(zones []string, keys []string) bool {
	for _, zone := range zones {
		if slices.Contains(keys, zone) {
			return true
		}
	}
	return false
}

// compareFloat orders two timestamps for slices.SortFunc
func compareFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
