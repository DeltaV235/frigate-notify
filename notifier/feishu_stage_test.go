package notifier

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0x2142/frigate-notify/models"
)

func TestFeishuStageOneOldest(t *testing.T) {
	base := time.Now()
	newest := feishuStageOne{MessageID: "om_new", SentAt: base}
	oldest := feishuStageOne{MessageID: "om_old", SentAt: base.Add(-time.Minute)}
	middle := feishuStageOne{MessageID: "om_mid", SentAt: base.Add(-30 * time.Second)}

	for _, tc := range []struct {
		name  string
		infos []feishuStageOne
		want  string
	}{
		{"single card", []feishuStageOne{newest}, "om_new"},
		{"keeps the earliest card", []feishuStageOne{newest, oldest, middle}, "om_old"},
		{"order does not matter", []feishuStageOne{middle, oldest, newest}, "om_old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := feishuStageOneOldest(tc.infos).MessageID; got != tc.want {
				t.Errorf("Expected %q, Got: %q", tc.want, got)
			}
		})
	}

	// Records written before SentAt existed still fall back to their last update
	legacy := []feishuStageOne{
		{MessageID: "om_late", UpdatedAt: base},
		{MessageID: "om_early", UpdatedAt: base.Add(-time.Minute)},
	}
	if got := feishuStageOneOldest(legacy).MessageID; got != "om_early" {
		t.Errorf("Expected the earliest legacy card, Got: %q", got)
	}
}

func TestFeishuMergeStageOneEditsFirstCard(t *testing.T) {
	InitFeishuCache()
	defer CloseFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	// Keep camera/zone name resolution local.
	feishuNameMu.Lock()
	previousZones, previousCameras, previousLoaded := feishuZoneNames, feishuCameraNames, feishuNamesLoaded
	feishuZoneNames = map[string]string{}
	feishuCameraNames = map[string]string{"cam_a": "后门", "cam_b": "前门", "cam_c": "车库"}
	feishuNamesLoaded = time.Now()
	feishuNameMu.Unlock()
	defer func() {
		feishuNameMu.Lock()
		feishuZoneNames, feishuCameraNames, feishuNamesLoaded = previousZones, previousCameras, previousLoaded
		feishuNameMu.Unlock()
	}()

	var mu sync.Mutex
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case feishuTokenPath:
			w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"t-stage","expire":7200}`))
		case "/open-apis/im/v1/messages/om_a":
			if r.Method != http.MethodPatch {
				t.Errorf("Expected PATCH, Got: %s", r.Method)
			}
			w.Write([]byte(`{"code":0,"msg":"ok"}`))
		case "/open-apis/im/v1/messages/om_c":
			t.Errorf("Expected only the first card to be edited, Got: %s %s", r.Method, r.URL.Path)
			w.Write([]byte(`{"code":0,"msg":"ok"}`))
		default:
			t.Errorf("Unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	profile := models.Feishu{Server: server.URL, AppID: "cli_stage", ChatID: "oc_test", MergeWindow: 15}
	now := time.Now()
	cards := map[string]feishuStageOne{
		"review-a": {
			MessageID: "om_a",
			ChatID:    "oc_test",
			Title:     "后门 · 检测到 人",
			Text:      "检测到：人｜区域：zone_a｜时间：10:00",
			Images:    []string{"img_a"},
			Members: []feishuStageOneMember{{
				ReviewID: "review-a", Camera: "cam_a", CameraName: "后门",
				Labels: "人", Zones: "zone_a", Time: "10:00", ImageKey: "img_a", StartTime: 98,
			}},
			SentAt:    now.Add(-20 * time.Second),
			UpdatedAt: now.Add(-20 * time.Second),
		},
		"review-c": {
			MessageID: "om_c",
			ChatID:    "oc_test",
			Title:     "车库 · 检测到 人",
			Text:      "检测到：人｜区域：zone_a｜时间：10:00",
			Images:    []string{"img_c"},
			Members: []feishuStageOneMember{{
				ReviewID: "review-c", Camera: "cam_c", CameraName: "车库",
				Labels: "人", Zones: "zone_a", Time: "10:00", ImageKey: "img_c", StartTime: 97,
			}},
			SentAt:    now.Add(-10 * time.Second),
			UpdatedAt: now.Add(-10 * time.Second),
		},
	}
	feishuMergeMu.Lock()
	for id, info := range cards {
		feishuRecords[id] = &feishuReviewRecord{
			camera: info.Members[0].Camera, zones: []string{"zone_a"},
			start: info.Members[0].StartTime, lastSeen: time.Now(),
		}
	}
	feishuMergeMu.Unlock()
	for id, info := range cards {
		state := feishuGetOrCreateState(id)
		if state == nil {
			t.Fatalf("%s state was not created", id)
		}
		state.SetStageOne(0, info)
	}

	event := models.Event{Camera: "cam_b", StartTime: 100, Zones: []string{"zone_a"}}
	event.Extra.ReviewID = "review-b"
	event.Extra.CameraName = "前门"
	event.Extra.FriendlyLabelList = "车"
	event.Extra.FriendlyZoneList = "zone_a"
	event.Extra.FormattedTime = "10:01"
	if state := feishuGetOrCreateState("review-b"); state == nil {
		t.Fatal("review-b state was not created")
	}
	newInfo := feishuStageOneFromAlert("前门 · 检测到 车", "检测到：车｜区域：zone_a｜时间：10:01", "img_b", event, "oc_test")

	combined, merged := feishuMergeStageOne(profile, 0, event, newInfo)
	if !merged {
		t.Fatal("Expected the new camera to join the first card")
	}
	if combined.MessageID != "om_a" {
		t.Errorf("Expected the first card to survive, Got: %v", combined.MessageID)
	}
	if !combined.SentAt.Equal(cards["review-a"].SentAt) {
		t.Errorf("Expected the first send time to be kept, Got: %v", combined.SentAt)
	}
	if len(combined.Members) != 3 || len(combined.Images) != 3 {
		t.Fatalf("Expected three cameras and three snapshots, Got: %+v", combined)
	}
	if !strings.Contains(combined.Title, "后门") || !strings.Contains(combined.Title, "前门") ||
		!strings.Contains(combined.Title, "车库") {
		t.Errorf("Unexpected merged title: %v", combined.Title)
	}
	for _, id := range []string{"review-a", "review-b", "review-c"} {
		state := feishuGetState(id)
		if state == nil {
			t.Fatalf("%s state disappeared", id)
		}
		info, ok := state.StageOne(0)
		if !ok || info.MessageID != "om_a" {
			t.Errorf("Expected %s to point at the first card, Got: %+v", id, info)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "PATCH /open-apis/im/v1/messages/om_a") {
		t.Errorf("Expected the first card to be edited, Got: %v", calls)
	}
	if strings.Contains(joined, "DELETE") {
		t.Errorf("Expected no card to be recalled, Got: %v", calls)
	}
	if strings.Contains(joined, "POST /open-apis/im/v1/messages") {
		t.Errorf("Expected no new alert to be posted, Got: %v", calls)
	}
}

func TestFeishuMergeStageOneSkipsWithoutPeer(t *testing.T) {
	InitFeishuCache()
	defer CloseFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	profile := models.Feishu{ChatID: "oc_test", MergeWindow: 15}
	event := models.Event{Camera: "cam_b", StartTime: 100, Zones: []string{"zone_a"}}
	event.Extra.ReviewID = "review-b"
	event.Extra.CameraName = "前门"
	info := feishuStageOneFromAlert("前门 · 检测到 人", "", "", event, "oc_test")

	// No other camera has alerted, so the caller has to post its own card
	combined, merged := feishuMergeStageOne(profile, 0, event, info)
	if merged {
		t.Error("Expected a lone camera to post its own card")
	}
	if combined.MessageID != "" {
		t.Errorf("Expected no card to be edited, Got: %v", combined.MessageID)
	}
}

func TestFeishuClipCardLabelKeepsFriendlyName(t *testing.T) {
	feishuNameMu.Lock()
	previousZones, previousCameras, previousLoaded := feishuZoneNames, feishuCameraNames, feishuNamesLoaded
	feishuZoneNames = map[string]string{}
	feishuCameraNames = map[string]string{"cam_a": "前门"}
	feishuNamesLoaded = time.Now()
	feishuNameMu.Unlock()
	defer func() {
		feishuNameMu.Lock()
		feishuZoneNames, feishuCameraNames, feishuNamesLoaded = previousZones, previousCameras, previousLoaded
		feishuNameMu.Unlock()
	}()

	if got := feishuClipCardLabel(feishuClip{camera: "cam_a"}, 2, 3); got != "▍前门 · 片段 2/3" {
		t.Errorf("Expected the friendly camera name, Got: %v", got)
	}
	if got := feishuClipCardLabel(feishuClip{camera: ""}, 1, 2); got != "▍片段 1/2" {
		t.Errorf("Expected a camera-less label, Got: %v", got)
	}
}

func TestFeishuStageOneTextMergesCameras(t *testing.T) {
	members := []feishuStageOneMember{
		{Camera: "cam_a", CameraName: "前门", Labels: "人", Zones: "zone_a", Time: "10:00", StartTime: 100},
		{Camera: "cam_b", CameraName: "后门", Labels: "人、车", Zones: "zone_b", Time: "10:01", StartTime: 101},
	}
	text := feishuStageOneText(members)
	expected := "检测到：人、车\n区域：zone_a、zone_b\n时间：10:00"
	if text != expected {
		t.Errorf("Expected: %q, Got: %q", expected, text)
	}
	if strings.Contains(text, "前门") || strings.Contains(text, "后门") {
		t.Errorf("Expected no camera names, Got: %v", text)
	}
}

func TestFeishuStageTwoStyleAndBody(t *testing.T) {
	stage := feishuStageOne{
		Title: "前门 / 后门 · 检测到 人",
		Text:  "检测到：人\n区域：zone_a、zone_b\n时间：10:00",
	}
	reviews := []models.Review{{ID: "a", StartTime: 100, EndTime: 175}}

	description := feishuDescription{
		Title: "两名人员在院内活动", Summary: "两名人员从侧门进入并穿过院子。",
		Confidence: 0.97, ThreatLevel: 1, OtherConcerns: []string{"侧门未关"},
	}
	template, prefix := feishuStageTwoStyle(description)
	if template != "orange" || prefix != "⚠️ 需人工审核 · " {
		t.Errorf("Unexpected level 1 style: %v %q", template, prefix)
	}
	body := feishuStageTwoBody(stage, description, reviews)
	for _, expected := range []string{"检测到：人", "区域：zone_a、zone_b", "时间：10:00", "持续时间：", "置信度：97%", "AI 描述：两名人员", "其他关注：侧门未关"} {
		if !strings.Contains(body, expected) {
			t.Errorf("Expected %q in body, Got: %v", expected, body)
		}
	}
	if strings.Contains(body, "前门") || strings.Contains(body, "后门") {
		t.Errorf("Expected no camera names in the body, Got: %v", body)
	}

	description.ThreatLevel = 2
	if template, prefix := feishuStageTwoStyle(description); template != "red" || prefix != "🚨 高威胁 · " {
		t.Errorf("Unexpected level 2 style: %v %q", template, prefix)
	}
	description.ThreatLevel = 0
	description.OtherConcerns = []string{"侧门未关"}
	if template, _ := feishuStageTwoStyle(description); template != "orange" {
		t.Errorf("Expected concerns to use orange, Got: %v", template)
	}

	emptyBody := feishuStageTwoBody(stage, feishuDescription{}, reviews)
	if strings.Contains(emptyBody, "置信度") || strings.Contains(emptyBody, "AI 描述") {
		t.Errorf("Expected no GenAI section without a description, Got: %v", emptyBody)
	}
}

func TestFeishuStageTwoHeader(t *testing.T) {
	const stageTitle = "前门 / 后门 · 检测到 人"
	cases := []struct {
		name          string
		reviewTitle   string
		threatLevel   int
		otherConcerns []string
		wantTitle     string
		wantSubtitle  string
	}{
		{
			name: "review title becomes the main title", reviewTitle: "两名人员在院内活动",
			wantTitle: "两名人员在院内活动", wantSubtitle: stageTitle,
		},
		{
			name: "level 1 keeps its prefix", reviewTitle: "两名人员在院内活动", threatLevel: 1,
			wantTitle: "⚠️ 需人工审核 · 两名人员在院内活动", wantSubtitle: stageTitle,
		},
		{
			name: "level 2 keeps its prefix", reviewTitle: "两名人员在院内活动", threatLevel: 2,
			wantTitle: "🚨 高威胁 · 两名人员在院内活动", wantSubtitle: stageTitle,
		},
		{
			name: "other concerns keep their prefix", reviewTitle: "两名人员在院内活动",
			otherConcerns: []string{"侧门未关"},
			wantTitle:     "⚠️ 需人工审核 · 两名人员在院内活动", wantSubtitle: stageTitle,
		},
		{
			name: "missing review title keeps the initial title", threatLevel: 2,
			wantTitle: "🚨 高威胁 · " + stageTitle,
		},
		{
			name: "blank review title keeps the initial title", reviewTitle: "  \n ",
			wantTitle: stageTitle,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			description := feishuDescription{
				Title: tc.reviewTitle, ThreatLevel: tc.threatLevel, OtherConcerns: tc.otherConcerns,
			}
			_, prefix := feishuStageTwoStyle(description)
			title, subtitle := feishuStageTwoHeader(stageTitle, description.Title, prefix)
			if title != tc.wantTitle {
				t.Errorf("Expected title %q, Got: %q", tc.wantTitle, title)
			}
			if subtitle != tc.wantSubtitle {
				t.Errorf("Expected subtitle %q, Got: %q", tc.wantSubtitle, subtitle)
			}
		})
	}
}

func TestFeishuBuildStageTwoCard(t *testing.T) {
	feishuNameMu.Lock()
	previousZones, previousCameras, previousLoaded := feishuZoneNames, feishuCameraNames, feishuNamesLoaded
	feishuZoneNames = map[string]string{}
	feishuCameraNames = map[string]string{"cam_a": "前门", "cam_b": "后门"}
	feishuNamesLoaded = time.Now()
	feishuNameMu.Unlock()
	defer func() {
		feishuNameMu.Lock()
		feishuZoneNames, feishuCameraNames, feishuNamesLoaded = previousZones, previousCameras, previousLoaded
		feishuNameMu.Unlock()
	}()

	clips := []feishuClip{
		{fileKey: "file_a", camera: "cam_a", coverKey: "cover_a"},
		{fileKey: "file_b", camera: "cam_b", coverKey: "cover_b"},
	}
	card := feishuBuildStageTwoCard("⚠️ 需人工审核 · 前门 / 后门 · 检测到 人",
		"两名人员在院内活动", "orange", "检测到：人\n置信度：97%",
		[]string{"img_snap"}, []string{"img_gif"}, clips)
	if card.Header.Template != "orange" || card.Header.Subtitle == nil ||
		card.Header.Subtitle.Content != "两名人员在院内活动" {
		t.Errorf("Unexpected header: %+v", card.Header)
	}
	if card.Config.EnableForward == nil || *card.Config.EnableForward {
		t.Error("Expected a video card to disable forwarding")
	}
	videos := 0
	images := 0
	for _, element := range card.Body.Elements {
		switch element.Tag {
		case "video":
			videos++
		case "img":
			images++
		}
	}
	if videos != 2 || images != 2 {
		t.Errorf("Expected 2 videos and 2 images, Got: videos=%d images=%d", videos, images)
	}
}

func TestFeishuChatMembersAndUrgent(t *testing.T) {
	var urgentBody map[string][]string
	var urgentPath string
	var urgentQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == feishuTokenPath:
			w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"t-urgent","expire":7200}`))
		case r.URL.Path == "/open-apis/im/v1/chats/oc_test/members":
			w.Write([]byte(`{"code":0,"data":{"items":[{"member_id":"ou_1"},{"member_id":"ou_2"}],"has_more":false}}`))
		case strings.HasSuffix(r.URL.Path, "/urgent_app"):
			urgentPath = r.URL.Path
			urgentQuery = r.URL.RawQuery
			json.NewDecoder(r.Body).Decode(&urgentBody)
			w.Write([]byte(`{"code":0,"msg":"ok","data":{"invalid_user_id_list":[]}}`))
		default:
			t.Errorf("Unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	profile := models.Feishu{Server: server.URL, AppID: "cli_urgent", ChatID: "oc_test"}
	users, err := feishuChatMembers(profile, "oc_test")
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0] != "ou_1" || users[1] != "ou_2" {
		t.Errorf("Unexpected members: %v", users)
	}
	if err := feishuUrgentMessage(profile, "om_test", users); err != nil {
		t.Fatal(err)
	}
	if urgentPath != "/open-apis/im/v1/messages/om_test/urgent_app" {
		t.Errorf("Unexpected urgent path: %v", urgentPath)
	}
	if !strings.Contains(urgentQuery, "user_id_type=open_id") {
		t.Errorf("Unexpected urgent query: %v", urgentQuery)
	}
	if len(urgentBody["user_id_list"]) != 2 {
		t.Errorf("Unexpected urgent body: %v", urgentBody)
	}
}

func TestFeishuSendAlertEditsFirstCardInsteadOfPosting(t *testing.T) {
	InitFeishuCache()
	defer CloseFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	feishuNameMu.Lock()
	previousZones, previousCameras, previousLoaded := feishuZoneNames, feishuCameraNames, feishuNamesLoaded
	feishuZoneNames = map[string]string{}
	feishuCameraNames = map[string]string{"cam_a": "后门", "cam_b": "前门"}
	feishuNamesLoaded = time.Now()
	feishuNameMu.Unlock()
	defer func() {
		feishuNameMu.Lock()
		feishuZoneNames, feishuCameraNames, feishuNamesLoaded = previousZones, previousCameras, previousLoaded
		feishuNameMu.Unlock()
	}()

	var mu sync.Mutex
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case feishuTokenPath:
			w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"t-stage","expire":7200}`))
		case "/open-apis/im/v1/messages/om_a":
			if r.Method != http.MethodPatch {
				t.Errorf("Expected PATCH, Got: %s", r.Method)
			}
			w.Write([]byte(`{"code":0,"msg":"ok"}`))
		case feishuMessagePath:
			t.Errorf("Expected no new alert to be posted, Got: %s %s", r.Method, r.URL.Path)
			w.Write([]byte(`{"code":0,"msg":"ok","data":{"message_id":"om_b"}}`))
		default:
			t.Errorf("Unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	// An inline template keeps the test independent of the templates embedded by main
	profile := models.Feishu{
		Server: server.URL, AppID: "cli_stage", ChatID: "oc_test",
		AlertCommon: models.AlertCommon{
			Template: "检测到 {{ .Extra.FriendlyLabelList }}，区域：{{ .Extra.FriendlyZoneList }}",
		},
		MergeWindow: 15, SendText: true,
	}
	first := feishuStageOne{
		MessageID: "om_a",
		ChatID:    "oc_test",
		Title:     "后门 · 检测到 人",
		Text:      "检测到：人｜区域：zone_a｜时间：10:00",
		Images:    []string{"img_a"},
		Members: []feishuStageOneMember{{
			ReviewID: "review-a", Camera: "cam_a", CameraName: "后门",
			Labels: "人", Zones: "zone_a", Time: "10:00", ImageKey: "img_a", StartTime: 99,
		}},
		SentAt:    time.Now().Add(-5 * time.Second),
		UpdatedAt: time.Now().Add(-5 * time.Second),
	}
	if state := feishuGetOrCreateState("review-a"); state == nil {
		t.Fatal("review-a state was not created")
	} else {
		state.SetStageOne(0, first)
	}
	feishuMergeMu.Lock()
	feishuRecords["review-a"] = &feishuReviewRecord{
		camera: "cam_a", zones: []string{"zone_a"}, start: 99, lastSeen: time.Now(),
	}
	feishuMergeMu.Unlock()

	event := models.Event{Camera: "cam_b", StartTime: 100, Zones: []string{"zone_a"}, Label: "person"}
	event.Extra.ReviewID = "review-b"
	event.Extra.LabelList = "person"
	event.Extra.FormattedTime = "10:01"
	if state := feishuGetOrCreateState("review-b"); state == nil {
		t.Fatal("review-b state was not created")
	}

	stageOne, err := feishuSendAlert(profile, 0, event, nil)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if stageOne.MessageID != "om_a" {
		t.Errorf("Expected the first card to be reused, Got: %v", stageOne.MessageID)
	}
	if len(stageOne.Members) != 2 {
		t.Errorf("Expected both cameras on the card, Got: %+v", stageOne.Members)
	}
	if state := feishuGetState("review-b"); state != nil {
		if info, ok := state.StageOne(0); !ok || info.MessageID != "om_a" {
			t.Errorf("Expected the new review to point at the first card, Got: %+v", info)
		}
	} else {
		t.Fatal("review-b state disappeared")
	}

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "PATCH /open-apis/im/v1/messages/om_a") {
		t.Errorf("Expected the first card to be edited, Got: %v", calls)
	}
	if strings.Contains(joined, "POST /open-apis/im/v1/messages") {
		t.Errorf("Expected no new alert to be posted, Got: %v", calls)
	}
}
