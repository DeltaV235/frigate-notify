package notifier

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
)

func TestBuildMultipartBody(t *testing.T) {
	fileData := []byte{0x89, 'P', 'N', 'G', 0x00, 0xFF, '\n', '"'}
	body, contentType, err := buildMultipartBody(
		map[string]string{"image_type": "message"}, "image", "snapshot.jpg", fileData)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatalf("Unable to parse content type: %v", err)
	}
	if mediaType != "multipart/form-data" {
		t.Errorf("Expected: multipart/form-data, Got: %v", mediaType)
	}

	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])

	// Plain fields come first
	part, err := reader.NextPart()
	if err != nil {
		t.Fatalf("Unable to read first part: %v", err)
	}
	if part.FormName() != "image_type" {
		t.Errorf("Expected: image_type, Got: %v", part.FormName())
	}
	value, _ := io.ReadAll(part)
	if string(value) != "message" {
		t.Errorf("Expected: message, Got: %v", string(value))
	}

	// Followed by the file
	part, err = reader.NextPart()
	if err != nil {
		t.Fatalf("Unable to read file part: %v", err)
	}
	if part.FormName() != "image" {
		t.Errorf("Expected: image, Got: %v", part.FormName())
	}
	if part.FileName() != "snapshot.jpg" {
		t.Errorf("Expected: snapshot.jpg, Got: %v", part.FileName())
	}
	content, _ := io.ReadAll(part)
	if !bytes.Equal(content, fileData) {
		t.Errorf("Expected: %v, Got: %v", fileData, content)
	}
}

func TestFeishuTokenLifetime(t *testing.T) {
	// Tokens are reused until 30 minutes before they expire
	result := feishuTokenLifetime(7200)
	expected := 90 * time.Minute
	if result != expected {
		t.Errorf("Expected: %v, Got: %v", expected, result)
	}

	// Very short lived tokens fall back to half of their lifetime
	result = feishuTokenLifetime(1000)
	expected = 500 * time.Second
	if result != expected {
		t.Errorf("Expected: %v, Got: %v", expected, result)
	}
}

func TestFeishuBuildPostPayload(t *testing.T) {
	text := "Detection at 2026-01-01\nCamera: \"Front\" <Door> 100% 🎉"
	paragraphs := [][]feishuPostNode{
		{{Tag: "text", Text: text}},
		{{Tag: "img", ImageKey: "img_v2_abcd"}},
		{{Tag: "media", FileKey: "file_v2_abcd", ImageKey: "img_v2_abcd"}},
	}

	payload, err := feishuBuildPostPayload("oc_test", "Frigate Alert", paragraphs)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// content must be sent as a JSON encoded string, never a nested object
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(payload, &raw); err != nil {
		t.Fatalf("Payload is not valid JSON: %v", err)
	}
	if len(raw["content"]) == 0 || raw["content"][0] != '"' {
		t.Errorf("Expected content to be encoded as a string, Got: %v", string(raw["content"]))
	}

	var message feishuMessageRequest
	if err := json.Unmarshal(payload, &message); err != nil {
		t.Fatalf("Unable to parse payload: %v", err)
	}
	if message.MsgType != "post" {
		t.Errorf("Expected: post, Got: %v", message.MsgType)
	}
	if message.ReceiveID != "oc_test" {
		t.Errorf("Expected: oc_test, Got: %v", message.ReceiveID)
	}

	var locales map[string]feishuPostLocale
	if err := json.Unmarshal([]byte(message.Content), &locales); err != nil {
		t.Fatalf("content is not a JSON encoded string: %v", err)
	}
	locale, ok := locales["zh_cn"]
	if !ok {
		t.Fatal("Expected a zh_cn locale")
	}
	if locale.Title != "Frigate Alert" {
		t.Errorf("Expected: Frigate Alert, Got: %v", locale.Title)
	}
	if len(locale.Content) != 3 {
		t.Fatalf("Expected: 3 paragraphs, Got: %v", len(locale.Content))
	}

	// Text must survive escaping byte for byte
	if locale.Content[0][0].Text != text {
		t.Errorf("Expected: %q, Got: %q", text, locale.Content[0][0].Text)
	}

	// Images & videos must each occupy a paragraph of their own
	if locale.Content[1][0].Tag != "img" || locale.Content[1][0].ImageKey != "img_v2_abcd" {
		t.Errorf("Expected an img paragraph, Got: %v", locale.Content[1][0])
	}
	if locale.Content[2][0].Tag != "media" || locale.Content[2][0].FileKey != "file_v2_abcd" {
		t.Errorf("Expected a media paragraph, Got: %v", locale.Content[2][0])
	}
}

func TestFeishuBuildPostPayloadOmitsEmptyTitle(t *testing.T) {
	// A captioned video message carries no post title: the client renders the title
	// above the content, so the caption line underneath would appear twice
	payload, err := feishuBuildPostPayload("oc_test", "", [][]feishuPostNode{
		{{Tag: "text", Text: "▍caption"}},
	})
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	var message feishuMessageRequest
	if err := json.Unmarshal(payload, &message); err != nil {
		t.Fatalf("Unable to parse payload: %v", err)
	}
	if strings.Contains(message.Content, `"title"`) {
		t.Errorf("Expected no title in the content, Got: %v", message.Content)
	}
}

func TestFeishuBuildCardPayload(t *testing.T) {
	card := feishuBuildNoticeCard("Frigate Alert", "red", []feishuCardField{
		{Label: "摄像头", Value: "前门"},
		{Label: "状态", Value: "持续不可用"},
	})

	payload, err := feishuBuildCardPayload("oc_test", card)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// content must be sent as a JSON encoded string, never a nested object
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(payload, &raw); err != nil {
		t.Fatalf("Payload is not valid JSON: %v", err)
	}
	if len(raw["content"]) == 0 || raw["content"][0] != '"' {
		t.Errorf("Expected content to be encoded as a string, Got: %v", string(raw["content"]))
	}

	var message feishuMessageRequest
	if err := json.Unmarshal(payload, &message); err != nil {
		t.Fatalf("Unable to parse payload: %v", err)
	}
	if message.MsgType != "interactive" {
		t.Errorf("Expected: interactive, Got: %v", message.MsgType)
	}
	if message.ReceiveID != "oc_test" {
		t.Errorf("Expected: oc_test, Got: %v", message.ReceiveID)
	}

	var decoded feishuCard
	if err := json.Unmarshal([]byte(message.Content), &decoded); err != nil {
		t.Fatalf("content is not a JSON encoded card: %v", err)
	}
	if decoded.Schema != "2.0" {
		t.Errorf("Expected schema 2.0, Got: %v", decoded.Schema)
	}
	if !decoded.Config.UpdateMulti {
		t.Error("Expected a shared card (update_multi=true)")
	}
	if decoded.Config.EnableForward != nil {
		t.Error("Expected forwarding to keep its default for a card without video")
	}
	if decoded.Header.Template != "red" {
		t.Errorf("Expected: red, Got: %v", decoded.Header.Template)
	}
	if decoded.Header.Title.Tag != "plain_text" || decoded.Header.Title.Content != "Frigate Alert" {
		t.Errorf("Unexpected title: %+v", decoded.Header.Title)
	}
	if len(decoded.Body.Elements) != 1 {
		t.Fatalf("Expected: 1 element, Got: %v", len(decoded.Body.Elements))
	}
	if decoded.Body.Elements[0].Tag != "markdown" ||
		!strings.Contains(decoded.Body.Elements[0].Content, "**摄像头**：前门") {
		t.Errorf("Unexpected fields element: %+v", decoded.Body.Elements[0])
	}
}

func TestFeishuBuildCardRejectsOversizedMessage(t *testing.T) {
	card := feishuBuildNoticeCard("Oversized", "red", []feishuCardField{
		{Label: "摄像头", Value: strings.Repeat("x", feishuMaxCardBytes)},
	})
	_, err := feishuBuildCardPayload("oc_test", card)
	if err == nil {
		t.Fatal("Expected an error for a card above the Feishu limit")
	}
	if !errors.Is(err, errFeishuCardTooLarge) {
		t.Errorf("Expected errFeishuCardTooLarge, Got: %v", err)
	}
}

func TestFeishuCardRejected(t *testing.T) {
	if !feishuCardRejected(&feishuAPIError{Code: 230099, Msg: "bad card"}) {
		t.Error("Expected a Feishu API error to allow a rich text fallback")
	}
	if !feishuCardRejected(errFeishuCardTooLarge) {
		t.Error("Expected an oversized card to allow a rich text fallback")
	}
	if feishuCardRejected(errors.New("connection reset")) {
		t.Error("Expected an ambiguous transport error to avoid a duplicate fallback")
	}
}

func TestFeishuBuildAlertCard(t *testing.T) {
	paragraphs := [][]feishuPostNode{
		{{Tag: "text", Text: "检测到 人\n时间：2026-11-28 22:30:00"}},
		feishuBlankParagraph(),
		{{Tag: "img", ImageKey: "img_v2_snapshot"}},
	}
	card := feishuBuildAlertCard("前门 · 检测到 人", paragraphs, "img_v2_snapshot")

	if card.Header.Template != "blue" {
		t.Errorf("Expected: blue, Got: %v", card.Header.Template)
	}
	if card.Header.Title.Content != "前门 · 检测到 人" {
		t.Errorf("Unexpected title: %v", card.Header.Title.Content)
	}
	if card.Header.Subtitle != nil {
		t.Errorf("Expected no subtitle, Got: %+v", card.Header.Subtitle)
	}
	if card.Config.EnableForward != nil {
		t.Error("Expected forwarding to keep its default for an alert without video")
	}
	if len(card.Body.Elements) != 2 {
		t.Fatalf("Expected: 2 elements, Got: %v", len(card.Body.Elements))
	}
	text := card.Body.Elements[0]
	if text.Tag != "markdown" || text.Content != "检测到 人<br>时间：2026-11-28 22:30:00" {
		t.Errorf("Unexpected text element: %+v", text)
	}
	image := card.Body.Elements[1]
	if image.Tag != "img" || image.ImgKey != "img_v2_snapshot" {
		t.Errorf("Unexpected image element: %+v", image)
	}
	if image.Alt == nil || image.Alt.Content != "前门 · 检测到 人" {
		t.Errorf("Unexpected image alt text: %+v", image.Alt)
	}
	if image.ScaleType != "fit_horizontal" {
		t.Errorf("Expected: fit_horizontal, Got: %v", image.ScaleType)
	}
	encoded, err := json.Marshal(card)
	if err != nil {
		t.Fatalf("Unable to marshal alert card: %v", err)
	}
	for _, expected := range []string{`"scale_type":"fit_horizontal"`, `"img_key":"img_v2_snapshot"`} {
		if !strings.Contains(string(encoded), expected) {
			t.Errorf("Expected %s in encoded card, Got: %s", expected, encoded)
		}
	}
}

func TestFeishuBuildReviewCard(t *testing.T) {
	// Seed the name cache, so labels do not reach out to Frigate
	feishuNameMu.Lock()
	previousZones, previousCameras, previousLoaded := feishuZoneNames, feishuCameraNames, feishuNamesLoaded
	feishuZoneNames = map[string]string{}
	feishuCameraNames = map[string]string{"cam_a": "前门", "cam_b": "后门"}
	feishuNamesLoaded = time.Now()
	feishuNameMu.Unlock()
	t.Cleanup(func() {
		feishuNameMu.Lock()
		feishuZoneNames, feishuCameraNames, feishuNamesLoaded = previousZones, previousCameras, previousLoaded
		feishuNameMu.Unlock()
	})

	paragraphs := [][]feishuPostNode{{{Tag: "text", Text: "有人经过"}}}
	gifKeys := []string{"img_v2_preview"}
	clips := []feishuClip{
		{fileKey: "file_v2_a", camera: "cam_a", coverKey: "img_v2_cover_a"},
		{fileKey: "file_v2_b", camera: "cam_b", coverKey: "img_v2_cover_b"},
	}
	card := feishuBuildReviewCard("前门 · 事件回顾", "有人经过", paragraphs, gifKeys, clips)

	if card.Header.Template != "blue" {
		t.Errorf("Expected: blue, Got: %v", card.Header.Template)
	}
	if card.Header.Title.Content != "前门 · 事件回顾" {
		t.Errorf("Unexpected title: %v", card.Header.Title.Content)
	}
	if card.Header.Subtitle == nil || card.Header.Subtitle.Content != "有人经过" {
		t.Errorf("Unexpected subtitle: %+v", card.Header.Subtitle)
	}
	if card.Config.EnableForward == nil || *card.Config.EnableForward {
		t.Error("Expected a video card to disable forwarding")
	}
	if len(card.Body.Elements) != 6 {
		t.Fatalf("Expected: 6 elements, Got: %v", len(card.Body.Elements))
	}
	if card.Body.Elements[0].Tag != "markdown" || card.Body.Elements[0].Content != "有人经过" {
		t.Errorf("Unexpected text element: %+v", card.Body.Elements[0])
	}
	preview := card.Body.Elements[1]
	if preview.Tag != "img" || preview.ImgKey != "img_v2_preview" || preview.Alt == nil || preview.Alt.Content != "事件预览" {
		t.Errorf("Unexpected preview element: %+v", preview)
	}
	if label := card.Body.Elements[2]; label.Tag != "markdown" ||
		!strings.Contains(label.Content, "前门") || !strings.Contains(label.Content, "1/2") {
		t.Errorf("Unexpected first clip label: %+v", label)
	}
	first := card.Body.Elements[3]
	if first.Tag != "video" || first.FileKey != "file_v2_a" || first.Fallback != "drop" {
		t.Errorf("Unexpected first video: %+v", first)
	}
	if first.Cover == nil || first.Cover.ImgKey != "img_v2_cover_a" {
		t.Errorf("Unexpected first video cover: %+v", first.Cover)
	}
	if label := card.Body.Elements[4]; label.Tag != "markdown" ||
		!strings.Contains(label.Content, "后门") || !strings.Contains(label.Content, "2/2") {
		t.Errorf("Unexpected second clip label: %+v", label)
	}
	second := card.Body.Elements[5]
	if second.Tag != "video" || second.FileKey != "file_v2_b" {
		t.Errorf("Unexpected second video: %+v", second)
	}
	if second.Cover == nil || second.Cover.ImgKey != "img_v2_cover_b" {
		t.Errorf("Unexpected second video cover: %+v", second.Cover)
	}
	encoded, err := json.Marshal(card)
	if err != nil {
		t.Fatalf("Unable to marshal review card: %v", err)
	}
	for _, expected := range []string{
		`"enable_forward":false`,
		`"fallback":"drop"`,
		`"file_key":"file_v2_a"`,
		`"img_key":"img_v2_cover_a"`,
	} {
		if !strings.Contains(string(encoded), expected) {
			t.Errorf("Expected %s in encoded card, Got: %s", expected, encoded)
		}
	}
}

func TestFeishuMarkdownText(t *testing.T) {
	input := "第一行\n第二行 *literal*\n\n第三行 [x](y)"
	expected := "第一行<br>第二行 &#42;literal&#42;<br>第三行 &#91;x&#93;&#40;y&#41;"
	if got := feishuMarkdownText(input); got != expected {
		t.Errorf("Expected: %v, Got: %v", expected, got)
	}
}

func TestFeishuPostText(t *testing.T) {
	paragraphs := [][]feishuPostNode{
		{{Tag: "text", Text: "第一行"}},
		{{Tag: "text", Text: " "}, {Tag: "img", ImageKey: "img_v2_ignored"}},
		{{Tag: "text", Text: "第二行"}},
	}
	if got := feishuPostText(paragraphs); got != "第一行\n第二行" {
		t.Errorf("Expected: %q, Got: %q", "第一行\n第二行", got)
	}
}

func TestFeishuEscapeMarkdown(t *testing.T) {
	input := "Front_Door & <Cam> *1* [x](y)\nnext"
	expected := "Front&#95;Door &amp; &lt;Cam&gt; &#42;1&#42; &#91;x&#93;&#40;y&#41; next"
	if got := feishuEscapeMarkdown(input); got != expected {
		t.Errorf("Expected: %v, Got: %v", expected, got)
	}
}

func TestFeishuSendCardUsesInteractiveMessage(t *testing.T) {
	received := make(chan feishuMessageRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case feishuTokenPath:
			w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"t-test","expire":7200}`))
		case feishuMessagePath:
			if got := r.URL.Query().Get("receive_id_type"); got != "chat_id" {
				t.Errorf("Expected: chat_id, Got: %v", got)
			}
			var request feishuMessageRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("Unable to parse message request: %v", err)
			}
			received <- request
			w.Write([]byte(`{"code":0,"msg":"ok","data":{"message_id":"om_test"}}`))
		default:
			t.Errorf("Unexpected request path: %v", r.URL.Path)
		}
	}))
	defer server.Close()

	profile := models.Feishu{
		Server:    server.URL,
		AppID:     "cli_card_test",
		AppSecret: "secret",
		ChatID:    "oc_test",
	}
	card := feishuBuildNoticeCard("Frigate Alert", "green", []feishuCardField{
		{Label: "摄像头", Value: "前门"},
	})
	messageID, err := feishuSendCardMessage(profile, card)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if messageID != "om_test" {
		t.Errorf("Expected: om_test, Got: %v", messageID)
	}
	var message feishuMessageRequest
	select {
	case message = <-received:
	default:
		t.Fatal("Message endpoint was not called")
	}
	if message.MsgType != "interactive" {
		t.Errorf("Expected: interactive, Got: %v", message.MsgType)
	}
	if message.ReceiveID != "oc_test" {
		t.Errorf("Expected: oc_test, Got: %v", message.ReceiveID)
	}

	var decoded feishuCard
	if err := json.Unmarshal([]byte(message.Content), &decoded); err != nil {
		t.Fatalf("content is not a JSON encoded card: %v", err)
	}
	if decoded.Header.Template != "green" {
		t.Errorf("Expected: green, Got: %v", decoded.Header.Template)
	}
}

func TestFeishuTextParagraphs(t *testing.T) {
	paragraphs := feishuTextParagraphs("Line one\n\nLine two\r\nLine three\n   \n")
	expected := 3
	if len(paragraphs) != expected {
		t.Fatalf("Expected: %v paragraph(s), Got: %v", expected, len(paragraphs))
	}
	for _, paragraph := range paragraphs {
		if len(paragraph) != 1 || paragraph[0].Tag != "text" {
			t.Errorf("Expected a single text node, Got: %v", paragraph)
		}
	}
	if paragraphs[0][0].Text != "Line one" {
		t.Errorf("Expected: Line one, Got: %v", paragraphs[0][0].Text)
	}
	if paragraphs[1][0].Text != "Line two" {
		t.Errorf("Expected: Line two, Got: %v", paragraphs[1][0].Text)
	}
}

func TestTruncateRunes(t *testing.T) {
	if result := truncateRunes("abcd", 10); result != "abcd" {
		t.Errorf("Expected: abcd, Got: %v", result)
	}
	// Multi-byte characters must be truncated cleanly
	if result := truncateRunes("日本語テスト", 3); result != "日本語" {
		t.Errorf("Expected: 日本語, Got: %v", result)
	}
}

func TestFeishuDescriptionEmpty(t *testing.T) {
	if !(feishuDescription{}).Empty() {
		t.Error("Expected an empty description to report empty")
	}
	if (feishuDescription{Summary: "Someone walked up"}).Empty() {
		t.Error("Expected a description with a summary to report non-empty")
	}
}

func TestFeishuReviewTextWithDescription(t *testing.T) {
	review := models.Review{ID: "review-1", Camera: "front_door", StartTime: 1700000000}
	description := feishuDescription{Title: "Person at door", Summary: "Someone walked up to the door."}

	links := feishuLinks{publicURL: "https://frigate.test"}
	event := feishuEventFromReviews([]models.Review{review}, links)
	paragraphs := feishuReviewText(event, description, models.Feishu{SendText: true})
	if len(paragraphs) != 1 {
		t.Fatalf("Expected: 1 paragraph, Got: %v", len(paragraphs))
	}
	if paragraphs[0][0].Tag != "text" || paragraphs[0][0].Text != "Someone walked up to the door." {
		t.Errorf("Expected only the summary, Got: %v", paragraphs[0][0])
	}
	payload, err := feishuBuildPostPayload("oc_test", feishuReviewPostTitle(models.Feishu{}, event, description), paragraphs)
	if err != nil {
		t.Fatalf("Unable to build review post: %v", err)
	}
	var message feishuMessageRequest
	if err := json.Unmarshal(payload, &message); err != nil {
		t.Fatalf("Unable to decode review post: %v", err)
	}
	var locales map[string]feishuPostLocale
	if err := json.Unmarshal([]byte(message.Content), &locales); err != nil {
		t.Fatalf("Unable to decode review content: %v", err)
	}
	if got := locales["zh_cn"].Title; got != "Front Door · 事件回顾\n▍Person at door" {
		t.Errorf("Expected the GenAI title on the next line of the post title, Got: %q", got)
	}
	// Frigate links are deliberately left out of Feishu messages
	for _, paragraph := range paragraphs {
		if strings.Contains(paragraph[0].Text, "http") {
			t.Errorf("Expected no links in the review text, Got: %v", paragraph[0].Text)
		}
	}
}

func TestFeishuReviewTextWithTitleOnly(t *testing.T) {
	event := models.Event{}
	paragraphs := feishuReviewText(event, feishuDescription{Title: "Person at door"}, models.Feishu{SendText: true})
	if len(paragraphs) != 1 || len(paragraphs[0]) != 1 || paragraphs[0][0].Text != " " {
		t.Errorf("Expected a blank post paragraph for a title-only description, Got: %v", paragraphs)
	}
}

func TestFeishuReviewPostTitle(t *testing.T) {
	event := models.Event{}
	event.Extra.CameraName = "Front Door"
	cases := []struct {
		name        string
		profile     models.Feishu
		description feishuDescription
		want        string
	}{
		{"GenAI title keeps review context", models.Feishu{}, feishuDescription{Title: "Person at door"}, "Front Door · 事件回顾\n▍Person at door"},
		{"GenAI title keeps configured context", models.Feishu{AlertCommon: models.AlertCommon{Title: "Custom title"}}, feishuDescription{Title: "Person at door"}, "Custom title\n▍Person at door"},
		{"timeout falls back to default", models.Feishu{}, feishuDescription{}, "Front Door · 事件回顾"},
		{"missing title falls back to configured", models.Feishu{AlertCommon: models.AlertCommon{Title: "Custom title"}}, feishuDescription{Summary: "Someone walked up."}, "Custom title"},
		{"blank title falls back to default", models.Feishu{}, feishuDescription{Title: "  \n "}, "Front Door · 事件回顾"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := feishuReviewPostTitle(tc.profile, event, tc.description); got != tc.want {
				t.Errorf("Expected %q, Got: %q", tc.want, got)
			}
		})
	}
}

func TestFeishuReviewHeaderFallback(t *testing.T) {
	review := models.Review{ID: "review-1", Camera: "front_door"}
	description := feishuDescription{Summary: "Someone walked up."}

	event := feishuEventFromReviews([]models.Review{review}, feishuLinks{})
	paragraphs := feishuReviewText(event, description, models.Feishu{SendText: true})
	if paragraphs[0][0].Text != "▍Front Door" {
		t.Errorf("Expected: ▍Front Door, Got: %v", paragraphs[0][0].Text)
	}
}

func TestFeishuReviewTextRespectsSendText(t *testing.T) {
	review := models.Review{ID: "review-1", Camera: "front_door"}
	description := feishuDescription{Title: "Person at door", Summary: "Someone walked up."}

	// A media-only profile must not receive review end text
	event := feishuEventFromReviews([]models.Review{review}, feishuLinks{})
	if paragraphs := feishuReviewText(event, description, models.Feishu{SendText: false}); paragraphs != nil {
		t.Errorf("Expected no paragraphs, Got: %v", paragraphs)
	}
}

func TestFeishuEventFromReviewSuppressesMissingSnapshotNotice(t *testing.T) {
	// Review end notifications carry the review's own media, so the shared templates
	// must not render their "No snapshot available" notice
	event := feishuEventFromReviews([]models.Review{{ID: "review-1", Camera: "front_door"}}, feishuLinks{publicURL: "https://frigate.test"})
	if !event.HasSnapshot || !event.HasClip {
		t.Error("Expected a review event to report snapshot & clip as available")
	}
	if event.Extra.ReviewID != "review-1" {
		t.Errorf("Expected: review-1, Got: %v", event.Extra.ReviewID)
	}
	if event.Extra.CameraName != "Front Door" {
		t.Errorf("Expected: Front Door, Got: %v", event.Extra.CameraName)
	}
	if event.Extra.ReviewLink != "https://frigate.test/review?id=review-1" {
		t.Errorf("Expected the review link, Got: %v", event.Extra.ReviewLink)
	}
}

func TestDescriptionTimeout(t *testing.T) {
	profiles := []models.Feishu{{GenAITimeout: 5}, {GenAITimeout: 30}, {GenAITimeout: 10}}

	// Only the notified profiles are considered
	if result := descriptionTimeout(profiles, []feishuTarget{{profileID: 0}, {profileID: 2}}); result != 10 {
		t.Errorf("Expected: 10, Got: %v", result)
	}
	// The longest wait wins
	if result := descriptionTimeout(profiles, []feishuTarget{{profileID: 0}, {profileID: 1}, {profileID: 2}}); result != 30 {
		t.Errorf("Expected: 30, Got: %v", result)
	}
	// No notified profiles means no wait
	if result := descriptionTimeout(profiles, nil); result != 0 {
		t.Errorf("Expected: 0, Got: %v", result)
	}
}

func TestFeishuClaimReviewWithoutReviewID(t *testing.T) {
	InitFeishuCache()

	// Without a review ID nothing is tracked, so repeat notifications still go out
	event := models.Event{}
	for i := 0; i < 3; i++ {
		if !feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, 0) {
			t.Errorf("Expected claim %v to succeed without a review ID", i)
		}
	}
}

func TestFeishuReviewState(t *testing.T) {
	InitFeishuCache()

	event := models.Event{}
	event.Extra.ReviewID = "review-state-test"

	if !feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, 0) {
		t.Error("Expected the first claim to succeed")
	}
	// A repeat notification for the same profile must be refused
	if feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, 0) {
		t.Error("Expected the claim to be refused while a notification is in flight")
	}
	// Other profiles are tracked independently
	if !feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, 1) {
		t.Error("Expected a claim for another profile to succeed")
	}

	feishuCompleteReview(event.Extra.ReviewID, 0, feishuStageOne{})
	state := feishuGetState(event.Extra.ReviewID)
	if state == nil {
		t.Fatal("Expected review state to exist")
	}
	alerted := state.Alerted()
	if len(alerted) != 1 || alerted[0].profileID != 0 {
		t.Errorf("Expected: profile 0, Got: %v", alerted)
	}
	if alerted[0].chatID != "oc_test" {
		t.Errorf("Expected: oc_test, Got: %v", alerted[0].chatID)
	}

	// Completing twice must not duplicate the entry
	feishuCompleteReview(event.Extra.ReviewID, 0, feishuStageOne{})
	if alerted = state.Alerted(); len(alerted) != 1 {
		t.Errorf("Expected: 1 alerted profile, Got: %v", alerted)
	}
	// Notified profiles stay blocked
	if feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, 0) {
		t.Error("Expected the claim to be refused for an already notified profile")
	}

	// A failed notification is released so a later review update can retry
	feishuFailReview(event.Extra.ReviewID, 1)
	if !feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, 1) {
		t.Error("Expected a claim to succeed after a failure")
	}

	feishuDeleteState(event.Extra.ReviewID)
	if feishuGetState(event.Extra.ReviewID) != nil {
		t.Error("Expected the review state to be removed")
	}
}

func TestFeishuReviewStateConcurrentClaims(t *testing.T) {
	InitFeishuCache()

	event := models.Event{}
	// Unique per run, since the cache outlives a single test pass
	event.Extra.ReviewID = fmt.Sprintf("review-concurrent-%v", time.Now().UnixNano())
	defer feishuDeleteState(event.Extra.ReviewID)

	var claims int32
	var waitgroup sync.WaitGroup
	for i := 0; i < 20; i++ {
		waitgroup.Add(1)
		go func() {
			defer waitgroup.Done()
			if feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, 0) {
				atomic.AddInt32(&claims, 1)
			}
		}()
	}
	waitgroup.Wait()

	expected := int32(1)
	if claims != expected {
		t.Errorf("Expected: %v successful claim(s), Got: %v", expected, claims)
	}
}

func TestFeishuCacheTeardown(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()

	event := models.Event{}
	event.Extra.ReviewID = "review-teardown-test"
	if !feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, 0) {
		t.Error("Expected the claim to succeed before teardown")
	}

	CloseFeishuCache()

	// Every cache access must degrade to a safe no-op once torn down
	if feishuGetState(event.Extra.ReviewID) != nil {
		t.Error("Expected no review state after teardown")
	}
	if !feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, 0) {
		t.Error("Expected claims to succeed without a cache")
	}
	feishuDeleteState(event.Extra.ReviewID)
	deleteCachedReviewDescription(event.Extra.ReviewID)
	if _, ok := getCachedReviewDescription(event.Extra.ReviewID); ok {
		t.Error("Expected no cached description after teardown")
	}
	CacheReviewDescription(models.Review{ID: event.Extra.ReviewID})
}

func TestFeishuCacheTeardownWhileInUse(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()

	event := models.Event{}
	event.Extra.ReviewID = "review-teardown-race"

	var waitgroup sync.WaitGroup
	for i := 0; i < 10; i++ {
		waitgroup.Add(1)
		go func(id int) {
			defer waitgroup.Done()
			for j := 0; j < 50; j++ {
				feishuClaimReview(event, models.Feishu{ChatID: "oc_test"}, id)
				feishuCompleteReview(event.Extra.ReviewID, id, feishuStageOne{})
				feishuDeleteState(event.Extra.ReviewID)
			}
		}(i)
	}

	// Tear the caches down while they are still being used.
	// otter documents that touching a closed cache is undefined, which is what the
	// cache lifetime lock prevents - run with -race to exercise it.
	CloseFeishuCache()
	waitgroup.Wait()

	InitFeishuCache()
	if state := feishuGetState(event.Extra.ReviewID); state != nil {
		t.Error("Expected a rebuilt cache to start empty")
	}
}

// feishuStubServer stands in for the Feishu API. Uploaded resource keys are nested
// under `data` while the token response is flattened - parsing the wrong level
// silently yields an empty key, which no amount of type checking would catch.
func feishuStubServer(t *testing.T, uploadPath, uploadResponse string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case feishuTokenPath:
			w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"t-test","expire":7200}`))
		case uploadPath:
			if got := r.Header.Get("Content-Type"); !strings.HasPrefix(got, "multipart/form-data") {
				t.Errorf("Expected a multipart content type, Got: %v", got)
			}
			if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer ") {
				t.Errorf("Expected a bearer token, Got: %v", got)
			}
			w.Write([]byte(uploadResponse))
		default:
			t.Errorf("Unexpected request path: %v", r.URL.Path)
		}
	}))
}

func TestFeishuUploadImageParsesNestedKey(t *testing.T) {
	server := feishuStubServer(t, feishuImagePath,
		`{"code":0,"msg":"success","data":{"image_key":"img_v2_abc"}}`)
	defer server.Close()

	profile := models.Feishu{Server: server.URL, AppID: "cli_test", AppSecret: "secret"}
	key, err := feishuUploadImage(profile, "snapshot.jpg", []byte("fake image bytes"))
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if key != "img_v2_abc" {
		t.Errorf("Expected: img_v2_abc, Got: %v", key)
	}
}

func TestFeishuUploadFileParsesNestedKey(t *testing.T) {
	server := feishuStubServer(t, feishuFilePath,
		`{"code":0,"msg":"success","data":{"file_key":"file_v2_abc"}}`)
	defer server.Close()

	profile := models.Feishu{Server: server.URL, AppID: "cli_test", AppSecret: "secret"}
	key, err := feishuUploadFile(profile, "clip.mp4", []byte("fake clip bytes"), 1000)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if key != "file_v2_abc" {
		t.Errorf("Expected: file_v2_abc, Got: %v", key)
	}
}

func TestFeishuUploadRejectsEmptyKey(t *testing.T) {
	// A success envelope with no key at the expected level must be an error, not a
	// silent empty string which would produce an unrenderable message
	server := feishuStubServer(t, feishuImagePath, `{"code":0,"msg":"success"}`)
	defer server.Close()

	profile := models.Feishu{Server: server.URL, AppID: "cli_test", AppSecret: "secret"}
	if _, err := feishuUploadImage(profile, "snapshot.jpg", []byte("fake image bytes")); err == nil {
		t.Error("Expected an error when no image key is returned")
	}
}

func TestFeishuUploadSurfacesAPIError(t *testing.T) {
	server := feishuStubServer(t, feishuImagePath, `{"code":230055,"msg":"upload type mismatch"}`)
	defer server.Close()

	profile := models.Feishu{Server: server.URL, AppID: "cli_test", AppSecret: "secret"}
	_, err := feishuUploadImage(profile, "snapshot.jpg", []byte("fake image bytes"))
	if err == nil {
		t.Fatal("Expected an error for a non-zero Feishu error code")
	}
	if !strings.Contains(err.Error(), "230055") {
		t.Errorf("Expected the Feishu error code in the message, Got: %v", err)
	}
}

func TestFeishuReviewMediaIsolatedPerApp(t *testing.T) {
	media := &feishuReviewMedia{}

	appA := models.Feishu{Server: "https://open.feishu.cn", AppID: "cli_aaa"}
	appB := models.Feishu{Server: "https://open.feishu.cn", AppID: "cli_bbb"}
	// Same app, different chat - uploaded keys belong to the app, so they are reusable
	appAOtherChat := models.Feishu{Server: "https://open.feishu.cn", AppID: "cli_aaa", ChatID: "oc_other"}
	// A different tenant is a different app even with the same app ID
	appLark := models.Feishu{Server: "https://open.larksuite.com", AppID: "cli_aaa"}

	a := media.forApp(appA)
	if a != media.forApp(appAOtherChat) {
		t.Error("Expected profiles of the same app to share uploaded media")
	}
	if a == media.forApp(appB) {
		t.Error("Expected different apps to keep separate uploaded media")
	}
	if a == media.forApp(appLark) {
		t.Error("Expected a different server to be treated as a separate app")
	}
}

func TestFeishuDispatchRefusedAfterShutdown(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()

	// Notifications are dispatched while running
	ran := make(chan struct{})
	if !feishuDispatch(func() { close(ran) }) {
		t.Error("Expected dispatch to succeed before shutdown")
	}
	<-ran

	CloseFeishuCache()

	// Once shutting down, new notifications are refused rather than racing the wait
	if feishuDispatch(func() { t.Error("Dispatched after shutdown") }) {
		t.Error("Expected dispatch to be refused after shutdown")
	}

	// Re-initializing makes the provider usable again
	InitFeishuCache()
	if !feishuDispatch(func() {}) {
		t.Error("Expected dispatch to succeed after re-initializing")
	}
}

// testGIFFrame is one complete image descriptor plus its pixel data
var testGIFFrame = []byte{
	0x2C,                                           // image descriptor
	0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, // left, top, width, height
	0x00,       // no local color table
	0x02,       // LZW minimum code size
	0x01, 0x00, // a single sub-block of one byte
	0x00, // sub-block terminator
}

// buildTestGIF assembles a minimal valid two frame GIF89a with a NETSCAPE loop block
func buildTestGIF() []byte {
	frame := testGIFFrame
	gif := []byte("GIF89a")
	gif = append(gif, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00) // logical screen descriptor
	gif = append(gif, 0x21, 0xFF, 0x0B)
	gif = append(gif, []byte("NETSCAPE2.0")...)
	gif = append(gif, 0x03, 0x01, 0x00, 0x00, 0x00) // loop forever
	gif = append(gif, frame...)
	gif = append(gif, frame...)
	return append(gif, 0x3B)
}

func TestRepeatGIF(t *testing.T) {
	original := buildTestGIF()

	// The repeated region is the two frames, so three passes adds two more copies of them
	repeated := repeatGIF(original, 3)
	expected := len(original) + 2*(2*len(testGIFFrame))
	if len(repeated) != expected {
		t.Errorf("Expected: %v bytes, Got: %v", expected, len(repeated))
	}
	if string(repeated[:6]) != "GIF89a" {
		t.Errorf("Expected the GIF header to be preserved, Got: %v", repeated[:6])
	}
	if repeated[len(repeated)-1] != 0x3B {
		t.Error("Expected the trailer to be kept")
	}
	// The loop block belongs outside the repeated region, so it appears exactly once
	if count := bytes.Count(repeated, []byte("NETSCAPE2.0")); count != 1 {
		t.Errorf("Expected: 1 NETSCAPE block, Got: %v", count)
	}
	// Six frames overall: two originals, three times over
	if count := bytes.Count(repeated, []byte{0x2C, 0x00, 0x00, 0x00, 0x00, 0x01}); count != 6 {
		t.Errorf("Expected: 6 frames, Got: %v", count)
	}
}

func TestRepeatGIFLeavesUnparsableInputAlone(t *testing.T) {
	// Repeating must never destroy an image that cannot be parsed
	notAGif := []byte("this is not a gif at all, but it is long enough")
	if result := repeatGIF(notAGif, 3); !bytes.Equal(result, notAGif) {
		t.Error("Expected non-GIF input to be returned unchanged")
	}
	truncated := append([]byte("GIF89a"), 0x01, 0x00)
	if result := repeatGIF(truncated, 3); !bytes.Equal(result, truncated) {
		t.Error("Expected truncated GIF input to be returned unchanged")
	}
	// A single pass is a no-op
	original := buildTestGIF()
	if result := repeatGIF(original, 1); !bytes.Equal(result, original) {
		t.Error("Expected a repeat count of 1 to be a no-op")
	}
}

func TestFeishuEnrichEvent(t *testing.T) {
	event := models.Event{Camera: "front_door", Zones: []string{"zone_a", "zone_b"}}
	event.Extra.LabelList = "person, car"
	event.Extra.SubLabelList = ""
	event.Extra.ZoneList = "zone_a, zone_b"

	profile := models.Feishu{LabelNames: map[string]string{"person": "人", "car": "车"}}
	enriched := feishuEnrichEvent(event, profile)

	if enriched.Extra.FriendlyLabelList != "人、车" {
		t.Errorf("Expected: 人、车, Got: %v", enriched.Extra.FriendlyLabelList)
	}
	// Frigate is not reachable in tests, so zone IDs are the documented fallback
	if enriched.Extra.FriendlyZoneList != "zone_a、zone_b" {
		t.Errorf("Expected the zone IDs as a fallback, Got: %v", enriched.Extra.FriendlyZoneList)
	}
}

func TestFeishuEnrichEventFallsBackToRawLabels(t *testing.T) {
	event := models.Event{Camera: "front_door"}
	event.Extra.LabelList = "bird"

	// No label_names configured - the raw Frigate label is shown
	enriched := feishuEnrichEvent(event, models.Feishu{})
	if enriched.Extra.FriendlyLabelList != "bird" {
		t.Errorf("Expected: bird, Got: %v", enriched.Extra.FriendlyLabelList)
	}
}

func TestFeishuEnrichEventAudioOnly(t *testing.T) {
	event := models.Event{Camera: "front_door"}
	event.Extra.Audio = "speech, scream"

	enriched := feishuEnrichEvent(event, models.Feishu{LabelNames: map[string]string{"speech": "说话"}})
	if enriched.Extra.FriendlyLabelList != "说话、scream" {
		t.Errorf("Expected: 说话、scream, Got: %v", enriched.Extra.FriendlyLabelList)
	}
}

func TestCheckAlertFiltersBlockLists(t *testing.T) {
	event := models.Event{
		Camera:       "front_door",
		Label:        "person",
		SubLabel:     "delivery_person",
		CurrentZones: []string{"driveway"},
	}
	events := []models.Event{event}
	provider := notifMeta{name: "feishu", index: 0}

	// A block list drops a matching event even when no allow list is configured
	if checkAlertFilters(events, models.AlertFilter{BlockSublabels: []string{"delivery_person"}}, provider) {
		t.Error("Expected a blocked sublabel to drop the notification")
	}
	if checkAlertFilters(events, models.AlertFilter{BlockLabels: []string{"person"}}, provider) {
		t.Error("Expected a blocked label to drop the notification")
	}
	if checkAlertFilters(events, models.AlertFilter{BlockCameras: []string{"front_door"}}, provider) {
		t.Error("Expected a blocked camera to drop the notification")
	}
	if checkAlertFilters(events, models.AlertFilter{BlockZones: []string{"driveway"}}, provider) {
		t.Error("Expected a blocked zone to drop the notification")
	}

	// Non-matching block lists leave the event alone
	if !checkAlertFilters(events, models.AlertFilter{BlockSublabels: []string{"someone_else"}}, provider) {
		t.Error("Expected an unrelated block list to allow the notification")
	}

	// A block wins over an allow list naming the same value
	filters := models.AlertFilter{
		Sublabels:      []string{"delivery_person"},
		BlockSublabels: []string{"delivery_person"},
	}
	if checkAlertFilters(events, filters, provider) {
		t.Error("Expected the block list to take precedence over the allow list")
	}
}

func TestCheckReviewBlockFilters(t *testing.T) {
	first := testReview("first", "front_door", []string{"driveway"}, 100, 130)
	first.Data.Objects = []string{"person"}
	first.Data.SubLabels = []string{"resident"}
	second := testReview("second", "garage", []string{"garage_zone"}, 105, 135)
	second.Data.Objects = []string{"car"}
	second.Data.SubLabels = []string{"delivery_person"}
	reviews := []models.Review{first, second}
	provider := notifMeta{name: "feishu", index: 0}

	for _, tc := range []struct {
		name    string
		filters models.AlertFilter
		want    bool
	}{
		{"no block", models.AlertFilter{}, true},
		{"unmatched block", models.AlertFilter{BlockZones: []string{"backyard"}}, true},
		{"blocked camera", models.AlertFilter{BlockCameras: []string{"garage"}}, false},
		{"blocked zone", models.AlertFilter{BlockZones: []string{"garage_zone"}}, false},
		{"blocked label", models.AlertFilter{BlockLabels: []string{"car"}}, false},
		{"blocked sublabel", models.AlertFilter{BlockSublabels: []string{"delivery_person"}}, false},
		{"block wins over allow", models.AlertFilter{Zones: []string{"garage_zone"}, BlockZones: []string{"garage_zone"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := checkReviewBlockFilters(reviews, tc.filters, provider); got != tc.want {
				t.Errorf("checkReviewBlockFilters() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFeishuWindowUsable(t *testing.T) {
	start := float64(1789743086)
	now := float64(time.Now().Unix())

	cases := []struct {
		name   string
		review models.Review
		want   bool
	}{
		{"normal window", models.Review{Camera: "cam", StartTime: start, EndTime: start + 60}, true},
		{"end_time still null", models.Review{Camera: "cam", StartTime: start, EndTime: 0}, false},
		{"end before start", models.Review{Camera: "cam", StartTime: start, EndTime: start - 10}, false},
		{"start_time missing", models.Review{Camera: "cam", StartTime: 0, EndTime: now}, false},
		{"no camera", models.Review{StartTime: start, EndTime: start + 60}, false},
		// Frigate uses sys.maxsize as a placeholder while an event is indefinite
		{"max-int sentinel", models.Review{Camera: "cam", StartTime: start, EndTime: float64(9223372036854775807)}, false},
		{"implausibly far future", models.Review{Camera: "cam", StartTime: start, EndTime: now + 48*3600}, false},
	}

	for _, c := range cases {
		if got := feishuWindowUsable(c.review); got != c.want {
			t.Errorf("%s: Expected %v, Got %v", c.name, c.want, got)
		}
	}
}

// testReview builds a review covering the given zones. An end of 0 means the review
// is still running, which is how Frigate reports it before it is finalised.
func testReview(id string, camera string, zones []string, start float64, end float64) models.Review {
	review := models.Review{ID: id, Camera: camera, StartTime: start, EndTime: end}
	review.Data.Zones = zones
	return review
}

// alertReview marks a review as having produced a Feishu alert, which is what makes it
// eligible to be merged
func alertReview(review models.Review) {
	state := feishuGetOrCreateState(review.ID)
	state.Claim(0, "oc_test")
	state.Complete(0)
}

func TestFeishuMergeSharesZone(t *testing.T) {
	keys := []string{"车库道路", "zone_a"}
	if !feishuMergeSharesZone([]string{"zone_b", "zone_a"}, keys) {
		t.Error("Expected a shared zone ID to match")
	}
	if !feishuMergeSharesZone([]string{"车库道路"}, keys) {
		t.Error("Expected a shared friendly name to match")
	}
	if feishuMergeSharesZone([]string{"zone_c"}, keys) {
		t.Error("Expected zones with nothing in common not to match")
	}
	if feishuMergeSharesZone(nil, keys) {
		t.Error("Expected a review without zones not to match")
	}
}

func TestFeishuZoneKeysFallBackToIDs(t *testing.T) {
	// Frigate is unreachable in tests, so the raw zone IDs are all that is available.
	// They are still enough to match two cameras using the same zone names.
	keys := feishuZoneKeys("front_door", []string{"zone_a", "zone_b", "zone_a"})
	if len(keys) != 2 {
		t.Fatalf("Expected 2 zone key(s), Got: %v", keys)
	}
	if !feishuMergeSharesZone([]string{"zone_b"}, keys) {
		t.Error("Expected the raw zone ID to be usable as a key")
	}
}

func TestFeishuMergeStartMatchesSameArea(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	anchor := testReview("area-b", "cam_b", []string{"zone_road"}, 100, 130)
	peer := testReview("area-a", "cam_a", []string{"zone_road"}, 95, 0)
	other := testReview("area-c", "cam_c", []string{"zone_gate"}, 95, 0)
	for _, review := range []models.Review{anchor, peer, other} {
		feishuTrackReview(review)
		alertReview(review)
	}

	session, created := feishuMergeReviewEnd(anchor, 15*time.Second)
	if session == nil {
		t.Fatal("Expected reviews watching the same zone to merge")
	}
	if !created {
		t.Error("Expected the review which ended first to start the session")
	}
	if len(session.member) != 2 {
		t.Fatalf("Expected 2 member(s), Got: %v", session.member)
	}
	if !session.member["area-a"] {
		t.Error("Expected the review sharing the zone to join")
	}
	if session.member["area-c"] {
		t.Error("Expected a review on another zone to stay out")
	}
	// The anchor is dropped from the registry so a later session cannot pull it in again
	if _, ok := feishuRecords["area-b"]; ok {
		t.Error("Expected the anchor to be released from the registry")
	}
}

func TestFeishuMergeStartDirectPeersOnly(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	// The review which ends first shares a zone with A, A shares another one with C -
	// but C has nothing in common with what ended first, so it must send on its own
	anchor := testReview("direct-b", "cam_b", []string{"zone_1"}, 100, 130)
	shared := testReview("direct-a", "cam_a", []string{"zone_1", "zone_2"}, 95, 0)
	other := testReview("direct-c", "cam_c", []string{"zone_2"}, 95, 0)
	for _, review := range []models.Review{anchor, shared, other} {
		feishuTrackReview(review)
		alertReview(review)
	}

	session, _ := feishuMergeReviewEnd(anchor, 15*time.Second)
	if session == nil {
		t.Fatal("Expected the directly matching review to merge")
	}
	if session.member["direct-c"] {
		t.Error("Expected merging to stay with direct matches only")
	}
}

func TestFeishuMergeStartRequiresOverlap(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	anchor := testReview("overlap-b", "cam_b", []string{"zone_road"}, 100, 130)
	// Starts after the first review already ended, so it is part of another event
	later := testReview("overlap-a", "cam_a", []string{"zone_road"}, 140, 0)
	for _, review := range []models.Review{anchor, later} {
		feishuTrackReview(review)
		alertReview(review)
	}

	if session, _ := feishuMergeReviewEnd(anchor, 15*time.Second); session != nil {
		t.Errorf("Expected reviews which do not overlap in time not to merge, Got: %v", session.member)
	}
}

func TestFeishuMergeStartIgnoresSameCamera(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	// Two reviews on one camera are separate events, however much they overlap
	anchor := testReview("samecam-b", "cam_a", []string{"zone_road"}, 100, 130)
	other := testReview("samecam-a", "cam_a", []string{"zone_road"}, 95, 0)
	for _, review := range []models.Review{anchor, other} {
		feishuTrackReview(review)
		alertReview(review)
	}

	if session, _ := feishuMergeReviewEnd(anchor, 15*time.Second); session != nil {
		t.Error("Expected two reviews from one camera not to merge")
	}
}

func TestFeishuMergeStartIgnoresReviewsWithoutAlerts(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	anchor := testReview("noalert-b", "cam_b", []string{"zone_road"}, 100, 130)
	// Tracked, but filtered out before any alert was sent - it has no media to contribute
	filtered := testReview("noalert-a", "cam_a", []string{"zone_road"}, 95, 0)
	feishuTrackReview(anchor)
	alertReview(anchor)
	feishuTrackReview(filtered)

	if session, _ := feishuMergeReviewEnd(anchor, 15*time.Second); session != nil {
		t.Error("Expected a review which never alerted not to be merged")
	}
}

func TestFeishuMergeReviewEndJoinsExistingSession(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	anchor := testReview("join-b", "cam_b", []string{"zone_road"}, 100, 130)
	peer := testReview("join-a", "cam_a", []string{"zone_road"}, 95, 0)
	for _, review := range []models.Review{anchor, peer} {
		feishuTrackReview(review)
		alertReview(review)
	}

	session, created := feishuMergeReviewEnd(anchor, 15*time.Second)
	if session == nil || !created {
		t.Fatal("Expected the review which ended first to start a session")
	}

	// The other camera ends while the session is still waiting
	joined, created := feishuMergeReviewEnd(peer, 15*time.Second)
	if joined != session {
		t.Error("Expected the second review to join the session waiting for it")
	}
	if created {
		t.Error("Expected joining a session not to start another one")
	}

	// A repeated end message must not add the review a second time
	if _, created := feishuMergeReviewEnd(peer, 15*time.Second); created {
		t.Error("Expected a repeated end not to start another session")
	}
	if len(session.ended) != 2 {
		t.Errorf("Expected 2 ended review(s), Got: %v", len(session.ended))
	}
}

func TestFeishuMergeLateReviewStillSends(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()
	feishuMergeReset()
	defer feishuMergeReset()

	anchor := testReview("late-b", "cam_b", []string{"zone_road"}, 100, 130)
	late := testReview("late-a", "cam_a", []string{"zone_road"}, 95, 0)
	other := testReview("late-c", "cam_c", []string{"zone_gate"}, 95, 0)
	for _, review := range []models.Review{anchor, late, other} {
		feishuTrackReview(review)
		alertReview(review)
	}

	// The window expires while the other camera is still running, so the session sends
	// without it
	session, _ := feishuMergeReviewEnd(anchor, 15*time.Second)
	if session == nil {
		t.Fatal("Expected a session to be created for the first review to end")
	}
	reviews, sent := session.close()
	feishuMergeFinish(session, sent)
	if len(reviews) != 1 {
		t.Fatalf("Expected only the review which ended in time to be sent, Got: %v", len(reviews))
	}

	// Leaving the session reference behind would report the review as handled and drop
	// its notification entirely
	recovered, created := feishuMergeReviewEnd(late, 15*time.Second)
	if recovered != nil && !created {
		t.Fatal("Expected a review which missed its session to be sent on its own")
	}
}

func TestFeishuMergeDeadlineNotExtended(t *testing.T) {
	session := &feishuMergeSession{
		anchor:   "anchor",
		member:   map[string]bool{"anchor": true, "member": true},
		ended:    map[string]models.Review{"anchor": testReview("anchor", "cam_a", nil, 100, 130)},
		sent:     map[string]bool{},
		deadline: time.Now().Add(5 * time.Second),
		wake:     make(chan struct{}, 1),
	}
	deadline := session.deadline

	// A member arriving cannot push the wait out - the promise is "at most merge_window",
	// and a busy area would otherwise keep postponing its own notifications
	session.offer(testReview("member", "cam_b", nil, 95, 128))
	if !session.deadline.Equal(deadline) {
		t.Errorf("Expected the deadline to stay put, Got: %v", session.deadline)
	}
}

func TestFeishuMergeGCDropsStaleRecords(t *testing.T) {
	feishuMergeReset()
	defer feishuMergeReset()

	feishuMergeMu.Lock()
	feishuRecords["stale"] = &feishuReviewRecord{
		camera:   "cam_a",
		start:    100,
		lastSeen: time.Now().Add(-2 * feishuMergeRecordTTL),
	}
	feishuRecords["fresh"] = &feishuReviewRecord{camera: "cam_b", start: 100, lastSeen: time.Now()}
	// A review an open session is still waiting for must survive, however long it runs
	feishuRecords["held"] = &feishuReviewRecord{
		camera:   "cam_c",
		start:    100,
		lastSeen: time.Now().Add(-2 * feishuMergeRecordTTL),
	}
	feishuSessions["held"] = &feishuMergeSession{anchor: "held", wake: make(chan struct{}, 1)}

	feishuMergeGC()
	feishuMergeMu.Unlock()

	// A lost `end` message must not make every later review wait for the same camera
	if _, ok := feishuRecords["stale"]; ok {
		t.Error("Expected a review which never ended to be dropped")
	}
	if _, ok := feishuRecords["fresh"]; !ok {
		t.Error("Expected a recent review to be kept")
	}
	if _, ok := feishuRecords["held"]; !ok {
		t.Error("Expected a review an open session is waiting for to be kept")
	}
}

func TestFeishuMergeOfferOutcomes(t *testing.T) {
	session := &feishuMergeSession{
		anchor: "anchor",
		member: map[string]bool{"anchor": true, "member": true},
		ended:  map[string]models.Review{"anchor": testReview("anchor", "cam_a", nil, 100, 130)},
		sent:   map[string]bool{},
		wake:   make(chan struct{}, 1),
	}

	// A review which was not expected is never taken into a frozen member set
	if join := session.offer(testReview("stranger", "cam_c", nil, 100, 130)); join != feishuMergeMissedBoat {
		t.Error("Expected a review outside the member set to be turned away")
	}
	// An expected member joins while the session is still open
	if join := session.offer(testReview("member", "cam_b", nil, 95, 128)); join != feishuMergeJoined {
		t.Error("Expected an expected member to join")
	}

	reviews, _ := session.close()
	if len(reviews) != 2 {
		t.Fatalf("Expected 2 review(s) to be sent, Got: %v", len(reviews))
	}
	// Leaving a member out means it has to send on its own, not be dropped silently
	if join := session.offer(testReview("late", "cam_d", nil, 100, 130)); join != feishuMergeMissedBoat {
		t.Error("Expected a late review to be told to send on its own")
	}
	// A repeated end message must never send the same media twice
	if join := session.offer(testReview("member", "cam_b", nil, 95, 128)); join != feishuMergeAlreadySent {
		t.Error("Expected a repeated end to be recognised as already sent")
	}
}

func TestFeishuMergeCollectOrdersAnchorFirst(t *testing.T) {
	session := &feishuMergeSession{
		anchor: "anchor",
		member: map[string]bool{"anchor": true, "second": true, "third": true},
		ended: map[string]models.Review{
			// The anchor is not the earliest by end time here, to prove it leads on its
			// own merit - its description is the one which describes the whole event
			"anchor": testReview("anchor", "cam_a", nil, 100, 140),
			"third":  testReview("third", "cam_c", nil, 100, 150),
			"second": testReview("second", "cam_b", nil, 100, 120),
		},
		sent: map[string]bool{},
		wake: make(chan struct{}, 1),
	}

	reviews := session.collectLocked()
	if reviews[0].ID != "anchor" {
		t.Errorf("Expected the review which ended first to lead, Got: %v", reviews[0].ID)
	}
	if reviews[1].ID != "second" || reviews[2].ID != "third" {
		t.Errorf("Expected the rest ordered by end time, Got: %v, %v", reviews[1].ID, reviews[2].ID)
	}
}

func TestFeishuMergeWindowFollowsProfiles(t *testing.T) {
	InitFeishuCache()
	defer InitFeishuCache()

	original := config.ConfigData.Alerts.Feishu
	defer func() { config.ConfigData.Alerts.Feishu = original }()

	// Only profiles which were actually alerted for the review get a say in the wait
	single := testReview("window-single", "cam_a", nil, 100, 130)
	alertReview(single)
	defer feishuDeleteState(single.ID)

	both := testReview("window-both", "cam_b", nil, 100, 130)
	state := feishuGetOrCreateState(both.ID)
	state.Claim(0, "oc_a")
	state.Complete(0)
	state.Claim(1, "oc_b")
	state.Complete(1)
	defer feishuDeleteState(both.ID)

	config.ConfigData.Alerts.Feishu = []models.Feishu{{MergeWindow: -1}, {MergeWindow: 30}}
	if window := feishuMergeWindow(single.ID); window != 0 {
		t.Errorf("Expected a negative window to disable merging, Got: %v", window)
	}
	if window := feishuMergeWindow(both.ID); window != 30*time.Second {
		t.Errorf("Expected the longest configured window, Got: %v", window)
	}
}

func TestFeishuExtraCamerasFollowTheAlertingCamera(t *testing.T) {
	profile := models.Feishu{ExtraCameras: map[string][]string{
		"cam_a": {"cam_b", "cam_c", ""},
		"cam_x": {"cam_b"},
	}}
	members := []models.Review{
		testReview("extra-1", "cam_a", nil, 100, 130),
		testReview("extra-2", "cam_c", nil, 100, 130),
	}

	// Only cam_a's angles apply, and cam_c is already part of the message
	cameras := feishuExtraCameras(profile, members)
	if len(cameras) != 1 || cameras[0] != "cam_b" {
		t.Errorf("Expected only cam_b to be attached, Got: %v", cameras)
	}

	// A camera with no configured angles pulls in nothing of its own
	lonely := []models.Review{testReview("extra-3", "cam_z", nil, 100, 130)}
	if cameras := feishuExtraCameras(profile, lonely); len(cameras) != 0 {
		t.Errorf("Expected no angles for an unconfigured camera, Got: %v", cameras)
	}
	if cameras := feishuExtraCameras(models.Feishu{}, members); len(cameras) != 0 {
		t.Errorf("Expected no angles when none are configured, Got: %v", cameras)
	}
}

func TestFeishuExtraCamerasMergedMembersUnion(t *testing.T) {
	profile := models.Feishu{ExtraCameras: map[string][]string{
		"cam_a": {"cam_x", "cam_y"},
		"cam_b": {"cam_y", "cam_z"},
	}}
	members := []models.Review{
		testReview("union-1", "cam_a", nil, 100, 130),
		testReview("union-2", "cam_b", nil, 100, 130),
	}

	// A merged notification carries the angles of every camera in it, without repeats
	cameras := feishuExtraCameras(profile, members)
	if len(cameras) != 3 {
		t.Fatalf("Expected 3 angle(s), Got: %v", cameras)
	}
	for _, want := range []string{"cam_x", "cam_y", "cam_z"} {
		if !slices.Contains(cameras, want) {
			t.Errorf("Expected %v to be attached, Got: %v", want, cameras)
		}
	}
}

func TestFeishuClipCaption(t *testing.T) {
	clip := feishuClip{camera: "cam_xiaomi_se"}
	description := feishuDescription{Title: "男子取走泡沫箱"}

	// A merged notification names the camera as well, or the segments cannot be told apart
	if got := feishuClipCaption(clip, description, 2, 5, true); got != "▍男子取走泡沫箱 · Cam Xiaomi Se（2/5）" {
		t.Errorf("Expected the title and camera, Got: %v", got)
	}
	// One camera keeps just the description of the event
	if got := feishuClipCaption(clip, description, 2, 3, false); got != "▍男子取走泡沫箱（2/3）" {
		t.Errorf("Expected the title alone, Got: %v", got)
	}
	// Without a GenAI title the camera is all there is to show
	if got := feishuClipCaption(clip, feishuDescription{}, 3, 3, false); got != "▍Cam Xiaomi Se（3/3）" {
		t.Errorf("Expected the camera as a fallback, Got: %v", got)
	}
}

func TestFeishuCameraNamePrefersFriendlyName(t *testing.T) {
	// Seed the cache, so resolving a name does not reach out to Frigate
	feishuNameMu.Lock()
	feishuZoneNames = map[string]string{}
	feishuCameraNames = map[string]string{"cam_hikvision_04": "车库"}
	feishuNamesLoaded = time.Now()
	feishuNameMu.Unlock()
	defer func() {
		feishuNameMu.Lock()
		feishuZoneNames, feishuCameraNames = nil, nil
		feishuNamesLoaded = time.Time{}
		feishuNameMu.Unlock()
	}()

	if got := feishuCameraName("cam_hikvision_04"); got != "车库" {
		t.Errorf("Expected the Frigate friendly name, Got: %v", got)
	}
	// A camera without one falls back to its internal name, tidied up
	if got := feishuCameraName("cam_unknown"); got != "Cam Unknown" {
		t.Errorf("Expected a tidied internal name, Got: %v", got)
	}
	if got := feishuCameraName(""); got != "" {
		t.Errorf("Expected an empty name, Got: %v", got)
	}
}

func TestFeishuEnrichReviewEventCoversEveryCamera(t *testing.T) {
	reviews := []models.Review{
		testReview("enrich-1", "cam_a", []string{"zone_a"}, 100, 130),
		testReview("enrich-2", "cam_b", []string{"zone_b"}, 100, 130),
	}
	event := feishuEventFromReviews(reviews, feishuLinks{})
	enriched := feishuEnrichReviewEvent(event, models.Feishu{}, reviews)

	// Every camera's zones have to resolve. Looking them up as one merged set would
	// only ever find the zones of the camera the event was built from.
	if enriched.Extra.FriendlyZoneList != "zone_a、zone_b" {
		t.Errorf("Expected both cameras' zones, Got: %v", enriched.Extra.FriendlyZoneList)
	}
	if enriched.Extra.CameraName != "Cam A / Cam B" {
		t.Errorf("Expected both camera names, Got: %v", enriched.Extra.CameraName)
	}
	if enriched.Extra.EventLink == "" {
		t.Error("Expected the event link to be preserved")
	}
}

func TestFeishuEnrichReviewEventFillsTemplateFields(t *testing.T) {
	// The default template is rendered only from the friendly lists, so a review end
	// notification which skips enrichment renders a blank first line
	reviews := []models.Review{testReview("tpl-1", "front_door", []string{"zone_a"}, 100, 130)}
	reviews[0].Data.Objects = []string{"person"}

	event := feishuEventFromReviews(reviews, feishuLinks{})
	if event.Extra.FriendlyLabelList != "" || event.Extra.FriendlyZoneList != "" {
		t.Fatal("Expected a raw review event to carry no friendly names yet")
	}

	profile := models.Feishu{LabelNames: map[string]string{"person": "人"}}
	enriched := feishuEnrichReviewEvent(event, profile, reviews)
	if enriched.Extra.FriendlyLabelList != "人" {
		t.Errorf("Expected: 人, Got: %v", enriched.Extra.FriendlyLabelList)
	}
	if enriched.Extra.FriendlyZoneList != "zone_a" {
		t.Errorf("Expected: zone_a, Got: %v", enriched.Extra.FriendlyZoneList)
	}
}

func TestFeishuReviewWindowSpansEveryReview(t *testing.T) {
	reviews := []models.Review{
		testReview("review-1", "cam_a", nil, 120, 150),
		testReview("review-2", "cam_b", nil, 95, 130),
		testReview("review-3", "cam_c", nil, 110, 170),
	}
	start, end := feishuReviewWindow(reviews)
	if start != 95 || end != 170 {
		t.Errorf("Expected the window to span 95-170, Got: %v-%v", start, end)
	}
	if start, end := feishuReviewWindow(nil); start != 0 || end != 0 {
		t.Errorf("Expected an empty window with no reviews, Got: %v-%v", start, end)
	}
}
