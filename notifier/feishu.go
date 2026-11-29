package notifier

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
	"github.com/0x2142/frigate-notify/util"
)

const (
	feishuTokenPath     = "/open-apis/auth/v3/tenant_access_token/internal"
	feishuImagePath     = "/open-apis/im/v1/images"
	feishuFilePath      = "/open-apis/im/v1/files"
	feishuMessagePath   = "/open-apis/im/v1/messages"
	feishuMessageParams = "?receive_id_type=chat_id"

	feishuJSONContentType = "application/json; charset=utf-8"

	// Feishu platform limits
	feishuMaxImageBytes = 10 * 1024 * 1024
	feishuMaxFileBytes  = 30 * 1024 * 1024

	feishuMaxTitleRunes = 100

	// Feishu rejects card messages larger than 30 KB
	feishuMaxCardBytes = 30 * 1024

	// Height of the snapshot taken for a video segment's cover
	feishuCoverHeight = 480

	// Feishu re-issues a token once less than 30 minutes remain, so refresh early
	feishuTokenRefreshMargin = 30 * time.Minute
)

// Feishu error codes which mean the access token is no longer usable
var feishuAuthErrorCodes = []int{99991661, 99991663, 99991664, 99991668, 99991671}

// feishuAPIError represents a non-zero `code` in a Feishu API response envelope
type feishuAPIError struct {
	Code int
	Msg  string
}

func (e *feishuAPIError) Error() string {
	return fmt.Sprintf("feishu api error %v: %v", e.Code, e.Msg)
}

// feishuTokenEntry caches a tenant access token for a single app
type feishuTokenEntry struct {
	mu     sync.Mutex
	token  string
	expiry time.Time
}

var feishuTokens sync.Map

// feishuProfile returns the config for a profile, tolerating a concurrent config
// reload which may have replaced the profile slice while a notification was in flight.
func feishuProfile(profileID int) (models.Feishu, bool) {
	profiles := config.ConfigData.Alerts.Feishu
	if profileID < 0 || profileID >= len(profiles) {
		return models.Feishu{}, false
	}
	return profiles[profileID], true
}

// feishuStatus returns the status entry for a profile. A scratch entry is returned
// when the profile has gone away, so that a reload during a notification cannot panic.
func feishuStatus(profileID int) *models.NotifierStatus {
	statuses := config.Internal.Status.Notifications.Feishu
	if profileID >= 0 && profileID < len(statuses) {
		return &statuses[profileID]
	}
	return &models.NotifierStatus{}
}

// SendFeishuMessage forwards alert messages to a Feishu chat.
// Call it through feishuDispatch, which tracks the goroutine for shutdown.
func SendFeishuMessage(event models.Event, snapshot io.Reader, provider notifMeta) {
	profile, ok := feishuProfile(provider.index)
	if !ok {
		log.Warn().
			Str("event_id", event.ID).
			Str("provider", "Feishu").
			Int("provider_id", provider.index).
			Msg("Feishu profile no longer configured, dropping alert")
		feishuFailReview(event.Extra.ReviewID, provider.index)
		return
	}
	status := feishuStatus(provider.index)

	stageOne, err := feishuSendAlert(profile, event, snapshot)
	if err != nil {
		log.Warn().
			Str("event_id", event.ID).
			Str("provider", "Feishu").
			Int("provider_id", provider.index).
			Err(err).
			Msg("Unable to send alert")
		status.NotifFailure(err.Error())
		if errors.Is(err, errFeishuNoContent) {
			// Retrying cannot help, and there is no initial alert to follow up on
			feishuSkipReview(event.Extra.ReviewID, profile.ChatID, provider.index)
			return
		}
		// Release the reservation so a later review update can retry
		feishuFailReview(event.Extra.ReviewID, provider.index)
		return
	}

	if event.Extra.ReviewID != "" {
		stageOne = feishuMergeStageOne(profile, provider.index, event, stageOne)
	}
	log.Info().
		Str("event_id", event.ID).
		Str("provider", "Feishu").
		Int("provider_id", provider.index).
		Msg("Alert sent")
	status.NotifSuccess()
	feishuCompleteReview(event.Extra.ReviewID, provider.index, stageOne)
}

const (
	feishuAlertTitle  = "{{ .Extra.CameraName }} · 检测到{{ .Extra.FriendlyLabelList }}"
	feishuReviewTitle = "{{ .Extra.CameraName }} · 事件回顾"
)

// feishuMessageMu serialises message sending, so that a review's video segments are
// delivered as one uninterrupted run. Nothing may appear between them - not another
// review's segments, and not an alert for a new event. All initial alerts therefore
// take this lock too, and a new alert can be delayed by however long the run in
// progress takes (a few seconds, since media is prepared before the lock is taken).
var feishuMessageMu sync.Mutex

// feishuBlankParagraph is a paragraph which renders as an empty line.
// An empty node list is dropped by the client, so a single space is used instead.
func feishuBlankParagraph() []feishuPostNode {
	return []feishuPostNode{{Tag: "text", Text: " "}}
}

// errFeishuNoContent means a profile produced nothing to send, which retrying cannot fix
var errFeishuNoContent = errors.New("no Feishu content available - check send_text & send_snapshot settings")

// errFeishuCardTooLarge means the card cannot be delivered, but a rich text
// message with the same content may still fit.
var errFeishuCardTooLarge = errors.New("Feishu card exceeds the message size limit")

// feishuSendAlert builds and sends the initial notification for an event.
// The returned stage-one record is used to merge cards and to edit the card when
// the review ends.
func feishuSendAlert(profile models.Feishu, event models.Event, snapshot io.Reader) (feishuStageOne, error) {
	event = feishuEnrichEvent(event, profile)

	var paragraphs [][]feishuPostNode

	if profile.SendText {
		// The shared plaintext template carries a Links block with bare Frigate URLs,
		// which reads poorly in a Feishu post - fall back to the Feishu template
		source := "feishu"
		if profile.Template != "" {
			source = profile.Template
		}
		paragraphs = append(paragraphs, feishuTextParagraphs(renderMessage(source, event, "message", "Feishu"))...)
	}

	imageKey := ""
	if profile.SendSnapshot && event.HasSnapshot && snapshot != nil {
		image, err := io.ReadAll(snapshot)
		if err != nil {
			log.Warn().
				Str("event_id", event.ID).
				Err(err).
				Msg("Unable to read snapshot for Feishu")
		} else if len(image) > feishuMaxImageBytes {
			log.Warn().
				Str("event_id", event.ID).
				Int("bytes", len(image)).
				Msg("Snapshot exceeds Feishu image size limit, skipping")
		} else if len(image) > 0 {
			imageKey, err = feishuUploadImage(profile, "snapshot.jpg", image)
			if err != nil {
				// Image problems should not stop the notification
				log.Warn().
					Str("event_id", event.ID).
					Err(err).
					Msg("Unable to upload snapshot to Feishu, sending text only")
				imageKey = ""
			}
		}
	}

	if imageKey != "" {
		if len(paragraphs) > 0 {
			// Blank paragraph, so the text does not butt up against the snapshot
			paragraphs = append(paragraphs, feishuBlankParagraph())
		}
		paragraphs = append(paragraphs, []feishuPostNode{{Tag: "img", ImageKey: imageKey}})
	}

	if len(paragraphs) == 0 {
		return feishuStageOne{}, errFeishuNoContent
	}

	var title string
	if profile.Title != "" {
		title = renderMessage(profile.Title, event, "title", "Feishu")
	} else {
		title = renderMessage(feishuAlertTitle, event, "title", "Feishu")
	}

	stageOne := feishuStageOneFromAlert(title, feishuPostText(paragraphs), imageKey, event, profile.ChatID)
	card := feishuBuildAlertCard(title, paragraphs, imageKey)

	feishuMessageMu.Lock()
	defer feishuMessageMu.Unlock()
	messageID, err := feishuSendCardMessage(profile, card)
	if err != nil {
		if !feishuCardRejected(err) {
			return stageOne, err
		}
		log.Warn().
			Str("event_id", event.ID).
			Str("provider", "Feishu").
			Err(err).
			Msg("Unable to send Feishu alert card, falling back to a rich text message")
		return stageOne, feishuSendPost(profile, title, paragraphs)
	}
	stageOne.MessageID = messageID
	return stageOne, nil
}

// SendFeishuReviewEnd sends the media captured over the full duration of a review.
// Frigate only reports reviews as ended over MQTT, so this is a no-op for profiles
// which never sent an initial alert, and when running on Web API polling.
func SendFeishuReviewEnd(review models.Review) {
	if review.ID == "" {
		return
	}
	if state := feishuGetState(review.ID); state == nil {
		// This review never generated a Feishu notification
		return
	}

	dispatched := feishuDispatch(func() {
		feishuReviewEnded(review)
	})
	if !dispatched {
		// Shutting down - clean up rather than leaving the state behind
		feishuDeleteState(review.ID)
	}
}

// feishuReviewEnded sends the media for a finished review, joining other cameras
// covering the same area when merging is configured.
func feishuReviewEnded(review models.Review) {
	review = feishuFinaliseReviewWindow(review)

	session, created := feishuMergeReviewEnd(review, feishuMergeWindow(review.ID))
	if session == nil {
		// Nothing else is covering this area, so this review stands alone
		feishuSendReviews([]models.Review{review})
		return
	}
	log.Debug().
		Str("review_id", review.ID).
		Str("anchor", session.anchor).
		Bool("created", created).
		Msg("Review handed to a merge session")

	if !created {
		// The session which claimed this review has a driver already, which sends it
		return
	}
	if feishuDispatch(session.run) {
		return
	}
	// Shutdown began before a driver could start, so the expected members would wait
	// forever - release them and send this review on its own
	session.abandon()
	feishuSendReviews([]models.Review{review})
}

// feishuFinaliseReviewWindow makes sure a review's time window can actually be used
// to request a recording.
//
// Frigate reports end_time as null until a segment is finalised, which decodes into
// a zero float, and it uses a max-int sentinel while an event is indefinite. Either
// value leaves the window unusable, and without a window the review recording cannot
// be requested at all - so the finalised values are fetched from Frigate instead.
func feishuFinaliseReviewWindow(review models.Review) models.Review {
	if feishuWindowUsable(review) {
		return review
	}

	detail, ok := getReviewDetail(review.ID)
	if !ok || !feishuWindowUsable(detail) {
		log.Warn().
			Str("review_id", review.ID).
			Float64("start_time", review.StartTime).
			Float64("end_time", review.EndTime).
			Msg("Review window is unusable, review recording will be skipped")
		return review
	}

	log.Debug().
		Str("review_id", review.ID).
		Float64("start_time", review.StartTime).
		Float64("end_time", review.EndTime).
		Msg("Review window from MQTT was unusable, using the finalised values from Frigate")
	review.StartTime = detail.StartTime
	review.EndTime = detail.EndTime
	if review.Camera == "" {
		review.Camera = detail.Camera
	}
	return review
}

// feishuWindowUsable reports whether a review's time window can be used to request
// a recording from Frigate
func feishuWindowUsable(review models.Review) bool {
	if review.Camera == "" || review.StartTime <= 0 || review.EndTime <= review.StartTime {
		return false
	}
	// Reject Frigate's max-int sentinel for indefinite events, and anything else
	// implausibly far in the future
	return review.EndTime < float64(time.Now().Add(24*time.Hour).Unix())
}

// feishuSendReviews sends one notification covering every review in the list. A single
// review is the common case; several arrive when cameras covering the same area alerted
// together and their media is being merged.
func feishuSendReviews(reviews []models.Review) {
	if len(reviews) == 0 {
		return
	}
	// Take a snapshot of the config - a concurrent reload replaces ConfigData,
	// and this can outlive it
	profiles := slices.Clone(config.ConfigData.Alerts.Feishu)
	if len(profiles) == 0 {
		feishuFinishReviews(reviews)
		return
	}
	links := currentFeishuLinks()
	// The review which ended first describes the whole event
	anchor := reviews[0]

	// A short review can end before the initial alert has finished sending, and
	// util.HTTPPost retries transport failures for several seconds, so wait a while
	for _, review := range reviews {
		state := feishuGetState(review.ID)
		if state == nil {
			continue
		}
		for i := 0; i < 60 && state.Pending() > 0; i++ {
			time.Sleep(500 * time.Millisecond)
		}
		if state.Pending() > 0 {
			log.Warn().
				Str("review_id", review.ID).
				Msg("Initial Feishu alert still in flight, sending review media anyway")
		}
	}

	// Group the reviews by destination. A review only contributes to a chat its own
	// alert reached, so media from a camera a chat never saw never lands in it.
	order := make([]feishuTarget, 0, len(reviews))
	grouped := make(map[feishuTarget][]models.Review)
	for _, review := range reviews {
		state := feishuGetState(review.ID)
		if state == nil {
			continue
		}
		for _, target := range state.Alerted() {
			if _, known := grouped[target]; !known {
				order = append(order, target)
			}
			grouped[target] = append(grouped[target], review)
		}
	}
	if len(order) == 0 {
		for _, review := range reviews {
			log.Warn().
				Str("review_id", review.ID).
				Msg("No Feishu profiles completed the initial alert, skipping review media")
		}
		feishuFinishReviews(reviews)
		return
	}

	reviewIDs := make([]string, 0, len(reviews))
	for _, review := range reviews {
		if review.ID != "" {
			reviewIDs = append(reviewIDs, review.ID)
		}
	}
	var description feishuDescription
	if timeout := descriptionTimeout(profiles, order); timeout > 0 {
		description = feishuWaitForDescriptions(reviewIDs, timeout)
	}

	log.Debug().
		Str("review_id", anchor.ID).
		Int("reviews", len(reviews)).
		Int("targets", len(order)).
		Msg("Sending review media")

	media := &feishuReviewMedia{}
	for _, target := range order {
		id := target.profileID
		if id < 0 || id >= len(profiles) {
			continue
		}
		profile := profiles[id]
		if !profile.Enabled {
			continue
		}
		// A config reload can reorder or replace profiles, so make sure this is still
		// the same chat the initial alert was delivered to
		if profile.ChatID != target.chatID {
			log.Warn().
				Str("review_id", anchor.ID).
				Int("provider_id", id).
				Msg("Feishu profile changed since the initial alert, skipping review media")
			continue
		}
		members := grouped[target]
		if !checkReviewBlockFilters(members, profile.Filters, notifMeta{name: "feishu", index: id}) {
			continue
		}
		event := feishuEnrichReviewEvent(feishuEventFromReviews(members, links), profile, members)

		// Every camera in the notification contributes its own preview
		var gifKeys []string
		var previewClips []feishuClip
		if profile.SendPreview {
			for _, review := range members {
				if strings.EqualFold(profile.PreviewFormat, "mp4") {
					if clip, ok := media.previewClip(profile, review); ok {
						previewClips = append(previewClips, clip)
					}
					continue
				}
				if key := media.previewKey(profile, review.ID); key != "" {
					gifKeys = append(gifKeys, key)
				}
			}
		}

		// Several cameras multiply the parts a recording is split into, so the total
		// sent for one review is capped
		limit := profile.MaxClips
		if limit < 1 {
			limit = 15
		}

		var clipKeys []feishuClip
		coverKey := ""
		if profile.SendClip {
			// A recording longer than Feishu's file limit comes back as several segments
			for _, review := range members {
				if len(clipKeys) >= limit {
					break
				}
				clipKeys = append(clipKeys, media.clipKeys(profile, review)...)
			}
			clipKeys = append(clipKeys, feishuExtraClips(media, profile, members, limit-len(clipKeys))...)
			if len(clipKeys) > limit {
				clipKeys = clipKeys[:limit]
			}

			if len(clipKeys) > 0 {
				coverKey = feishuClipCover(media, profile, members, clipKeys[0], gifKeys)
				// Covers for the standalone segments are fetched and uploaded up front,
				// so the send lock only ever covers the messages themselves
				for i := 1; i < len(clipKeys); i++ {
					clipKeys[i].coverKey = media.segmentCoverKeyFor(profile,
						clipKeys[i].camera, clipKeys[i].startTime)
				}
			}
		}
		// Preview videos ride along after the recordings they cover, so the clip of
		// the event itself stays the one attached to the message
		for i := range previewClips {
			previewClips[i].coverKey = media.segmentCoverKeyFor(profile,
				previewClips[i].camera, previewClips[i].startTime)
		}
		clipKeys = append(clipKeys, previewClips...)
		if len(clipKeys) > limit {
			clipKeys = clipKeys[:limit]
		}
		if coverKey == "" && len(clipKeys) > 0 {
			coverKey = clipKeys[0].coverKey
		}
		if coverKey == "" && len(gifKeys) > 0 {
			coverKey = gifKeys[0]
		}

		paragraphs := feishuReviewText(event, description, profile)
		if len(paragraphs) > 0 && (len(gifKeys) > 0 || len(clipKeys) > 0) {
			// Blank paragraph, so the text does not butt up against the media
			paragraphs = append(paragraphs, feishuBlankParagraph())
		}
		for _, key := range gifKeys {
			paragraphs = append(paragraphs, []feishuPostNode{{Tag: "img", ImageKey: key}})
		}

		if coverKey != "" && len(clipKeys) > 0 {
			// The first segment's cover is chosen for the whole notification, so
			// record it on the clip before the card builder reads every segment.
			clipKeys[0].coverKey = coverKey
		}

		stageOne, staleIDs := feishuCombineStageOnes(feishuStageOneInfos(members, id))
		if strings.TrimSpace(stageOne.Text) == "" && !feishuDescriptionUseful(description) {
			stageOne.Text = feishuPostText(paragraphs)
		}
		title := stageOne.Title
		if title == "" {
			title = feishuStageOneTitle(stageOne.Members)
		}
		if title == "" {
			title = strings.TrimSpace(event.Extra.CameraName)
			if labels := strings.TrimSpace(event.Extra.FriendlyLabelList); labels != "" {
				title += " · 检测到 " + labels
			}
			if title == "" {
				title = "Frigate Alert"
			}
		}
		template, prefix := feishuStageTwoStyle(description)
		needsReview := template != "blue"
		subtitle := strings.TrimSpace(description.Title)
		body := feishuStageTwoBody(stageOne, description, members)
		if strings.TrimSpace(body) == "" && len(stageOne.Images) == 0 && len(gifKeys) == 0 && len(clipKeys) == 0 {
			log.Debug().
				Str("review_id", anchor.ID).
				Int("provider_id", id).
				Msg("No Feishu review content available, nothing to send")
			continue
		}
		card := feishuBuildStageTwoCard(prefix+title, subtitle, template, body,
			stageOne.Images, gifKeys, clipKeys)

		status := feishuStatus(id)
		feishuMessageMu.Lock()
		messageID := stageOne.MessageID
		edited := messageID != ""
		var err error
		if messageID != "" {
			err = feishuPatchCard(profile, messageID, card)
			if err != nil {
				log.Warn().
					Str("review_id", anchor.ID).
					Str("provider", "Feishu").
					Int("provider_id", id).
					Err(err).
					Msg("Unable to edit the initial Feishu card, sending a new merged card")
				var newID string
				newID, err = feishuSendCardMessage(profile, card)
				if err == nil {
					staleIDs = append(staleIDs, messageID)
					messageID = newID
					edited = false
				}
			}
		} else {
			messageID, err = feishuSendCardMessage(profile, card)
		}
		if err != nil && feishuCardRejected(err) {
			log.Warn().
				Str("review_id", anchor.ID).
				Str("provider", "Feishu").
				Int("provider_id", id).
				Err(err).
				Msg("Unable to send Feishu review card, falling back to a rich text message")
			err = feishuSendReviewPost(profile, feishuReviewPostTitle(profile, event, description),
				paragraphs, clipKeys, coverKey, description)
			messageID = ""
			edited = false
		}
		feishuMessageMu.Unlock()
		if err != nil {
			log.Warn().
				Str("review_id", anchor.ID).
				Str("provider", "Feishu").
				Int("provider_id", id).
				Err(err).
				Msg("Unable to send review media")
			status.NotifFailure(err.Error())
			continue
		}

		seenStale := make(map[string]bool)
		for _, oldID := range staleIDs {
			if oldID == "" || oldID == messageID || seenStale[oldID] {
				continue
			}
			seenStale[oldID] = true
			if err := feishuRecallMessage(profile, oldID); err != nil {
				log.Warn().
					Str("review_id", anchor.ID).
					Str("provider", "Feishu").
					Int("provider_id", id).
					Str("message_id", oldID).
					Err(err).
					Msg("Unable to recall a superseded Feishu card")
			}
		}

		if needsReview && messageID != "" {
			users, memberErr := feishuChatMembers(profile, profile.ChatID)
			if memberErr != nil {
				log.Warn().
					Str("review_id", anchor.ID).
					Int("provider_id", id).
					Err(memberErr).
					Msg("Unable to list chat members for Feishu urgent notification")
			} else if len(users) == 0 {
				log.Warn().
					Str("review_id", anchor.ID).
					Int("provider_id", id).
					Msg("No chat members available for Feishu urgent notification")
			} else if err := feishuUrgentMessage(profile, messageID, users); err != nil {
				log.Warn().
					Str("review_id", anchor.ID).
					Int("provider_id", id).
					Err(err).
					Msg("Unable to send Feishu urgent notification")
			}
		}

		log.Info().
			Str("review_id", anchor.ID).
			Str("provider", "Feishu").
			Int("provider_id", id).
			Int("clips", len(clipKeys)).
			Bool("edited", edited).
			Bool("urgent", needsReview).
			Msg("Review media sent")
		status.NotifSuccess()
	}

	feishuFinishReviews(reviews)
}

// feishuReviewCardHeader returns the card title and the GenAI title, which the
// card renders as its subtitle instead of appending it to the body.
func feishuReviewCardHeader(profile models.Feishu, event models.Event, description feishuDescription) (string, string) {
	var title string
	if profile.Title != "" {
		title = renderMessage(profile.Title, event, "title", "Feishu")
	} else {
		title = renderMessage(feishuReviewTitle, event, "title", "Feishu")
	}
	return title, strings.TrimSpace(description.Title)
}

// feishuReviewPostTitle keeps the review context alongside any GenAI title.
func feishuReviewPostTitle(profile models.Feishu, event models.Event, description feishuDescription) string {
	title, subtitle := feishuReviewCardHeader(profile, event, description)
	if subtitle != "" {
		return title + "\n▍" + subtitle
	}
	return title
}

// feishuExtraClips collects the extra camera angles configured for the cameras being
// notified, covering the period the reviews span. Cameras which alerted themselves are
// skipped - their own recording is already part of the message.
func feishuExtraClips(media *feishuReviewMedia, profile models.Feishu, members []models.Review, limit int) []feishuClip {
	if limit <= 0 {
		return nil
	}
	cameras := feishuExtraCameras(profile, members)
	if len(cameras) == 0 {
		return nil
	}
	start, end := feishuReviewWindow(members)

	var clips []feishuClip
	for _, camera := range cameras {
		if len(clips) >= limit {
			break
		}
		clips = append(clips, media.extraClipKeys(profile, camera, start, end)...)
	}
	if len(clips) > limit {
		clips = clips[:limit]
	}
	return clips
}

// feishuExtraCameras returns the configured extra angles for the cameras being notified,
// which are not already part of the notification. The angles are looked up per camera,
// so an alert only carries the ones belonging to it, and a camera whose own recording is
// already in the message is never attached twice.
func feishuExtraCameras(profile models.Feishu, members []models.Review) []string {
	var cameras []string
	for _, review := range members {
		for _, camera := range profile.ExtraCameras[review.Camera] {
			if camera == "" || camera == review.Camera {
				continue
			}
			if slices.ContainsFunc(members, func(member models.Review) bool { return member.Camera == camera }) {
				continue
			}
			if slices.Contains(cameras, camera) {
				continue
			}
			cameras = append(cameras, camera)
		}
	}
	return cameras
}

// feishuReviewWindow returns the period the reviews span, so that extra angles cover
// everything the alerting cameras saw
func feishuReviewWindow(reviews []models.Review) (float64, float64) {
	if len(reviews) == 0 {
		return 0, 0
	}
	start, end := reviews[0].StartTime, reviews[0].EndTime
	for _, review := range reviews {
		if review.StartTime > 0 && (start <= 0 || review.StartTime < start) {
			start = review.StartTime
		}
		if review.EndTime > end {
			end = review.EndTime
		}
	}
	return start, end
}

// feishuClipCover picks the cover for the video which rides inside the message: a
// snapshot without bounding boxes from the review it came from, falling back to a
// preview image when that camera has no detection to take one from.
func feishuClipCover(media *feishuReviewMedia, profile models.Feishu,
	members []models.Review, clip feishuClip, gifKeys []string) string {
	for _, review := range members {
		if review.Camera != clip.camera {
			continue
		}
		if key := media.cleanSnapshotKey(profile, review); key != "" {
			return key
		}
		break
	}
	if len(gifKeys) > 0 {
		return gifKeys[0]
	}
	return ""
}

// feishuFinishReviews releases the state kept for reviews which have been sent
func feishuFinishReviews(reviews []models.Review) {
	for _, review := range reviews {
		feishuDeleteState(review.ID)
		deleteCachedReviewDescription(review.ID)
		feishuReleaseReview(review.ID)
	}
}

// feishuSendReviewPost sends the review notification. The first video segment rides
// along inside the rich text message; any further segments follow as standalone
// media messages.
//
// A post carrying more than one `media` node is accepted by the API but renders as
// "Unable to view message, please upgrade to the latest version of Feishu" in the
// client, so exactly one video is ever put inside it.
func feishuSendReviewPost(profile models.Feishu, title string, paragraphs [][]feishuPostNode,
	clips []feishuClip, coverKey string, description feishuDescription) error {
	if len(clips) == 0 {
		return feishuSendPost(profile, title, paragraphs)
	}

	withClip := append(slices.Clone(paragraphs),
		[]feishuPostNode{{Tag: "media", FileKey: clips[0].fileKey, ImageKey: coverKey}})
	if err := feishuSendPost(profile, title, withClip); err != nil {
		log.Warn().
			Err(err).
			Msg("Feishu rejected the video attachment in a rich text message, sending it separately")
		if err := feishuSendPost(profile, title, paragraphs); err != nil {
			return err
		}
		return feishuSendMedia(profile, clips[0].fileKey, coverKey)
	}

	// Several cameras were merged, so each segment has to say which one it came from
	merged := slices.ContainsFunc(clips, func(clip feishuClip) bool {
		return clip.camera != clips[0].camera
	})

	// Remaining segments go out as their own messages, each with the cover matching
	// the point in the recording it starts at
	for i, clip := range clips[1:] {
		caption := feishuClipCaption(clip, description, i+2, len(clips), merged)
		if err := feishuSendMediaLabelled(profile, clip, caption); err != nil {
			return err
		}
	}
	return nil
}

// feishuClipCaption labels a standalone video segment. The GenAI title describes the
// whole event, so it becomes the caption; a merged notification names the camera as
// well, since several cameras contributed and a video would otherwise be unattributable.
func feishuClipCaption(clip feishuClip, description feishuDescription, index int, total int, merged bool) string {
	camera := feishuCameraName(clip.camera)
	caption := description.Title
	switch {
	case caption == "":
		// No GenAI title to describe the event, so the camera is all there is
		caption = camera
	case merged:
		caption = fmt.Sprintf("%s · %s", caption, camera)
	}
	if total > 1 {
		caption = fmt.Sprintf("%s（%d/%d）", caption, index, total)
	}
	return "▍" + caption
}

// feishuSendMediaLabelled sends a clip as its own captioned message. A standalone media
// message cannot carry any text, so the clip goes as a rich text message holding a single
// video instead - the same shape as the one inside the main message, which renders
// reliably.
func feishuSendMediaLabelled(profile models.Feishu, clip feishuClip, caption string) error {
	paragraphs := [][]feishuPostNode{
		{{Tag: "text", Text: caption}},
		// The caption and the video must not butt up against each other
		feishuBlankParagraph(),
		{{Tag: "media", FileKey: clip.fileKey, ImageKey: clip.coverKey}},
	}
	// No post title: the client renders it above the content, which would repeat the
	// caption line sitting right underneath it
	if err := feishuSendPost(profile, "", paragraphs); err != nil {
		log.Warn().
			Str("camera", clip.camera).
			Err(err).
			Msg("Feishu rejected a captioned video message, sending it without a caption")
		return feishuSendMedia(profile, clip.fileKey, clip.coverKey)
	}
	return nil
}

// feishuSendMedia sends a video as a standalone media message
func feishuSendMedia(profile models.Feishu, fileKey string, coverKey string) error {
	log.Debug().
		Str("file_key", keyPrefix(fileKey)).
		Str("cover", keyPrefix(coverKey)).
		Msg("Sending standalone Feishu media message")
	content := map[string]string{"file_key": fileKey}
	if coverKey != "" {
		content["image_key"] = coverKey
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(feishuMessageRequest{
		ReceiveID: profile.ChatID,
		MsgType:   "media",
		Content:   string(encoded),
	})
	if err != nil {
		return err
	}
	_, err = feishuPost(profile, feishuMessagePath, feishuMessageParams, payload, feishuJSONContentType)
	return err
}

// descriptionTimeout returns the longest GenAI wait requested by any notified profile
func descriptionTimeout(profiles []models.Feishu, alerted []feishuTarget) int {
	timeout := 0
	for _, target := range alerted {
		id := target.profileID
		if id >= 0 && id < len(profiles) && profiles[id].GenAITimeout > timeout {
			timeout = profiles[id].GenAITimeout
		}
	}
	return timeout
}

// feishuWaitForDescription waits for one review's GenAI description.
func feishuWaitForDescription(reviewID string, timeout int) feishuDescription {
	return feishuWaitForDescriptions([]string{reviewID}, timeout)
}

// feishuWaitForDescriptions waits for the first GenAI description among all
// reviews in a merged notification. The description which arrived first wins,
// even when it belongs to a camera other than the merge anchor.
func feishuWaitForDescriptions(reviewIDs []string, timeout int) feishuDescription {
	firstCached := func() (feishuDescription, bool) {
		var best feishuDescription
		var bestAt time.Time
		found := false
		for _, reviewID := range reviewIDs {
			description, arrivedAt, ok := getCachedReviewDescriptionAt(reviewID)
			if !ok || !feishuDescriptionUseful(description) {
				continue
			}
			if !found || arrivedAt.Before(bestAt) {
				best, bestAt, found = description, arrivedAt, true
			}
		}
		return best, found
	}

	if description, ok := firstCached(); ok {
		return description
	}

	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		if description, ok := firstCached(); ok {
			return description
		}
	}

	// Nothing arrived over MQTT - fall back to asking Frigate directly.
	for _, reviewID := range reviewIDs {
		if review, ok := getReviewDetail(reviewID); ok {
			if description := feishuDescriptionFromReview(review); feishuDescriptionUseful(description) {
				log.Debug().
					Str("review_id", reviewID).
					Msg("Collected GenAI review description via API")
				return description
			}
		}
	}

	log.Debug().
		Strs("review_ids", reviewIDs).
		Msg("No GenAI review description available, using default template")
	return feishuDescription{}
}

// feishuReviewText builds the text paragraphs of a review end notification
func feishuReviewText(event models.Event, description feishuDescription, profile models.Feishu) [][]feishuPostNode {
	if !profile.SendText {
		// This profile only wants media
		return nil
	}
	if !description.Empty() {
		if strings.TrimSpace(description.Title) != "" {
			// The GenAI title is already in the rich post title. Keep only the
			// summary here so the first message does not repeat it.
			paragraphs := feishuTextParagraphs(description.Summary)
			if len(paragraphs) == 0 {
				// A title-only description still needs post content when no media
				// was available for the review.
				return [][]feishuPostNode{feishuBlankParagraph()}
			}
			return paragraphs
		}
		header := feishuReviewHeader(event)
		// Plain text only. Both ways of emphasising this line break the message for
		// apps like this one:
		//   - the `md` tag is rejected by older clients ("please upgrade to view")
		//   - the `style` field is documented as unsupported for custom bot apps
		// A leading marker keeps the line readable as a heading without either.
		paragraphs := [][]feishuPostNode{{{Tag: "text", Text: "▍" + header}}}
		return append(paragraphs, feishuTextParagraphs(description.Summary)...)
	}

	// No GenAI description available - reuse the normal notification template
	source := "feishu"
	if profile.Template != "" {
		source = profile.Template
	}
	return feishuTextParagraphs(renderMessage(source, event, "message", "Feishu"))
}

// feishuReviewHeader is a fallback heading when GenAI produced no title
func feishuReviewHeader(event models.Event) string {
	header := event.Extra.CameraName
	if header == "" {
		header = feishuCameraName(event.Camera)
	}
	if event.Extra.LabelList != "" {
		header = fmt.Sprintf("%v: %v", header, event.Extra.LabelList)
	}
	return header
}

// feishuEventFromReviews rebuilds an event suitable for template rendering from the
// reviews being notified. Several reviews arrive when cameras covering the same area
// alerted together, and the event then stands for all of them.
func feishuEventFromReviews(reviews []models.Review, links feishuLinks) models.Event {
	first := reviews[0]
	event := models.Event{
		ID:     first.ID,
		Camera: first.Camera,
		// Review end notifications always accompany the review's own media, so the
		// shared templates must not report a missing snapshot
		HasSnapshot: true,
		HasClip:     true,
		StartTime:   first.StartTime,
	}

	var cameras, objects, subLabels, zones, audio []string
	for _, review := range reviews {
		if review.Camera != "" {
			cameras = append(cameras, feishuCameraName(review.Camera))
		}
		objects = append(objects, review.Data.Objects...)
		subLabels = append(subLabels, review.Data.SubLabels...)
		zones = append(zones, review.Data.Zones...)
		audio = append(audio, review.Data.Audio...)
		// The whole notification is reported from when the first camera saw something
		if review.StartTime > 0 && (event.StartTime <= 0 || review.StartTime < event.StartTime) {
			event.StartTime = review.StartTime
		}
	}
	event.Zones = dedupeStrings(zones)

	event.Extra.ReviewID = first.ID
	event.Extra.ReviewSeverity = first.Severity
	event.Extra.ReviewLink = feishuReviewLink(first, links)
	event.Extra.PublicURL = links.publicURL
	event.Extra.LocalURL = links.server
	event.Extra.FrigateMajorVersion = links.frigateMajorVersion
	event.Extra.CameraName = strings.Join(dedupeStrings(cameras), " / ")
	event.Extra.LabelList = strings.Join(dedupeStrings(objects), ", ")
	event.Extra.SubLabelList = strings.Join(dedupeStrings(subLabels), ", ")
	event.Extra.ZoneList = strings.Join(event.Zones, ", ")
	event.Extra.Audio = strings.Join(dedupeStrings(audio), ", ")
	event.Extra.EventLink = links.publicURL + "/api/events/" + first.ID + "/clip.mp4"

	eventTime := time.Unix(int64(event.StartTime), 0)
	event.Extra.UnixStartTime = eventTime.Unix()
	event.Extra.FormattedTime = eventTime.String()
	if links.timeFormat != "" {
		event.Extra.FormattedTime = eventTime.Format(links.timeFormat)
	}
	return event
}

func feishuReviewLink(review models.Review, links feishuLinks) string {
	if review.ID == "" || links.publicURL == "" {
		return ""
	}
	return links.publicURL + "/review?id=" + review.ID
}

// feishuLinks holds the config a review end notification needs. It is read once when
// the notification is dispatched, because the goroutine behind it can outlive a
// config reload which replaces ConfigData wholesale.
type feishuLinks struct {
	publicURL           string
	server              string
	timeFormat          string
	frigateMajorVersion int
}

func currentFeishuLinks() feishuLinks {
	return feishuLinks{
		publicURL:           config.ConfigData.Frigate.PublicURL,
		server:              config.ConfigData.Frigate.Server,
		timeFormat:          config.ConfigData.Alerts.General.TimeFormat,
		frigateMajorVersion: config.Internal.FrigateVersion,
	}
}

// feishuCameraName returns the name a camera is shown under: the friendly name
// configured in Frigate when there is one, otherwise its internal name tidied up.
func feishuCameraName(camera string) string {
	if camera == "" {
		return ""
	}
	loadFrigateNames()
	if friendly := feishuCachedCameraNames()[camera]; friendly != "" {
		return friendly
	}
	// No friendly name configured - "test_camera" reads better as "Test Camera"
	caser := cases.Title(language.Und)
	return caser.String(strings.ReplaceAll(camera, "_", " "))
}

// Feishu API client
// ---------------------------------------------------------------------------

// feishuRequest performs an authenticated request to the Feishu API, refreshing
// the access token and retrying once if it has been rejected.
func feishuRequest(profile models.Feishu, method, apiPath, params string, payload []byte, contentType string) ([]byte, error) {
	url := strings.TrimSuffix(profile.Server, "/") + apiPath

	call := func(token string) ([]byte, error) {
		headers := []map[string]string{
			{"Authorization": "Bearer " + token},
			{"Content-Type": contentType},
		}
		body, err := util.HTTPSend(method, url, profile.Insecure, payload, params, headers...)
		return feishuCheckResponse(body, err)
	}

	token, err := feishuToken(profile)
	if err != nil {
		return nil, err
	}

	body, err := call(token)
	if err == nil || !feishuIsAuthError(err) {
		return body, err
	}

	log.Debug().
		Str("provider", "Feishu").
		Str("url", url).
		Msg("Feishu access token rejected, refreshing & retrying")
	feishuInvalidateToken(profile)
	if token, err = feishuToken(profile); err != nil {
		return nil, err
	}
	return call(token)
}

func feishuPost(profile models.Feishu, apiPath, params string, payload []byte, contentType string) ([]byte, error) {
	return feishuRequest(profile, http.MethodPost, apiPath, params, payload, contentType)
}

func feishuPatch(profile models.Feishu, apiPath, params string, payload []byte, contentType string) ([]byte, error) {
	return feishuRequest(profile, http.MethodPatch, apiPath, params, payload, contentType)
}

func feishuDelete(profile models.Feishu, apiPath, params string, payload []byte, contentType string) ([]byte, error) {
	return feishuRequest(profile, http.MethodDelete, apiPath, params, payload, contentType)
}

// feishuGet performs an authenticated GET to the Feishu API.
func feishuGet(profile models.Feishu, apiPath, params string) ([]byte, error) {
	url := strings.TrimSuffix(profile.Server, "/") + apiPath

	call := func(token string) ([]byte, error) {
		headers := []map[string]string{{"Authorization": "Bearer " + token}}
		body, err := util.HTTPGet(url, profile.Insecure, params, headers...)
		return feishuCheckResponse(body, err)
	}

	token, err := feishuToken(profile)
	if err != nil {
		return nil, err
	}

	body, err := call(token)
	if err == nil || !feishuIsAuthError(err) {
		return body, err
	}

	log.Debug().
		Str("provider", "Feishu").
		Str("url", url).
		Msg("Feishu access token rejected, refreshing & retrying")
	feishuInvalidateToken(profile)
	if token, err = feishuToken(profile); err != nil {
		return nil, err
	}
	return call(token)
}

// feishuCheckResponse validates a Feishu API response envelope
func feishuCheckResponse(body []byte, httpErr error) ([]byte, error) {
	var envelope struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		// The body is not a Feishu envelope, so the transport error is the best clue
		if httpErr != nil {
			return nil, httpErr
		}
		return nil, fmt.Errorf("unable to parse Feishu response: %w", err)
	}
	if envelope.Code != 0 {
		return nil, &feishuAPIError{Code: envelope.Code, Msg: envelope.Msg}
	}
	if httpErr != nil {
		return nil, httpErr
	}
	return body, nil
}

func feishuIsAuthError(err error) bool {
	var apiErr *feishuAPIError
	if errors.As(err, &apiErr) {
		return slices.Contains(feishuAuthErrorCodes, apiErr.Code)
	}
	return false
}

func feishuTokenKey(profile models.Feishu) string {
	return strings.TrimSuffix(profile.Server, "/") + "|" + profile.AppID
}

func feishuInvalidateToken(profile models.Feishu) {
	if entry, ok := feishuTokens.Load(feishuTokenKey(profile)); ok {
		token := entry.(*feishuTokenEntry)
		token.mu.Lock()
		token.token = ""
		token.mu.Unlock()
	}
}

// feishuToken returns a cached tenant access token, requesting a new one when needed
func feishuToken(profile models.Feishu) (string, error) {
	entryAny, _ := feishuTokens.LoadOrStore(feishuTokenKey(profile), &feishuTokenEntry{})
	entry := entryAny.(*feishuTokenEntry)

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.token != "" && time.Now().Before(entry.expiry) {
		return entry.token, nil
	}

	payload, err := json.Marshal(map[string]string{
		"app_id":     profile.AppID,
		"app_secret": profile.AppSecret,
	})
	if err != nil {
		return "", err
	}

	body, httpErr := util.HTTPPost(
		strings.TrimSuffix(profile.Server, "/")+feishuTokenPath,
		profile.Insecure,
		payload,
		"",
		map[string]string{"Content-Type": feishuJSONContentType},
	)
	body, err = feishuCheckResponse(body, httpErr)
	if err != nil {
		return "", err
	}

	var tokenResponse struct {
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(body, &tokenResponse); err != nil {
		return "", fmt.Errorf("unable to parse Feishu token response: %w", err)
	}
	if tokenResponse.TenantAccessToken == "" {
		return "", errors.New("Feishu returned an empty tenant access token")
	}

	log.Debug().
		Str("provider", "Feishu").
		Int("expires_in", tokenResponse.Expire).
		Msg("Obtained Feishu tenant access token")
	entry.token = tokenResponse.TenantAccessToken
	entry.expiry = time.Now().Add(feishuTokenLifetime(tokenResponse.Expire))
	return entry.token, nil
}

// feishuTokenLifetime returns how long a token should be reused for.
// Feishu tokens live for 2 hours, and are reissued when less than 30 minutes remain.
func feishuTokenLifetime(expireSeconds int) time.Duration {
	lifetime := time.Duration(expireSeconds) * time.Second
	if remaining := lifetime - feishuTokenRefreshMargin; remaining > 0 {
		return remaining
	}
	return lifetime / 2
}

// feishuUploadImage uploads an image & returns its image key
func feishuUploadImage(profile models.Feishu, fileName string, image []byte) (string, error) {
	body, contentType, err := buildMultipartBody(
		map[string]string{"image_type": "message"}, "image", fileName, image)
	if err != nil {
		return "", err
	}
	response, err := feishuPost(profile, feishuImagePath, "", body, contentType)
	if err != nil {
		return "", err
	}
	// Uploaded resource keys are nested under `data`, unlike the flattened token response
	var imageResponse struct {
		Data struct {
			ImageKey string `json:"image_key"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response, &imageResponse); err != nil {
		return "", fmt.Errorf("unable to parse Feishu image response: %w", err)
	}
	if imageResponse.Data.ImageKey == "" {
		return "", fmt.Errorf("Feishu returned an empty image key: %v", string(response))
	}
	return imageResponse.Data.ImageKey, nil
}

// feishuUploadFile uploads an mp4 & returns its file key
func feishuUploadFile(profile models.Feishu, fileName string, clip []byte, durationMs int) (string, error) {
	fields := map[string]string{
		"file_type": "mp4",
		"file_name": fileName,
	}
	if durationMs > 0 {
		fields["duration"] = strconv.Itoa(durationMs)
	}
	body, contentType, err := buildMultipartBody(fields, "file", fileName, clip)
	if err != nil {
		return "", err
	}
	response, err := feishuPost(profile, feishuFilePath, "", body, contentType)
	if err != nil {
		return "", err
	}
	// Uploaded resource keys are nested under `data`, unlike the flattened token response
	var fileResponse struct {
		Data struct {
			FileKey string `json:"file_key"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response, &fileResponse); err != nil {
		return "", fmt.Errorf("unable to parse Feishu file response: %w", err)
	}
	if fileResponse.Data.FileKey == "" {
		return "", fmt.Errorf("Feishu returned an empty file key: %v", string(response))
	}
	return fileResponse.Data.FileKey, nil
}

// buildMultipartBody assembles a multipart/form-data body in memory.
// This is done rather than streaming so that util.HTTPPost can replay the body on retry.
func buildMultipartBody(fields map[string]string, fileField, fileName string, fileData []byte) ([]byte, string, error) {
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			return nil, "", err
		}
	}
	part, err := writer.CreateFormFile(fileField, fileName)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(fileData); err != nil {
		return nil, "", err
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

// ---------------------------------------------------------------------------
// Rich text message construction
// ---------------------------------------------------------------------------

type feishuPostNode struct {
	Tag      string `json:"tag"`
	Text     string `json:"text,omitempty"`
	ImageKey string `json:"image_key,omitempty"`
	FileKey  string `json:"file_key,omitempty"`
}

type feishuPostLocale struct {
	Title   string             `json:"title,omitempty"`
	Content [][]feishuPostNode `json:"content"`
}

type feishuMessageRequest struct {
	ReceiveID string `json:"receive_id"`
	MsgType   string `json:"msg_type"`
	Content   string `json:"content"`
}

// feishuSendPost sends a rich text (post) message to the configured chat
func feishuSendPost(profile models.Feishu, title string, paragraphs [][]feishuPostNode) error {
	payload, err := feishuBuildPostPayload(profile.ChatID, title, paragraphs)
	if err != nil {
		return err
	}
	log.Debug().
		Int("payload_bytes", len(payload)).
		Int("paragraphs", len(paragraphs)).
		Str("structure", feishuDescribePost(paragraphs)).
		Msg("Sending Feishu post")
	_, err = feishuPost(profile, feishuMessagePath, feishuMessageParams, payload, feishuJSONContentType)
	return err
}

// feishuDescribePost renders a post's shape for logging. Only node types, text
// lengths and key prefixes are recorded, so message contents stay out of the logs.
func feishuDescribePost(paragraphs [][]feishuPostNode) string {
	var parts []string
	for _, paragraph := range paragraphs {
		if len(paragraph) == 0 {
			parts = append(parts, "blank")
			continue
		}
		for _, node := range paragraph {
			switch node.Tag {
			case "img":
				parts = append(parts, "img("+keyPrefix(node.ImageKey)+")")
			case "media":
				parts = append(parts, "media(file="+keyPrefix(node.FileKey)+" cover="+keyPrefix(node.ImageKey)+")")
			default:
				parts = append(parts, fmt.Sprintf("%s(%dB)", node.Tag, len(node.Text)))
			}
		}
	}
	return strings.Join(parts, " | ")
}

func keyPrefix(key string) string {
	if key == "" {
		return "EMPTY"
	}
	if len(key) > 14 {
		return key[:14] + "…"
	}
	return key
}

// feishuBuildPostPayload assembles the request body for a rich text message.
// Feishu expects `content` to be a JSON encoded string, so the rich text is
// marshalled on its own and the outer marshal handles all escaping.
func feishuBuildPostPayload(chatID string, title string, paragraphs [][]feishuPostNode) ([]byte, error) {
	locale := feishuPostLocale{
		Title:   truncateRunes(strings.TrimSpace(title), feishuMaxTitleRunes),
		Content: paragraphs,
	}
	// Send both locales so the message renders regardless of client language
	content, err := json.Marshal(map[string]feishuPostLocale{"zh_cn": locale, "en_us": locale})
	if err != nil {
		return nil, err
	}
	return json.Marshal(feishuMessageRequest{
		ReceiveID: chatID,
		MsgType:   "post",
		Content:   string(content),
	})
}

// feishuTextParagraphs converts plain text into rich text paragraphs.
// Images & videos must each occupy a paragraph of their own, so text is split per line.
func feishuTextParagraphs(text string) [][]feishuPostNode {
	var paragraphs [][]feishuPostNode
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		paragraphs = append(paragraphs, []feishuPostNode{{Tag: "text", Text: line}})
	}
	return paragraphs
}

// ---------------------------------------------------------------------------
// Interactive card construction (Card JSON 2.0)
// ---------------------------------------------------------------------------

// feishuCard is the subset of Card JSON 2.0 used for static notifications.
type feishuCard struct {
	Schema string           `json:"schema"`
	Config feishuCardConfig `json:"config"`
	Header feishuCardHeader `json:"header"`
	Body   feishuCardBody   `json:"body"`
}

type feishuCardConfig struct {
	// Card JSON 2.0 only supports shared cards, which can be updated for every
	// recipient within 14 days. Health notices do not update cards today, but
	// keeping the flag explicit leaves that option open.
	UpdateMulti bool `json:"update_multi"`
	// Video cards cannot be forwarded, so they must opt out explicitly.
	EnableForward *bool `json:"enable_forward,omitempty"`
}

type feishuCardHeader struct {
	Title    feishuCardText  `json:"title"`
	Subtitle *feishuCardText `json:"subtitle,omitempty"`
	Template string          `json:"template"`
}

type feishuCardText struct {
	Tag     string `json:"tag"`
	Content string `json:"content"`
}

type feishuCardBody struct {
	Elements []feishuCardElement `json:"elements"`
}

type feishuCardElement struct {
	Tag       string           `json:"tag"`
	Content   string           `json:"content,omitempty"`
	ImgKey    string           `json:"img_key,omitempty"`
	Alt       *feishuCardText  `json:"alt,omitempty"`
	ScaleType string           `json:"scale_type,omitempty"`
	FileKey   string           `json:"file_key,omitempty"`
	Cover     *feishuCardCover `json:"cover,omitempty"`
	Fallback  any              `json:"fallback,omitempty"`
}

type feishuCardCover struct {
	ImgKey string `json:"img_key"`
}

// feishuCardField is one label/value row in a notice card.
type feishuCardField struct {
	Label string
	Value string
}

// feishuBuildCard assembles a Card JSON 2.0 message. Cards carrying video
// elements must opt out of forwarding, otherwise Feishu rejects them.
func feishuBuildCard(title, subtitle, template string, elements []feishuCardElement) feishuCard {
	config := feishuCardConfig{UpdateMulti: true}
	if slices.ContainsFunc(elements, func(element feishuCardElement) bool {
		return element.Tag == "video"
	}) {
		disabled := false
		config.EnableForward = &disabled
	}
	header := feishuCardHeader{
		Title: feishuCardText{
			Tag:     "plain_text",
			Content: truncateRunes(feishuSingleLine(title), feishuMaxTitleRunes),
		},
		Template: template,
	}
	if subtitle = feishuSingleLine(subtitle); subtitle != "" {
		header.Subtitle = &feishuCardText{
			Tag:     "plain_text",
			Content: truncateRunes(subtitle, feishuMaxTitleRunes),
		}
	}
	if header.Title.Content == "" {
		header.Title.Content = "Frigate Alert"
	}
	return feishuCard{
		Schema: "2.0",
		Config: config,
		Header: header,
		Body:   feishuCardBody{Elements: elements},
	}
}

// feishuBuildNoticeCard renders label/value rows as a static Card JSON 2.0
// message. Values are escaped so that camera names containing Markdown syntax
// cannot change the card layout.
func feishuBuildNoticeCard(title, template string, fields []feishuCardField) feishuCard {
	lines := make([]string, 0, len(fields))
	for _, field := range fields {
		lines = append(lines, fmt.Sprintf("**%s**：%s", field.Label, feishuEscapeMarkdown(field.Value)))
	}
	return feishuBuildCard(title, "", template, []feishuCardElement{{
		Tag:     "markdown",
		Content: strings.Join(lines, "<br>"),
	}})
}

// feishuBuildAlertCard renders an initial event alert as a card. The snapshot is
// passed as an image key which feishuSendAlert has already uploaded.
func feishuBuildAlertCard(title string, paragraphs [][]feishuPostNode, imageKey string) feishuCard {
	var elements []feishuCardElement
	if text := feishuPostText(paragraphs); text != "" {
		elements = append(elements, feishuCardMarkdown(text))
	}
	if imageKey != "" {
		elements = append(elements, feishuCardImage(imageKey, title))
	}
	return feishuBuildCard(title, "", "blue", elements)
}

// feishuBuildReviewCard renders review text, preview images and every video
// segment as one card. feishuBuildCard opts the card out of forwarding when a
// video is present.
func feishuBuildReviewCard(title, subtitle string, paragraphs [][]feishuPostNode,
	gifKeys []string, clips []feishuClip) feishuCard {
	var elements []feishuCardElement
	if text := feishuPostText(paragraphs); text != "" {
		elements = append(elements, feishuCardMarkdown(text))
	}
	for _, key := range gifKeys {
		elements = append(elements, feishuCardImage(key, "事件预览"))
	}
	merged := len(clips) > 0 && slices.ContainsFunc(clips, func(clip feishuClip) bool {
		return clip.camera != clips[0].camera
	})
	for i, clip := range clips {
		if clip.fileKey == "" {
			continue
		}
		if len(clips) > 1 || merged {
			elements = append(elements, feishuCardMarkdown(feishuClipCardLabel(clip, i+1, len(clips))))
		}
		elements = append(elements, feishuCardVideo(clip.fileKey, clip.coverKey))
	}
	if len(elements) == 0 {
		// A title-only GenAI description can leave no body content. Keep the card
		// valid with a short line rather than sending an empty body.
		elements = append(elements, feishuCardMarkdown("事件回顾"))
	}
	return feishuBuildCard(title, subtitle, "blue", elements)
}

// feishuClipCardLabel labels a video segment when a review carries more than one
// clip, or when the notification combines several cameras.
func feishuClipCardLabel(clip feishuClip, index, total int) string {
	camera := feishuCameraName(clip.camera)
	if camera == "" {
		camera = clip.camera
	}
	label := "▍" + camera
	if total > 1 {
		label += fmt.Sprintf("（%d/%d）", index, total)
	}
	return label
}

func feishuCardMarkdown(text string) feishuCardElement {
	return feishuCardElement{Tag: "markdown", Content: feishuMarkdownText(text)}
}

// feishuCardImage builds an image element. Card JSON 2.0 requires the alt text.
func feishuCardImage(imgKey, alt string) feishuCardElement {
	alt = feishuSingleLine(alt)
	if alt == "" {
		alt = "事件图片"
	}
	return feishuCardElement{
		Tag:       "img",
		ImgKey:    imgKey,
		Alt:       &feishuCardText{Tag: "plain_text", Content: alt},
		ScaleType: "fit_horizontal",
	}
}

// feishuCardVideo builds a video element. Older clients drop the video rather
// than showing an upgrade placeholder in the middle of the review card.
func feishuCardVideo(fileKey, coverKey string) feishuCardElement {
	video := feishuCardElement{Tag: "video", FileKey: fileKey, Fallback: "drop"}
	if coverKey != "" {
		video.Cover = &feishuCardCover{ImgKey: coverKey}
	}
	return video
}

// feishuPostText flattens the text nodes of rich text paragraphs, so the same
// rendered template can be used in a card. Image and video nodes are ignored.
func feishuPostText(paragraphs [][]feishuPostNode) string {
	var lines []string
	for _, paragraph := range paragraphs {
		var parts []string
		for _, node := range paragraph {
			if node.Tag == "text" && node.Text != "" {
				parts = append(parts, node.Text)
			}
		}
		if len(parts) > 0 {
			line := strings.Join(parts, "")
			if strings.TrimSpace(line) != "" {
				lines = append(lines, line)
			}
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// feishuMarkdownText escapes literal text for a card markdown element and turns
// line breaks into explicit <br> separators so they survive rendering.
func feishuMarkdownText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	escaped := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		escaped = append(escaped, feishuEscapeMarkdown(line))
	}
	return strings.Join(escaped, "<br>")
}

// feishuSingleLine keeps card titles to one line. Titles are plain text, so any
// Markdown or newlines in a custom title are not interpreted.
func feishuSingleLine(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if newline := strings.IndexByte(text, '\n'); newline >= 0 {
		text = text[:newline]
	}
	return strings.TrimSpace(text)
}

// feishuMarkdownEscaper escapes characters which Card Markdown treats as syntax.
// Camera names are user configuration, not Markdown, so they must render literally.
var feishuMarkdownEscaper = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	"*", "&#42;",
	"_", "&#95;",
	"~", "&#126;",
	"`", "&#96;",
	"[", "&#91;",
	"]", "&#93;",
	"(", "&#40;",
	")", "&#41;",
	"#", "&#35;",
	"!", "&#33;",
	"|", "&#124;",
	"\\", "&#92;",
	"\r", " ",
	"\n", " ",
)

func feishuEscapeMarkdown(input string) string {
	return feishuMarkdownEscaper.Replace(input)
}

// feishuCardRejected reports whether Feishu definitively rejected the card. Only
// then may the caller retry as a rich text message: an ambiguous transport error
// might mean the card was delivered already, and retrying would duplicate it.
func feishuCardRejected(err error) bool {
	var apiErr *feishuAPIError
	return errors.As(err, &apiErr) || errors.Is(err, errFeishuCardTooLarge)
}

// feishuSendCard sends an interactive card to the configured chat.
func feishuSendCard(profile models.Feishu, card feishuCard) error {
	_, err := feishuSendCardMessage(profile, card)
	return err
}

// feishuSendCardMessage sends a card and returns its message ID, which is needed
// to edit, recall or escalate the message later.
func feishuSendCardMessage(profile models.Feishu, card feishuCard) (string, error) {
	payload, err := feishuBuildCardPayload(profile.ChatID, card)
	if err != nil {
		return "", err
	}
	log.Debug().
		Int("payload_bytes", len(payload)).
		Str("schema", card.Schema).
		Str("header_template", card.Header.Template).
		Int("elements", len(card.Body.Elements)).
		Msg("Sending Feishu card")
	body, err := feishuPost(profile, feishuMessagePath, feishuMessageParams, payload, feishuJSONContentType)
	if err != nil {
		return "", err
	}
	var response struct {
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Data.MessageID == "" {
		log.Warn().
			Err(err).
			Msg("Feishu accepted the card but did not return a message ID")
		return "", nil
	}
	return response.Data.MessageID, nil
}

// feishuBuildCardPayload assembles the request body for an interactive card.
// Feishu expects `content` to be the card JSON encoded as a string, so the card
// is marshalled on its own and the outer marshal handles all escaping.
func feishuBuildCardPayload(chatID string, card feishuCard) ([]byte, error) {
	content, err := feishuBuildCardContent(card)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(feishuMessageRequest{
		ReceiveID: chatID,
		MsgType:   "interactive",
		Content:   string(content),
	})
	if err != nil {
		return nil, err
	}
	if len(payload) > feishuMaxCardBytes {
		return nil, fmt.Errorf("%w: %d bytes, above the %d byte limit", errFeishuCardTooLarge, len(payload), feishuMaxCardBytes)
	}
	return payload, nil
}

func feishuBuildCardContent(card feishuCard) ([]byte, error) {
	content, err := json.Marshal(card)
	if err != nil {
		return nil, err
	}
	if len(content) > feishuMaxCardBytes {
		return nil, fmt.Errorf("%w: %d bytes, above the %d byte limit", errFeishuCardTooLarge, len(content), feishuMaxCardBytes)
	}
	return content, nil
}

// feishuPatchCard replaces the content of a card which this app already sent.
func feishuPatchCard(profile models.Feishu, messageID string, card feishuCard) error {
	content, err := feishuBuildCardContent(card)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"content": string(content)})
	if err != nil {
		return err
	}
	path := feishuMessagePath + "/" + url.PathEscape(messageID)
	_, err = feishuPatch(profile, path, "", payload, feishuJSONContentType)
	return err
}

// feishuRecallMessage withdraws a message this app sent.
func feishuRecallMessage(profile models.Feishu, messageID string) error {
	if messageID == "" {
		return nil
	}
	path := feishuMessagePath + "/" + url.PathEscape(messageID)
	_, err := feishuDelete(profile, path, "", nil, feishuJSONContentType)
	return err
}

// feishuUrgentMessage escalates an existing message to the given users. Only the
// app-internal buzz is used; the group chat configuration must allow buzzing.
func feishuUrgentMessage(profile models.Feishu, messageID string, userIDs []string) error {
	if messageID == "" || len(userIDs) == 0 {
		return nil
	}
	if len(userIDs) > 200 {
		log.Warn().
			Int("users", len(userIDs)).
			Msg("Feishu urgent API accepts at most 200 recipients, truncating")
		userIDs = userIDs[:200]
	}
	payload, err := json.Marshal(map[string][]string{"user_id_list": userIDs})
	if err != nil {
		return err
	}
	path := feishuMessagePath + "/" + url.PathEscape(messageID) + "/urgent_app"
	body, err := feishuPatch(profile, path, "?user_id_type=open_id", payload, feishuJSONContentType)
	if err != nil {
		return err
	}
	var response struct {
		Data struct {
			InvalidUserIDs []string `json:"invalid_user_id_list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err == nil && len(response.Data.InvalidUserIDs) > 0 {
		log.Warn().
			Int("invalid_users", len(response.Data.InvalidUserIDs)).
			Msg("Feishu ignored urgent recipients which are not in the chat")
	}
	return nil
}

// feishuChatMembers returns the human members of a chat. The bot itself is not
// included by Feishu. Pagination is bounded so a malformed response cannot loop.
func feishuChatMembers(profile models.Feishu, chatID string) ([]string, error) {
	if chatID == "" {
		return nil, nil
	}
	var ids []string
	pageToken := ""
	for page := 0; page < 20; page++ {
		params := "?member_id_type=open_id&page_size=100"
		if pageToken != "" {
			params += "&page_token=" + url.QueryEscape(pageToken)
		}
		path := "/open-apis/im/v1/chats/" + url.PathEscape(chatID) + "/members"
		body, err := feishuGet(profile, path, params)
		if err != nil {
			return nil, err
		}
		var response struct {
			Data struct {
				Items []struct {
					MemberID string `json:"member_id"`
				} `json:"items"`
				HasMore   bool   `json:"has_more"`
				PageToken string `json:"page_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("unable to parse Feishu chat members: %w", err)
		}
		for _, item := range response.Data.Items {
			if item.MemberID != "" && !slices.Contains(ids, item.MemberID) {
				ids = append(ids, item.MemberID)
			}
		}
		if !response.Data.HasMore || response.Data.PageToken == "" {
			break
		}
		pageToken = response.Data.PageToken
	}
	return ids, nil
}

func truncateRunes(input string, limit int) string {
	runes := []rune(input)
	if len(runes) <= limit {
		return input
	}
	return string(runes[:limit])
}
