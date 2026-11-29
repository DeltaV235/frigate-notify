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
	info := feishuStageOne{
		ChatID:    chatID,
		Title:     title,
		Text:      text,
		Members:   []feishuStageOneMember{member},
		UpdatedAt: time.Now(),
	}
	if imageKey != "" {
		info.Images = []string{imageKey}
	}
	return info
}

func feishuStageOneLine(member feishuStageOneMember) string {
	name := member.CameraName
	if name == "" {
		name = member.Camera
	}
	var parts []string
	if strings.TrimSpace(member.Labels) != "" {
		parts = append(parts, "检测到 "+member.Labels)
	}
	if strings.TrimSpace(member.Zones) != "" {
		parts = append(parts, "区域："+member.Zones)
	}
	if strings.TrimSpace(member.Time) != "" {
		parts = append(parts, "时间："+member.Time)
	}
	if len(parts) == 0 {
		return name
	}
	return name + "：" + strings.Join(parts, "｜")
}

func feishuStageOneText(members []feishuStageOneMember) string {
	lines := make([]string, 0, len(members))
	for _, member := range members {
		if line := feishuStageOneLine(member); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func feishuSplitLabels(list string) []string {
	return splitList(strings.ReplaceAll(list, "、", ","))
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

// feishuBuildMergedStageOneCard renders one line and one snapshot per camera, so
// the merged card still identifies which camera saw what.
func feishuBuildMergedStageOneCard(info feishuStageOne) feishuCard {
	members := slices.Clone(info.Members)
	feishuSortStageOneMembers(members)
	var elements []feishuCardElement
	for _, member := range members {
		if line := feishuStageOneLine(member); line != "" {
			elements = append(elements, feishuCardMarkdown(line))
		}
		if member.ImageKey != "" {
			elements = append(elements, feishuCardImage(member.ImageKey, member.CameraName))
		}
	}
	if len(elements) == 0 {
		elements = append(elements, feishuCardMarkdown("事件告警"))
	}
	return feishuBuildCard(feishuStageOneTitle(members), "", "blue", elements)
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

// feishuMergeStageOne edits the newest initial card with every camera in the same
// area, then recalls the older cards. The newest card is the one which survives
// and which the review-end notification edits later.
func feishuMergeStageOne(profile models.Feishu, profileID int, event models.Event, info feishuStageOne) feishuStageOne {
	if info.MessageID == "" || event.Extra.ReviewID == "" || profile.MergeWindow <= 0 {
		return info
	}
	window := time.Duration(profile.MergeWindow) * time.Second
	keys := feishuZoneKeys(event.Camera, event.Zones)

	feishuStageOneMu.Lock()
	defer feishuStageOneMu.Unlock()

	// A concurrent alert may already have merged this review into another card.
	// Never overwrite that state with the older single-camera record.
	if state := feishuGetState(event.Extra.ReviewID); state != nil {
		if current, ok := state.StageOne(profileID); ok && current.MessageID != "" {
			if current.MessageID != info.MessageID || current.UpdatedAt.After(info.UpdatedAt) {
				return current
			}
		}
	}

	candidates := feishuStageOneCandidates(profileID, profile.ChatID, event, keys, window)
	if len(candidates) == 0 {
		return info
	}

	combined := cloneStageOne(info)
	seenMembers := make(map[string]bool)
	seenImages := make(map[string]bool)
	for _, member := range combined.Members {
		seenMembers[member.ReviewID+"|"+member.Camera] = true
	}
	for _, image := range combined.Images {
		seenImages[image] = true
	}
	var olderCards []string
	for _, candidate := range candidates {
		for _, member := range candidate.Members {
			key := member.ReviewID + "|" + member.Camera
			if !seenMembers[key] {
				seenMembers[key] = true
				combined.Members = append(combined.Members, member)
			}
		}
		for _, image := range candidate.Images {
			if image != "" && !seenImages[image] {
				seenImages[image] = true
				combined.Images = append(combined.Images, image)
			}
		}
		if candidate.MessageID != "" && candidate.MessageID != info.MessageID &&
			!slices.Contains(olderCards, candidate.MessageID) {
			olderCards = append(olderCards, candidate.MessageID)
		}
	}
	if len(combined.Members) < 2 {
		return info
	}

	feishuSortStageOneMembers(combined.Members)
	combined.Title = feishuStageOneTitle(combined.Members)
	combined.Text = feishuStageOneText(combined.Members)
	combined.UpdatedAt = time.Now()

	if err := feishuPatchCard(profile, info.MessageID, feishuBuildMergedStageOneCard(combined)); err != nil {
		log.Warn().
			Str("review_id", event.Extra.ReviewID).
			Err(err).
			Msg("Unable to merge the initial Feishu cards")
		return info
	}

	for _, messageID := range olderCards {
		if err := feishuRecallMessage(profile, messageID); err != nil {
			log.Warn().
				Str("message_id", messageID).
				Err(err).
				Msg("Unable to recall an older merged Feishu card")
		}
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
		Int("provider_id", profileID).
		Int("cameras", len(combined.Members)).
		Int("recalled", len(olderCards)).
		Msg("Merged the initial Feishu cards")
	return combined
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
// notification. The newest card is kept; the other card IDs are returned so they
// can be recalled after the edit succeeds.
func feishuCombineStageOnes(infos []feishuStageOne) (feishuStageOne, []string) {
	if len(infos) == 0 {
		return feishuStageOne{}, nil
	}
	base := cloneStageOne(infos[0])
	for _, info := range infos[1:] {
		if info.UpdatedAt.After(base.UpdatedAt) {
			base = cloneStageOne(info)
		}
	}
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
