package notifier

import (
	"slices"
	"sync"
	"time"

	"github.com/maypok86/otter"
	"github.com/rs/zerolog/log"

	"github.com/0x2142/frigate-notify/models"
)

// feishuTarget identifies the chat an alert was sent to.
// The chat ID is recorded alongside the profile index because a config reload can
// reorder or replace profiles, and review media must never be sent to a chat the
// initial alert did not go to.
type feishuTarget struct {
	profileID int
	chatID    string
}

// feishuStageOneMember describes one camera in the initial alert card.
type feishuStageOneMember struct {
	ReviewID   string
	Camera     string
	CameraName string
	Labels     string
	Zones      string
	Time       string
	ImageKey   string
	StartTime  float64
}

// feishuStageOne remembers the initial card and its combined content, so a later
// review-end notification can edit that card instead of sending another one.
type feishuStageOne struct {
	MessageID string
	ChatID    string
	Title     string
	Text      string
	Images    []string
	Members   []feishuStageOneMember
	// SentAt is when the card was first posted. Merging keeps editing the card which
	// was sent first, so it must not move when the card is edited later.
	SentAt    time.Time
	UpdatedAt time.Time
}

func cloneStageOne(info feishuStageOne) feishuStageOne {
	info.Images = slices.Clone(info.Images)
	info.Members = slices.Clone(info.Members)
	return info
}

// feishuReviewState tracks notification progress for a single review item
// across every configured Feishu profile
type feishuReviewState struct {
	mu       sync.Mutex
	pending  []feishuTarget
	alerted  []feishuTarget
	skipped  []feishuTarget
	stageOne map[int]feishuStageOne
}

// feishuDescription holds a GenAI generated review description
// Frigate publishes these on the `reviews` MQTT topic once a review has ended
type feishuDescription struct {
	Title         string
	Summary       string
	Scene         string
	Confidence    float64
	ThreatLevel   int
	OtherConcerns []string
}

// Empty reports whether no description details were collected
func (d feishuDescription) Empty() bool {
	return d.Title == "" && d.Summary == "" && d.Scene == ""
}

// feishuDescriptionFromReview extracts a GenAI description from a review item
func feishuDescriptionFromReview(review models.Review) feishuDescription {
	return feishuDescription{
		Title:         review.Data.Metadata.Title,
		Summary:       review.Data.Metadata.ShortSummary,
		Scene:         review.Data.Metadata.Scene,
		Confidence:    review.Data.Metadata.Confidence,
		ThreatLevel:   review.Data.Metadata.PotentialThreatLevel,
		OtherConcerns: slices.Clone(review.Data.Metadata.OtherConcerns),
	}
}

const (
	feishuReviewCacheSize = 200
	feishuReviewCacheTTL  = 2 * time.Hour
	feishuDescCacheSize   = 200
	feishuDescCacheTTL    = 10 * time.Minute
)

var (
	feishuReviewCache otter.Cache[string, *feishuReviewState]
	feishuDescCache   otter.Cache[string, feishuDescription]

	// Arrival order of GenAI descriptions. A merged review may receive several
	// descriptions, and the notification uses the one which arrived first.
	feishuDescOrderMu sync.Mutex
	feishuDescOrder   map[string]time.Time

	// Guards both the cache lifetime & their construction. Every cache operation holds
	// a read lock for its duration and teardown takes the write lock, because otter
	// documents that calling into a closed cache is undefined. Notifications can still
	// be in flight when the app shuts down, and waiting for them can time out.
	feishuCacheMu     sync.RWMutex
	feishuCacheReady  bool
	feishuCacheClosed bool

	// Guards the read-then-insert of review state, see feishuGetOrCreateState
	feishuStateMu sync.Mutex

	// Tracks in-flight Feishu notifications so shutdown can let them finish
	feishuSendWG sync.WaitGroup

	// Stops new notifications being dispatched once shutdown has begun. Without it,
	// Add could race Wait - MQTT is still connected while shutdown waits for the
	// in-flight notifications, since its disconnect runs later in the defer chain.
	feishuSendMu     sync.RWMutex
	feishuSendClosed bool
)

// feishuDispatch runs a Feishu notification in the background, tracking it so that
// shutdown can wait for it. Returns false once shutdown has begun.
// Add/Done are owned here rather than by the notification itself, so that the two
// can never be split across a shutdown boundary.
func feishuDispatch(notify func()) bool {
	feishuSendMu.RLock()
	defer feishuSendMu.RUnlock()
	if feishuSendClosed {
		return false
	}
	feishuSendWG.Add(1)
	go func() {
		defer feishuSendWG.Done()
		notify()
	}()
	return true
}

// feishuShuttingDown reports whether shutdown has begun, so that long waits
// in a merge session can end early instead of holding the process open.
func feishuShuttingDown() bool {
	feishuSendMu.RLock()
	defer feishuSendMu.RUnlock()
	return feishuSendClosed
}

// feishuCacheUsable reports whether the Feishu caches may be used.
// Callers must hold feishuCacheMu.
func feishuCacheUsable() bool {
	return feishuCacheReady && !feishuCacheClosed
}

// InitFeishuCache sets up the in-memory caches backing Feishu review notifications.
// Calling it again after a teardown rebuilds them.
func InitFeishuCache() {
	// Reset before taking the cache lock, keeping the two locks unnested
	feishuSendMu.Lock()
	feishuSendClosed = false
	feishuSendMu.Unlock()

	// Sessions from a previous run can never be completed, so start over
	feishuMergeReset()

	feishuCacheMu.Lock()
	defer feishuCacheMu.Unlock()
	if feishuCacheUsable() {
		return
	}

	log.Debug().Msg("Setting up Feishu review caches...")
	reviewCache, err := otter.MustBuilder[string, *feishuReviewState](feishuReviewCacheSize).
		WithTTL(feishuReviewCacheTTL).
		Build()
	if err != nil {
		log.Warn().Err(err).Msg("Error setting up Feishu review cache")
		return
	}
	descCache, err := otter.MustBuilder[string, feishuDescription](feishuDescCacheSize).
		WithTTL(feishuDescCacheTTL).
		Build()
	if err != nil {
		log.Warn().Err(err).Msg("Error setting up Feishu description cache")
		return
	}

	feishuReviewCache = reviewCache
	feishuDescCache = descCache
	feishuDescOrderMu.Lock()
	feishuDescOrder = make(map[string]time.Time)
	feishuDescOrderMu.Unlock()
	feishuCacheReady = true
	feishuCacheClosed = false
	log.Debug().Msg("Feishu review caches ready")
}

// CloseFeishuCache waits for in-flight notifications to finish, then tears down the caches
func CloseFeishuCache() {
	log.Debug().Msg("Feishu cache tear down")

	// Refuse new notifications before waiting on the in-flight ones
	feishuSendMu.Lock()
	feishuSendClosed = true
	feishuSendMu.Unlock()

	done := make(chan struct{})
	go func() {
		feishuSendWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		log.Warn().Msg("Timed out waiting for in-flight Feishu notifications")
	}

	// Sessions cannot outlive the caches their reviews are tracked in
	feishuMergeReset()

	feishuCacheMu.Lock()
	defer feishuCacheMu.Unlock()
	if !feishuCacheReady || feishuCacheClosed {
		return
	}
	// Mark closed before tearing down, so any still running notification stops
	// touching the caches instead of racing the close
	feishuCacheClosed = true
	feishuReviewCache.Close()
	feishuDescCache.Close()
	feishuDescOrderMu.Lock()
	feishuDescOrder = nil
	feishuDescOrderMu.Unlock()
}

// feishuGetOrCreateState fetches the notification state for a review, creating it if needed.
// The lookup & insert must be atomic - two concurrent alerts for the same review would
// otherwise each create their own state object, and both would believe they claimed it.
func feishuGetOrCreateState(reviewID string) *feishuReviewState {
	feishuCacheMu.RLock()
	defer feishuCacheMu.RUnlock()
	if !feishuCacheUsable() {
		return nil
	}
	feishuStateMu.Lock()
	defer feishuStateMu.Unlock()
	if state, ok := feishuReviewCache.Get(reviewID); ok {
		return state
	}
	state := &feishuReviewState{}
	feishuReviewCache.Set(reviewID, state)
	return state
}

// feishuGetState fetches the notification state for a review, if it exists
func feishuGetState(reviewID string) *feishuReviewState {
	if reviewID == "" {
		return nil
	}
	feishuCacheMu.RLock()
	defer feishuCacheMu.RUnlock()
	if !feishuCacheUsable() {
		return nil
	}
	state, ok := feishuReviewCache.Get(reviewID)
	if !ok {
		return nil
	}
	return state
}

// feishuDeleteState removes the notification state for a review
func feishuDeleteState(reviewID string) {
	feishuCacheMu.RLock()
	defer feishuCacheMu.RUnlock()
	if !feishuCacheUsable() {
		return
	}
	feishuReviewCache.Delete(reviewID)
}

// Claim marks a Feishu profile as in-flight for the given review.
// Returns false when this profile has already been notified or is currently
// being notified for this review, which is what keeps the MQTT `new` &
// `update` messages from producing duplicate notifications.
func (s *feishuReviewState) Claim(profileID int, chatID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if hasTarget(s.alerted, profileID) || hasTarget(s.pending, profileID) || hasTarget(s.skipped, profileID) {
		return false
	}
	s.pending = append(s.pending, feishuTarget{profileID: profileID, chatID: chatID})
	return true
}

// Complete marks an in-flight notification as successful
func (s *feishuReviewState) Complete(profileID int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	target, ok := takeTarget(&s.pending, profileID)
	s.pending = slices.DeleteFunc(s.pending, func(t feishuTarget) bool { return t.profileID == profileID })
	if ok && !hasTarget(s.alerted, profileID) {
		s.alerted = append(s.alerted, target)
	}
}

// Fail releases an in-flight notification so a later review update can retry it
func (s *feishuReviewState) Fail(profileID int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = slices.DeleteFunc(s.pending, func(t feishuTarget) bool { return t.profileID == profileID })
}

// Skip releases an in-flight notification which produced nothing to send.
// Retrying cannot help, so the profile is neither retried nor sent review media.
func (s *feishuReviewState) Skip(profileID int, chatID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = slices.DeleteFunc(s.pending, func(t feishuTarget) bool { return t.profileID == profileID })
	if !hasTarget(s.skipped, profileID) {
		s.skipped = append(s.skipped, feishuTarget{profileID: profileID, chatID: chatID})
	}
}

// Alerted returns the targets that received the initial notification
func (s *feishuReviewState) Alerted() []feishuTarget {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.alerted)
}

// SetStageOne records the initial card for a profile. It is copied because the
// merged card can be shared by several review states.
func (s *feishuReviewState) SetStageOne(profileID int, info feishuStageOne) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stageOne == nil {
		s.stageOne = make(map[int]feishuStageOne)
	}
	s.stageOne[profileID] = cloneStageOne(info)
}

// StageOne returns the initial card recorded for a profile.
func (s *feishuReviewState) StageOne(profileID int) (feishuStageOne, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, ok := s.stageOne[profileID]
	if !ok {
		return feishuStageOne{}, false
	}
	return cloneStageOne(info), true
}

func hasTarget(targets []feishuTarget, profileID int) bool {
	return slices.ContainsFunc(targets, func(t feishuTarget) bool { return t.profileID == profileID })
}

func takeTarget(targets *[]feishuTarget, profileID int) (feishuTarget, bool) {
	for _, t := range *targets {
		if t.profileID == profileID {
			return t, true
		}
	}
	return feishuTarget{}, false
}

// Pending returns the number of notifications still in flight
func (s *feishuReviewState) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}

// CacheReviewDescription stores a GenAI review description received over MQTT
// so that the review end notification can include it. Frigate publishes
// these as a separate `reviews` message once a review has ended - it does not
// reuse the `new`/`update`/`end` message types, so this is called for every
// incoming review message and returns early when no description is present.
func CacheReviewDescription(review models.Review) {
	description := feishuDescriptionFromReview(review)
	if review.ID == "" || !feishuDescriptionUseful(description) {
		return
	}
	feishuCacheMu.RLock()
	defer feishuCacheMu.RUnlock()
	if !feishuCacheUsable() {
		return
	}
	log.Debug().
		Str("review_id", review.ID).
		Str("title", review.Data.Metadata.Title).
		Msg("Caching GenAI review description")
	feishuDescCache.Set(review.ID, description)
	feishuDescOrderMu.Lock()
	if feishuDescOrder == nil {
		feishuDescOrder = make(map[string]time.Time)
	}
	feishuDescOrder[review.ID] = time.Now()
	feishuDescOrderMu.Unlock()
}

// getCachedReviewDescription returns a previously cached GenAI description
func getCachedReviewDescription(reviewID string) (feishuDescription, bool) {
	feishuCacheMu.RLock()
	defer feishuCacheMu.RUnlock()
	if !feishuCacheUsable() {
		return feishuDescription{}, false
	}
	return feishuDescCache.Get(reviewID)
}

func feishuDescriptionUseful(description feishuDescription) bool {
	return !description.Empty() || description.Confidence > 0 ||
		description.ThreatLevel > 0 || len(description.OtherConcerns) > 0
}

// getCachedReviewDescriptionAt returns a description and when it arrived.
func getCachedReviewDescriptionAt(reviewID string) (feishuDescription, time.Time, bool) {
	description, ok := getCachedReviewDescription(reviewID)
	if !ok {
		return feishuDescription{}, time.Time{}, false
	}
	feishuDescOrderMu.Lock()
	arrivedAt := feishuDescOrder[reviewID]
	feishuDescOrderMu.Unlock()
	return description, arrivedAt, true
}

// deleteCachedReviewDescription removes a cached GenAI description
func deleteCachedReviewDescription(reviewID string) {
	feishuCacheMu.RLock()
	defer feishuCacheMu.RUnlock()
	if !feishuCacheUsable() {
		return
	}
	feishuDescCache.Delete(reviewID)
	feishuDescOrderMu.Lock()
	delete(feishuDescOrder, reviewID)
	feishuDescOrderMu.Unlock()
}

// feishuClaimReview reserves a Feishu profile for a review notification.
// It always returns true when the event carries no review ID, which keeps
// non-review alerting (events mode, test notifications) untouched.
func feishuClaimReview(event models.Event, profile models.Feishu, profileID int) bool {
	if event.Extra.ReviewID == "" {
		return true
	}
	// Remember the review, so a later review from another camera covering the same area
	// can be matched to it. Only reviews which reach this point ever notify at all.
	tracked := models.Review{
		ID:        event.Extra.ReviewID,
		Camera:    event.Camera,
		StartTime: event.StartTime,
	}
	tracked.Data.Zones = event.Zones
	feishuTrackReview(tracked)

	state := feishuGetOrCreateState(event.Extra.ReviewID)
	if state == nil {
		return true
	}
	return state.Claim(profileID, profile.ChatID)
}

// feishuCompleteReview marks the initial review notification as sent
func feishuCompleteReview(reviewID string, profileID int, stageOne feishuStageOne) {
	if state := feishuGetState(reviewID); state != nil {
		state.SetStageOne(profileID, stageOne)
		state.Complete(profileID)
	}
}

// feishuFailReview releases the reservation so a later review update can retry
func feishuFailReview(reviewID string, profileID int) {
	if state := feishuGetState(reviewID); state != nil {
		state.Fail(profileID)
	}
}

// feishuSkipReview marks a profile as having nothing to send for this review
func feishuSkipReview(reviewID string, chatID string, profileID int) {
	if state := feishuGetState(reviewID); state != nil {
		state.Skip(profileID, chatID)
	}
}
