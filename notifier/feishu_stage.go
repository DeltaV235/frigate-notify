package notifier

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/0x2142/frigate-notify/models"
)

// feishuStageOneMu serializes the read-modify-write of the initial card when
// several cameras alert at almost the same time.
var feishuStageOneMu sync.Mutex

func feishuStageOneMemberFromEvent(event models.Event, imageKey string) feishuStageOneMember {
	labels := event.Extra.FriendlyLabelList
	if strings.TrimSpace(labels) == "" {
		labels = event.Extra.LabelList
	}
	zones := event.Extra.FriendlyZoneList
	if strings.TrimSpace(zones) == "" {
		zones = event.Extra.ZoneList
	}
	cameraName := event.Extra.CameraName
	if cameraName == "" {
		cameraName = feishuCameraName(event.Camera)
	}
	return feishuStageOneMember{
		ReviewID:   event.Extra.ReviewID,
		Camera:     event.Camera,
		CameraName: cameraName,
		Labels:     labels,
		Zones:      zones,
		Time:       event.Extra.FormattedTime,
		ImageKey:   imageKey,
		StartTime:  event.StartTime,
	}
}

func feishuStageOneFromAlert(title, text, imageKey string, event models.Event, chatID string) feishuStageOne {
	member := feishuStageOneMemberFromEvent(event, imageKey)
	now := time.Now()
	info := feishuStageOne{
		ChatID:    chatID,
		Title:     title,
		Text:      text,
		Members:   []feishuStageOneMember{member},
		SentAt:    now,
		UpdatedAt: now,
	}
	if imageKey != "" {
		info.Images = []string{imageKey}
	}
	return info
}

func feishuSplitLabels(list string) []string {
	return splitList(strings.ReplaceAll(list, "、", ","))
}

func feishuStageOneText(members []feishuStageOneMember) string {
	var labels, zones []string
	var earliest *feishuStageOneMember
	for i := range members {
		member := &members[i]
		for _, label := range feishuSplitLabels(member.Labels) {
			if label != "" && !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
		for _, zone := range feishuSplitLabels(member.Zones) {
			if zone != "" && !slices.Contains(zones, zone) {
				zones = append(zones, zone)
			}
		}
		if earliest == nil || member.StartTime < earliest.StartTime {
			earliest = member
		}
	}
	var lines []string
	if len(labels) > 0 {
		lines = append(lines, "检测到："+strings.Join(labels, "、"))
	}
	if len(zones) > 0 {
		lines = append(lines, "区域："+strings.Join(zones, "、"))
	}
	if earliest != nil && strings.TrimSpace(earliest.Time) != "" {
		lines = append(lines, "时间："+earliest.Time)
	}
	return strings.Join(lines, "\n")
}

func feishuStageOneTitle(members []feishuStageOneMember) string {
	var cameras, labels []string
	for _, member := range members {
		name := member.CameraName
		if name == "" {
			name = member.Camera
		}
		if name != "" && !slices.Contains(cameras, name) {
			cameras = append(cameras, name)
		}
		for _, label := range feishuSplitLabels(member.Labels) {
			if label != "" && !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
	}
	title := strings.Join(cameras, " / ")
	if len(labels) > 0 {
		if title != "" {
			title += " · "
		}
		title += "检测到 " + strings.Join(labels, "、")
	}
	if title == "" {
		title = "Frigate Alert"
	}
	return title
}

func feishuSortStageOneMembers(members []feishuStageOneMember) {
	slices.SortFunc(members, func(a, b feishuStageOneMember) int {
		switch {
		case a.StartTime < b.StartTime:
			return -1
		case a.StartTime > b.StartTime:
			return 1
		default:
			return strings.Compare(a.ReviewID, b.ReviewID)
		}
	})
}

// feishuBuildStageOneCard renders the merged detection summary once, followed by
// every camera snapshot. Camera names are intentionally absent from the body.
func feishuBuildStageOneCard(title, text string, images []string) feishuCard {
	var elements []feishuCardElement
	if body := strings.TrimSpace(text); body != "" {
		elements = append(elements, feishuCardMarkdown(body))
	}
	for _, image := range images {
		if image != "" {
			elements = append(elements, feishuCardImage(image, "事件快照"))
		}
	}
	if len(elements) == 0 {
		elements = append(elements, feishuCardMarkdown("事件告警"))
	}
	return feishuBuildCard(title, "", "blue", elements)
}

func feishuBuildMergedStageOneCard(info feishuStageOne) feishuCard {
	text := info.Text
	if strings.TrimSpace(text) == "" {
		text = feishuStageOneText(info.Members)
	}
	return feishuBuildStageOneCard(info.Title, text, info.Images)
}

func feishuStageOneCandidates(profileID int, chatID string, event models.Event, keys []string, window time.Duration) []feishuStageOne {
	feishuMergeMu.Lock()
	records := make(map[string]feishuReviewRecord)
	for id, record := range feishuRecords {
		if id == event.Extra.ReviewID || record.camera == event.Camera || record.camera == "" {
			continue
		}
		if math.Abs(record.start-event.StartTime) > window.Seconds() {
			continue
		}
		if !feishuMergeSharesZone(feishuZoneKeysCached(record.camera, record.zones), keys) {
			continue
		}
		records[id] = *record
	}
	feishuMergeMu.Unlock()

	var candidates []feishuStageOne
	for id := range records {
		state := feishuGetState(id)
		if state == nil {
			continue
		}
		info, ok := state.StageOne(profileID)
		if !ok || info.MessageID == "" {
			continue
		}
		if info.ChatID != "" && chatID != "" && info.ChatID != chatID {
			continue
		}
		candidates = append(candidates, info)
	}
	return candidates
}

// feishuStageOneOldest returns the card which was sent first. A merged alert keeps
// editing that card, so the group's first message stays where the chat first saw it.
func feishuStageOneOldest(infos []feishuStageOne) feishuStageOne {
	oldest := infos[0]
	for _, info := range infos[1:] {
		if feishuStageOneSentBefore(info, oldest) {
			oldest = info
		}
	}
	return oldest
}

// feishuStageOneSentBefore reports whether a was posted before b. Records written
// without a send time fall back to when they were last touched.
func feishuStageOneSentBefore(a, b feishuStageOne) bool {
	if a.SentAt.IsZero() || b.SentAt.IsZero() {
		return a.UpdatedAt.Before(b.UpdatedAt)
	}
	return a.SentAt.Before(b.SentAt)
}

// feishuMergeStageOne folds another camera into the initial card, editing the card
// which was sent first instead of posting a second alert. No card is recalled: the
// group keeps one message, and the camera which fires later joins it.
//
// It reports whether the card was edited. When it was, the caller must not send an
// alert of its own - the message is already there and has just been updated.
func feishuMergeStageOne(profile models.Feishu, profileID int, event models.Event, info feishuStageOne) (feishuStageOne, bool) {
	if event.Extra.ReviewID == "" || profile.MergeWindow <= 0 {
		return info, false
	}
	window := time.Duration(profile.MergeWindow) * time.Second
	keys := feishuZoneKeys(event.Camera, event.Zones)

	feishuStageOneMu.Lock()
	defer feishuStageOneMu.Unlock()

	// A concurrent alert may have merged this review already. Hand back the card
	// recorded for it so that a retry does not post a duplicate message either.
	if state := feishuGetState(event.Extra.ReviewID); state != nil {
		if current, ok := state.StageOne(profileID); ok && current.MessageID != "" {
			return current, true
		}
	}

	candidates := feishuStageOneCandidates(profileID, profile.ChatID, event, keys, window)
	if len(candidates) == 0 {
		return info, false
	}

	// The first card is the one which survives, so it is the merge target. Every
	// camera which already alerted joins it, in case an earlier run left more than
	// one card behind.
	combined := cloneStageOne(feishuStageOneOldest(candidates))
	seenMembers := make(map[string]bool)
	seenImages := make(map[string]bool)
	for _, member := range combined.Members {
		seenMembers[member.ReviewID+"|"+member.Camera] = true
	}
	for _, image := range combined.Images {
		seenImages[image] = true
	}
	addMember := func(member feishuStageOneMember) {
		key := member.ReviewID + "|" + member.Camera
		if !seenMembers[key] {
			seenMembers[key] = true
			combined.Members = append(combined.Members, member)
		}
	}
	addImage := func(image string) {
		if image != "" && !seenImages[image] {
			seenImages[image] = true
			combined.Images = append(combined.Images, image)
		}
	}
	for _, candidate := range candidates {
		for _, member := range candidate.Members {
			addMember(member)
		}
		for _, image := range candidate.Images {
			addImage(image)
		}
	}
	for _, member := range info.Members {
		addMember(member)
	}
	for _, image := range info.Images {
		addImage(image)
	}
	if len(combined.Members) < 2 {
		return info, false
	}

	feishuSortStageOneMembers(combined.Members)
	combined.Title = feishuStageOneTitle(combined.Members)
	combined.Text = feishuStageOneText(combined.Members)
	combined.UpdatedAt = time.Now()

	if err := feishuPatchCard(profile, combined.MessageID, feishuBuildMergedStageOneCard(combined)); err != nil {
		log.Warn().
			Str("review_id", event.Extra.ReviewID).
			Str("message_id", combined.MessageID).
			Err(err).
			Msg("Unable to update the first Feishu card for a merged alert")
		return info, false
	}

	for _, member := range combined.Members {
		if state := feishuGetState(member.ReviewID); state != nil {
			state.SetStageOne(profileID, combined)
		}
	}
	if state := feishuGetState(event.Extra.ReviewID); state != nil {
		state.SetStageOne(profileID, combined)
	}

	log.Info().
		Str("review_id", event.Extra.ReviewID).
		Str("message_id", combined.MessageID).
		Int("provider_id", profileID).
		Int("cameras", len(combined.Members)).
		Msg("Updated the first Feishu card for a merged alert")
	return combined, true
}

func feishuStageOneInfos(reviews []models.Review, profileID int) []feishuStageOne {
	var infos []feishuStageOne
	for _, review := range reviews {
		state := feishuGetState(review.ID)
		if state == nil {
			continue
		}
		if info, ok := state.StageOne(profileID); ok {
			infos = append(infos, info)
		}
	}
	return infos
}

// feishuCombineStageOnes merges the initial-card records of every review in the
// notification. The card sent first is kept, so the review-end edit lands on the
// message the chat already has; any other card IDs are returned for recall.
func feishuCombineStageOnes(infos []feishuStageOne) (feishuStageOne, []string) {
	if len(infos) == 0 {
		return feishuStageOne{}, nil
	}
	base := cloneStageOne(feishuStageOneOldest(infos))
	seenMembers := make(map[string]bool)
	seenImages := make(map[string]bool)
	var members []feishuStageOneMember
	var images []string
	var cardIDs []string
	for _, info := range infos {
		if info.MessageID != "" && !slices.Contains(cardIDs, info.MessageID) {
			cardIDs = append(cardIDs, info.MessageID)
		}
		for _, member := range info.Members {
			key := member.ReviewID + "|" + member.Camera
			if !seenMembers[key] {
				seenMembers[key] = true
				members = append(members, member)
			}
		}
		for _, image := range info.Images {
			if image != "" && !seenImages[image] {
				seenImages[image] = true
				images = append(images, image)
			}
		}
	}
	if len(members) > 0 {
		feishuSortStageOneMembers(members)
		base.Members = members
		base.Title = feishuStageOneTitle(members)
		base.Text = feishuStageOneText(members)
	}
	base.Images = images
	var stale []string
	for _, id := range cardIDs {
		if id != base.MessageID {
			stale = append(stale, id)
		}
	}
	return base, stale
}

func feishuStageTwoStyle(description feishuDescription) (template, prefix string) {
	if description.ThreatLevel >= 2 {
		return "red", "🚨 高威胁 · "
	}
	if description.ThreatLevel >= 1 || len(description.OtherConcerns) > 0 {
		return "orange", "⚠️ 需人工审核 · "
	}
	return "blue", ""
}

// feishuStageTwoHeader moves the GenAI review title to the card's main title, so
// the card leads with what actually happened. The detection title from the
// initial alert becomes the subtitle, keeping the camera and label context.
// Threat level 1/2 (and other concerns) keep their escalation prefix in front
// of the main title. Without a GenAI title the initial title stays in place.
func feishuStageTwoHeader(stageTitle, reviewTitle, prefix string) (string, string) {
	stageTitle = strings.TrimSpace(stageTitle)
	reviewTitle = strings.TrimSpace(reviewTitle)
	if reviewTitle == "" {
		return prefix + stageTitle, ""
	}
	return prefix + reviewTitle, stageTitle
}

func feishuStageTwoBody(stage feishuStageOne, description feishuDescription, reviews []models.Review) string {
	var lines []string
	if text := strings.TrimSpace(stage.Text); text != "" {
		lines = append(lines, text)
	}
	start, end := feishuReviewWindow(reviews)
	if end > start {
		duration := time.Duration((end - start) * float64(time.Second))
		lines = append(lines, "持续时间："+feishuHumanDuration(duration))
	}
	if feishuDescriptionUseful(description) {
		lines = append(lines, fmt.Sprintf("置信度：%.0f%%", description.Confidence*100))
		detail := strings.TrimSpace(description.Summary)
		if detail == "" {
			detail = strings.TrimSpace(description.Scene)
		}
		if detail != "" {
			lines = append(lines, "AI 描述："+detail)
		}
		if len(description.OtherConcerns) > 0 {
			lines = append(lines, "其他关注："+strings.Join(description.OtherConcerns, "、"))
		}
	}
	return strings.Join(lines, "\n")
}

func feishuBuildStageTwoCard(title, subtitle, template, body string,
	stageImages, gifKeys []string, clips []feishuClip) feishuCard {
	var elements []feishuCardElement
	if text := strings.TrimSpace(body); text != "" {
		elements = append(elements, feishuCardMarkdown(text))
	}
	seenImages := make(map[string]bool)
	addImage := func(key, alt string) {
		if key == "" || seenImages[key] {
			return
		}
		seenImages[key] = true
		elements = append(elements, feishuCardImage(key, alt))
	}
	for _, key := range stageImages {
		addImage(key, "事件快照")
	}
	for _, key := range gifKeys {
		addImage(key, "事件预览")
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
		elements = append(elements, feishuCardMarkdown("事件回顾"))
	}
	return feishuBuildCard(title, subtitle, template, elements)
}
