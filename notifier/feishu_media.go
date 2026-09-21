package notifier

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
	"github.com/0x2142/frigate-notify/util"
)

const (
	// A review recording longer than Feishu's file limit is split into parts.
	// Bisecting halves the window each time, so these bound the worst case.
	feishuMaxClipSegments   = 10
	feishuMinClipSeconds    = 3.0
	feishuMaxClipSplitDepth = 4
)

// getReviewPreview downloads the preview covering a whole review, either as an
// animated image or as a short video.
// Note the endpoint has no `.gif` suffix - the format is selected by query parameter.
func getReviewPreview(reviewID string, format string) ([]byte, error) {
	if format == "" {
		format = "gif"
	}
	url := config.ConfigData.Frigate.Server + "/api/review/" + reviewID + "/preview" +
		util.BuildHTTPParams(map[string]string{"format": format})
	// A video preview is uploaded as a file rather than an image, so it is bounded
	// by the larger limit
	limit := int64(feishuMaxImageBytes)
	if format == "mp4" {
		limit = feishuMaxFileBytes
	}
	return getReviewMedia(url, "preview", reviewID, limit)
}

// getCameraClip downloads the recording covering an explicit time window.
// Splitting a long review into segments is done by narrowing this window.
func getCameraClip(camera string, start float64, end float64) ([]byte, error) {
	if camera == "" || end <= start {
		return nil, errors.New("invalid clip window")
	}
	url := fmt.Sprintf("%s/api/%s/start/%.6f/end/%.6f/clip.mp4",
		config.ConfigData.Frigate.Server, camera, start, end)
	return getReviewMedia(url, "clip", "", feishuMaxFileBytes)
}

// getEventClip downloads the clip of a single detection, used as a fallback
func getEventClip(event models.Event) ([]byte, error) {
	reader := GetClip(event)
	if reader == nil {
		return nil, errors.New("event clip unavailable")
	}
	clip, err := io.ReadAll(reader)
	if err != nil || len(clip) == 0 {
		return nil, errors.New("event clip unreadable")
	}
	if len(clip) > feishuMaxFileBytes {
		return nil, util.ErrResponseTooLarge
	}
	return clip, nil
}

// getEventCleanSnapshot downloads an event snapshot without bounding boxes,
// used as the cover image for review videos
func getEventCleanSnapshot(eventID string) ([]byte, error) {
	url := config.ConfigData.Frigate.Server + "/api/events/" + eventID + "/snapshot-clean.webp"
	return getReviewMedia(url, "clean snapshot", eventID, feishuMaxImageBytes)
}

// getReviewMedia downloads media from Frigate, retrying while it is still being generated.
// Frigate reports media which is not ready yet as either 400 or 404, depending on the endpoint.
// maxBytes caps how much is ever read into memory - review recordings routinely run to
// well over a hundred megabytes, and there is no way to learn that up front.
// A response over the limit comes back as util.ErrResponseTooLarge, which is never retried.
func getReviewMedia(url string, kind string, id string, maxBytes int64) ([]byte, error) {
	attempts := 0
	maxAttempts := config.ConfigData.Alerts.General.MaxSnapRetry

	for attempts < maxAttempts {
		response, err := util.HTTPGetLimited(url, config.ConfigData.Frigate.Insecure, "", maxBytes, config.ConfigData.Frigate.Headers...)
		if err != nil {
			if errors.Is(err, util.ErrResponseTooLarge) {
				return nil, err
			}
			attempts += 1
			if err.Error() == "404" || err.Error() == "400" {
				time.Sleep(2 * time.Second)
				log.Info().
					Str("id", id).
					Str("media", kind).
					Int("attempt", attempts).
					Int("max_attempts", maxAttempts).
					Msgf("Waiting for %s to be available", kind)
				continue
			}
			log.Warn().
				Str("id", id).
				Str("media", kind).
				Err(err).
				Msgf("Could not access %s", kind)
			return nil, err
		}
		if len(response) == 0 {
			// Frigate is probably still generating this media
			attempts += 1
			time.Sleep(2 * time.Second)
			log.Info().
				Str("id", id).
				Str("media", kind).
				Int("attempt", attempts).
				Int("max_attempts", maxAttempts).
				Msgf("Waiting for %s to be available", kind)
			continue
		}
		log.Debug().
			Str("id", id).
			Str("media", kind).
			Msgf("%s available", kind)
		return response, nil
	}

	log.Warn().
		Str("id", id).
		Str("media", kind).
		Msgf("%s never became available", kind)
	return nil, errors.New("media never became available")
}

// getReviewDetail queries Frigate for a single review item.
// This is only used as a fallback for collecting the GenAI description, since
// Frigate normally publishes it over MQTT.
func getReviewDetail(reviewID string) (models.Review, bool) {
	url := config.ConfigData.Frigate.Server + "/api/review/" + reviewID
	response, err := util.HTTPGet(url, config.ConfigData.Frigate.Insecure, "", config.ConfigData.Frigate.Headers...)
	if err != nil {
		log.Warn().
			Str("review_id", reviewID).
			Err(err).
			Msgf("Cannot get review from %s", url)
		return models.Review{}, false
	}

	var review models.Review
	if err := json.Unmarshal(response, &review); err != nil {
		log.Warn().
			Str("review_id", reviewID).
			Err(err).
			Msg("Unable to parse review details")
		return models.Review{}, false
	}
	return review, true
}

// feishuClip is one uploaded video segment, remembering when it starts so that a
// cover image can be taken from the matching point in the recording
type feishuClip struct {
	fileKey   string
	startTime float64
	// camera names the source of the segment, so a notification carrying several
	// cameras can label each one
	camera string
	// coverKey is filled in before the message run starts, so that fetching and
	// uploading covers never happens while the send lock is held
	coverKey string
}

// feishuClipRequest identifies a recording whose segments have been uploaded.
// One notification can carry several cameras, and several windows on one camera when
// other angles are attached, so the whole request is the cache key.
type feishuClipRequest struct {
	reviewID string
	camera   string
	source   string
	start    float64
	end      float64
}

// feishuImageEntry is an uploaded image, remembering whether the upload was attempted.
// A failure is left unbuilt so that another profile using the same app can still retry.
type feishuImageEntry struct {
	built bool
	key   string
}

// feishuReviewMedia lazily downloads & uploads media shared between profiles.
// Downloading and uploading a clip is expensive, so it happens once per review,
// and once per distinct clip source.
// Uploaded keys are scoped to the Feishu app which created them, so the cache is
// split per app - profiles configured with different apps must not share keys.
type feishuReviewMedia struct {
	mu   sync.Mutex
	apps map[string]*feishuAppMedia
}

// feishuAppMedia holds the media uploaded by a single Feishu app, keyed by the review
// it belongs to. A merged notification covers several reviews, so anything which
// assumed a single review would hand one camera's media to another.
type feishuAppMedia struct {
	mu       sync.Mutex
	gif      map[string]feishuImageEntry
	preview  map[string]feishuImageEntry
	cover    map[string]feishuImageEntry
	clips    map[feishuClipRequest][]feishuClip
	segCover map[string]string
}

// forApp returns the media cache for the app a profile belongs to
func (m *feishuReviewMedia) forApp(profile models.Feishu) *feishuAppMedia {
	key := feishuTokenKey(profile)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.apps == nil {
		m.apps = make(map[string]*feishuAppMedia)
	}
	app, ok := m.apps[key]
	if !ok {
		app = &feishuAppMedia{
			gif:      make(map[string]feishuImageEntry),
			preview:  make(map[string]feishuImageEntry),
			cover:    make(map[string]feishuImageEntry),
			clips:    make(map[feishuClipRequest][]feishuClip),
			segCover: make(map[string]string),
		}
		m.apps[key] = app
	}
	return app
}

// previewKey returns the image key of the review preview GIF, uploading it at most once
func (m *feishuReviewMedia) previewKey(profile models.Feishu, reviewID string) string {
	app := m.forApp(profile)
	app.mu.Lock()
	defer app.mu.Unlock()
	if entry, ok := app.gif[reviewID]; ok && entry.built {
		return entry.key
	}

	// The entry is only marked built once the upload succeeds, so a transient failure
	// on one profile does not stop the others from trying
	image, err := getReviewPreview(reviewID, "gif")
	if err != nil || len(image) == 0 {
		log.Debug().
			Str("review_id", reviewID).
			Msg("No review preview available")
		return ""
	}
	// Some clients ignore the GIF's own loop count and play it exactly once,
	// so the frame sequence can be repeated inside the file
	repeats := profile.GIFRepeats
	if repeats < 1 {
		repeats = 1
	}
	image = repeatGIF(image, repeats)
	if len(image) > feishuMaxImageBytes {
		log.Warn().
			Str("review_id", reviewID).
			Int("bytes", len(image)).
			Msg("Review preview exceeds Feishu image size limit, skipping")
		return ""
	}
	log.Debug().
		Str("review_id", reviewID).
		Int("bytes", len(image)).
		Int("repeats", repeats).
		Msg("Uploading review preview to Feishu")
	key, err := feishuUploadImage(profile, reviewID+".gif", image)
	if err != nil {
		log.Warn().
			Str("review_id", reviewID).
			Err(err).
			Msg("Unable to upload review preview to Feishu")
		return ""
	}
	app.gif[reviewID] = feishuImageEntry{built: true, key: key}
	return key
}

// previewClip downloads the review preview as a short video and uploads it, for
// profiles which would rather send something the client always offers to play than
// an animation it may show only once. The preview covers the whole review at speed,
// so no duration is sent and the file reports its own.
func (m *feishuReviewMedia) previewClip(profile models.Feishu, review models.Review) (feishuClip, bool) {
	clip := feishuClip{camera: review.Camera, startTime: review.StartTime}

	app := m.forApp(profile)
	app.mu.Lock()
	defer app.mu.Unlock()
	if entry, ok := app.preview[review.ID]; ok && entry.built {
		clip.fileKey = entry.key
		return clip, true
	}

	video, err := getReviewPreview(review.ID, "mp4")
	if err != nil || len(video) == 0 {
		log.Debug().
			Str("review_id", review.ID).
			Msg("No review preview video available")
		return feishuClip{}, false
	}
	// The preview comes from the same recording as the clips, so a camera whose
	// clock misbehaves can leave it with a timeline of its own
	video = normalizeClipTimeline(video, 0)

	key, err := feishuUploadFile(profile, review.ID+".mp4", video, 0)
	if err != nil {
		log.Warn().
			Str("review_id", review.ID).
			Err(err).
			Msg("Unable to upload review preview video to Feishu")
		return feishuClip{}, false
	}
	log.Debug().
		Str("review_id", review.ID).
		Int("bytes", len(video)).
		Msg("Uploaded review preview video to Feishu")

	app.preview[review.ID] = feishuImageEntry{built: true, key: key}
	clip.fileKey = key
	return clip, true
}

// cleanSnapshotKey returns the image key of a bounding-box-free snapshot from the
// review's first detection, used as the cover for the review video.
func (m *feishuReviewMedia) cleanSnapshotKey(profile models.Feishu, review models.Review) string {
	if len(review.Data.Detections) == 0 {
		return ""
	}
	eventID := review.Data.Detections[0]

	app := m.forApp(profile)
	app.mu.Lock()
	defer app.mu.Unlock()
	if entry, ok := app.cover[review.ID]; ok && entry.built {
		return entry.key
	}

	image, err := getEventCleanSnapshot(eventID)
	if err != nil || len(image) == 0 || len(image) > feishuMaxImageBytes {
		return ""
	}
	log.Debug().
		Str("event_id", eventID).
		Int("bytes", len(image)).
		Msg("Uploading clean snapshot to Feishu")
	key, err := feishuUploadImage(profile, eventID+".webp", image)
	if err != nil {
		log.Warn().
			Str("event_id", eventID).
			Err(err).
			Msg("Unable to upload clean snapshot to Feishu")
		return ""
	}
	app.cover[review.ID] = feishuImageEntry{built: true, key: key}
	return key
}

// clipKeys returns the file keys for the review video, uploading them at most
// once per clip source. A review recording which exceeds Feishu's file limit is
// returned as several segments.
func (m *feishuReviewMedia) clipKeys(profile models.Feishu, review models.Review) []feishuClip {
	source := strings.ToLower(profile.ClipSource)
	if source != "event" {
		source = "review"
	}
	request := feishuClipRequest{
		reviewID: review.ID,
		camera:   review.Camera,
		source:   source,
		start:    review.StartTime,
		end:      review.EndTime,
	}

	app := m.forApp(profile)
	app.mu.Lock()
	defer app.mu.Unlock()
	if keys, ok := app.clips[request]; ok {
		// Clone, so a caller filling in cover images cannot write through to the cache
		return slices.Clone(keys)
	}

	var keys []feishuClip
	if source == "review" {
		keys = collectCameraClipSegments(profile, review.Camera,
			review.StartTime, review.EndTime, review.ID)
	}
	if len(keys) == 0 {
		// Fall back to a clip from the first detection under this review
		keys = collectEventClip(profile, review)
	}
	if len(keys) == 0 {
		// Do not cache a failure - another profile on the same app may well succeed
		return nil
	}
	app.clips[request] = keys
	return slices.Clone(keys)
}

// extraClipKeys returns the segments of another camera covering the same period,
// so that a review can carry other angles of the same event. That camera has no
// detection of its own here, so an event clip is never an option for it.
func (m *feishuReviewMedia) extraClipKeys(profile models.Feishu, camera string, start float64, end float64) []feishuClip {
	if camera == "" || end <= start {
		return nil
	}
	request := feishuClipRequest{camera: camera, source: "extra", start: start, end: end}

	app := m.forApp(profile)
	app.mu.Lock()
	defer app.mu.Unlock()
	if keys, ok := app.clips[request]; ok {
		return slices.Clone(keys)
	}

	keys := collectCameraClipSegments(profile, camera, start, end, camera)
	if len(keys) == 0 {
		return nil
	}
	app.clips[request] = keys
	return slices.Clone(keys)
}

// collectCameraClipSegments downloads a camera's recording, splitting it into as
// many parts as needed to stay within Feishu's per-file limit.
//
// Frigate streams generated clips, so the size is only known once a download hits
// the cap - a segment which is too large is halved and retried, recursively.
// label only names the uploads, so a failure can be traced back to what asked for them.
func collectCameraClipSegments(profile models.Feishu, camera string, start float64, end float64, label string) []feishuClip {
	var keys []feishuClip

	var walk func(start float64, end float64, depth int)
	walk = func(start float64, end float64, depth int) {
		if len(keys) >= feishuMaxClipSegments || end-start < feishuMinClipSeconds {
			return
		}

		clip, err := getCameraClip(camera, start, end)
		if err == nil && len(clip) > 0 {
			// Cameras with an unreliable clock hand Frigate a timeline which does not
			// match the recording, so a segment is repaired before it is sent
			clip = normalizeClipTimeline(clip, end-start)
			// A segment's own length is known exactly, so the client reports it correctly
			duration := int((end - start) * 1000)
			key, uploadErr := feishuUploadFile(profile,
				fmt.Sprintf("%s-%.0f.mp4", label, start), clip, duration)
			if uploadErr != nil {
				log.Warn().
					Str("label", label).
					Str("camera", camera).
					Err(uploadErr).
					Msg("Unable to upload clip segment to Feishu")
				return
			}
			log.Debug().
				Str("label", label).
				Str("camera", camera).
				Int("bytes", len(clip)).
				Int("seconds", int(end-start)).
				Int("segment", len(keys)+1).
				Msg("Uploaded clip segment to Feishu")
			keys = append(keys, feishuClip{fileKey: key, startTime: start, camera: camera})
			return
		}

		if !errors.Is(err, util.ErrResponseTooLarge) {
			log.Debug().
				Str("label", label).
				Str("camera", camera).
				Err(err).
				Msg("Clip segment unavailable")
			return
		}
		if depth >= feishuMaxClipSplitDepth {
			log.Warn().
				Str("label", label).
				Str("camera", camera).
				Int("seconds", int(end-start)).
				Msg("Clip segment is still too large to split any further, skipping")
			return
		}

		log.Debug().
			Str("label", label).
			Str("camera", camera).
			Int("seconds", int(end-start)).
			Int("depth", depth+1).
			Msg("Clip segment exceeds the size limit, splitting in half")
		middle := start + (end-start)/2
		walk(start, middle, depth+1)
		walk(middle, end, depth+1)
	}

	walk(start, end, 0)
	return keys
}

// collectEventClip falls back to the clip of the first detection under the review
func collectEventClip(profile models.Feishu, review models.Review) []feishuClip {
	if len(review.Data.Detections) == 0 {
		return nil
	}
	event := models.Event{ID: review.Data.Detections[0], Camera: review.Camera}

	clip, err := getEventClip(event)
	if err != nil || len(clip) == 0 {
		log.Warn().
			Str("review_id", review.ID).
			Err(err).
			Msg("No clip could be sent for this review, sending preview only")
		return nil
	}

	// The clip's own length is not known here, so its timeline is only made
	// contiguous - there is no window to scale it against
	clip = normalizeClipTimeline(clip, 0)

	// The event clip's own length is not known here, so no duration is sent.
	// Passing the review's duration makes the client report a length the video
	// does not actually have.
	key, err := feishuUploadFile(profile, event.ID+".mp4", clip, 0)
	if err != nil {
		log.Warn().
			Str("event_id", event.ID).
			Err(err).
			Msg("Unable to upload event clip to Feishu")
		return nil
	}
	log.Debug().
		Str("review_id", review.ID).
		Str("event_id", event.ID).
		Msg("Sent event clip in place of review clip")
	// The event clip's own start is unknown here, so the caller falls back to its
	// own cover image
	return []feishuClip{{fileKey: key, startTime: 0, camera: review.Camera}}
}

// segmentCoverKeyFor returns an image key for a snapshot taken at the moment a segment
// starts, so each standalone video carries a cover matching its own content.
// Returns "" when no snapshot can be taken, leaving Feishu to pick its own.
func (m *feishuReviewMedia) segmentCoverKeyFor(profile models.Feishu, camera string, startTime float64) string {
	if startTime <= 0 || camera == "" {
		return ""
	}
	// A camera is part of the key: a merged notification takes snapshots from several
	// cameras, and two of them can hold a recording at the very same timestamp
	key := fmt.Sprintf("%s|%.0f", camera, startTime)

	app := m.forApp(profile)
	app.mu.Lock()
	defer app.mu.Unlock()
	if cached, ok := app.segCover[key]; ok {
		return cached
	}

	// A modest height keeps the cover well inside the image size limit
	url := fmt.Sprintf("%s/api/%s/recordings/%.6f/snapshot.jpg?height=%d",
		config.ConfigData.Frigate.Server, camera, startTime, feishuCoverHeight)
	image, err := util.HTTPGetLimited(url, config.ConfigData.Frigate.Insecure, "",
		feishuMaxImageBytes, config.ConfigData.Frigate.Headers...)
	if err != nil || len(image) == 0 {
		log.Debug().
			Str("camera", camera).
			Float64("start_time", startTime).
			Msg("No segment cover snapshot available")
		return ""
	}

	imageKey, err := feishuUploadImage(profile,
		fmt.Sprintf("%s-%.0f.jpg", camera, startTime), image)
	if err != nil {
		log.Warn().
			Str("camera", camera).
			Err(err).
			Msg("Unable to upload segment cover to Feishu")
		return ""
	}
	log.Debug().
		Str("camera", camera).
		Int("bytes", len(image)).
		Float64("start_time", startTime).
		Msg("Uploaded segment cover to Feishu")
	app.segCover[key] = imageKey
	return imageKey
}
