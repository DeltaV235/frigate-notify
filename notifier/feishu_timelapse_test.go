package notifier

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0x2142/frigate-notify/models"
)

func TestFeishuTimelapseRetryBackoffAndDeadline(t *testing.T) {
	failedAt := time.Date(2026, time.September, 29, 18, 0, 0, 0, time.UTC)
	day := "2026-09-29"
	var retry feishuTimelapseRetry
	for index, minutes := range []int{1, 2, 4, 8, 10, 10, 10} {
		retry = retry.next(day, failedAt)
		wantDelay := time.Duration(minutes) * time.Minute
		if delay := retry.after.Sub(failedAt); delay != wantDelay {
			t.Fatalf("failure %d: delay = %s, want %s", index+1, delay, wantDelay)
		}
		if retry.attempts != index+1 {
			t.Fatalf("failure %d: attempt count = %d", index+1, retry.attempts)
		}
		if retry.ready(day, retry.after.Add(-time.Nanosecond)) {
			t.Fatalf("failure %d: retry became ready before its deadline", index+1)
		}
		if !retry.ready(day, retry.after) {
			t.Fatalf("failure %d: retry is not ready at its deadline", index+1)
		}
		// Each export can itself take several minutes. Backoff must start at
		// failure, rather than at the previous attempt's start or deadline.
		failedAt = retry.after.Add(3 * time.Minute)
	}
}

func TestFeishuTimelapseRetryNewDueDayBypassesAndResetsBackoff(t *testing.T) {
	failedAt := time.Date(2026, time.September, 29, 17, 59, 0, 0, time.UTC)
	var retry feishuTimelapseRetry
	for attempt := 0; attempt < 6; attempt++ {
		retry = retry.next("2026-09-28", failedAt)
	}
	if retry.ready("2026-09-28", failedAt) {
		t.Fatal("failed catch-up should still be waiting")
	}
	if !retry.ready("2026-09-29", failedAt) {
		t.Fatal("newly due day was blocked by the older catch-up's backoff")
	}
	retry = retry.next("2026-09-29", failedAt)
	if retry.attempts != 1 || retry.after.Sub(failedAt) != time.Minute {
		t.Fatalf("new day did not reset retry history: %+v", retry)
	}
}

func TestCalculateFeishuTimelapseWindowCustomAcrossMidnight(t *testing.T) {
	originalLocal := time.Local
	time.Local = time.FixedZone("test", 8*60*60)
	defer func() { time.Local = originalLocal }()

	day := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.Local)
	profile := models.Feishu{}
	task := models.Timelapse{Camera: "garden", Trigger: "05:00", Period: "custom", Start: "20:00", End: "06:00"}
	window, err := calculateFeishuTimelapseWindow(profile, task, day)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := window.start.Format("2006-01-02 15:04"), "2026-01-02 20:00"; got != want {
		t.Fatalf("start = %s, want %s", got, want)
	}
	if got, want := window.end.Format("2006-01-02 15:04"), "2026-01-03 06:00"; got != want {
		t.Fatalf("end = %s, want %s", got, want)
	}
	if !window.due.Equal(window.end) {
		t.Fatalf("due = %s, want range end %s", window.due, window.end)
	}
}

func TestCalculateFeishuTimelapseWindowDaylightSaving(t *testing.T) {
	originalLocal := time.Local
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("timezone database unavailable: %v", err)
	}
	time.Local = location
	defer func() { time.Local = originalLocal }()

	day := time.Date(2026, time.March, 8, 0, 0, 0, 0, location)
	task := models.Timelapse{Trigger: "03:30", Period: "custom", Start: "01:00", End: "04:00"}
	window, err := calculateFeishuTimelapseWindow(models.Feishu{}, task, day)
	if err != nil {
		t.Fatal(err)
	}
	if window.start.Hour() != 1 || window.end.Hour() != 4 || window.start.Location() != location || window.end.Location() != location {
		t.Fatalf("DST window lost local wall-clock boundaries: start=%s end=%s", window.start, window.end)
	}
	if window.due.Hour() != 4 || !window.due.Equal(window.end) {
		t.Fatalf("trigger before range end should be delayed to 04:00, got %s", window.due)
	}
}

func TestSolarTimeForSanFrancisco(t *testing.T) {
	originalLocal := time.Local
	location, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skipf("timezone database unavailable: %v", err)
	}
	time.Local = location
	defer func() { time.Local = originalLocal }()

	day := time.Date(2026, time.June, 21, 0, 0, 0, 0, location)
	sunrise, ok := solarTime(day, 37.7749, -122.4194, true)
	if !ok {
		t.Fatal("sunrise calculation failed")
	}
	sunset, ok := solarTime(day, 37.7749, -122.4194, false)
	if !ok {
		t.Fatal("sunset calculation failed")
	}
	if sunrise.Hour() < 5 || sunrise.Hour() > 7 || sunset.Hour() < 19 || sunset.Hour() > 21 || !sunset.After(sunrise) {
		t.Fatalf("unexpected San Francisco solar times: sunrise=%s sunset=%s", sunrise, sunset)
	}
}

func TestSolarTimeShanghaiStaysOnRequestedLocalDate(t *testing.T) {
	originalLocal := time.Local
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("timezone database unavailable: %v", err)
	}
	time.Local = location
	defer func() { time.Local = originalLocal }()

	day := time.Date(2026, time.September, 24, 0, 0, 0, 0, location)
	sunrise, ok := solarTime(day, 31.100305, 121.014970, true)
	if !ok {
		t.Fatal("sunrise calculation failed")
	}
	sunset, ok := solarTime(day, 31.100305, 121.014970, false)
	if !ok {
		t.Fatal("sunset calculation failed")
	}
	if sunrise.Format("2006-01-02") != "2026-09-24" || sunset.Format("2006-01-02") != "2026-09-24" ||
		sunrise.Hour() != 5 || sunset.Hour() != 17 || !sunset.After(sunrise) {
		t.Fatalf("unexpected Shanghai solar times: sunrise=%s sunset=%s", sunrise, sunset)
	}
	profile := models.Feishu{Latitude: ptrFloat64(31.100305), Longitude: ptrFloat64(121.014970)}
	window, err := calculateFeishuTimelapseWindow(profile, models.Timelapse{Trigger: "sunset", Period: "sunrise_sunset"}, day)
	if err != nil || !window.end.After(window.start) {
		t.Fatalf("invalid Shanghai daylight window: window=%+v error=%v", window, err)
	}
}

func ptrFloat64(value float64) *float64 { return &value }

func TestTimelapseFFmpegArgsStayWithinDesignedEnvelope(t *testing.T) {
	var previousRate int
	for attempt := 0; attempt < feishuTimelapseMaxTries; attempt++ {
		args, duration := timelapseFFmpegArgs(24*time.Hour, attempt)
		if duration > feishuTimelapseDefaultDuration || strings.Contains(args, "scale=") || !strings.Contains(args, "-r 15") || !strings.Contains(args, "-c:v libx264") || !strings.Contains(args, "-an") {
			t.Fatalf("unexpected encoding settings at attempt %d: duration=%s args=%s", attempt, duration, args)
		}
		parts := strings.SplitN(args, "-maxrate ", 2)
		if len(parts) != 2 {
			t.Fatalf("maxrate missing from args %q", args)
		}
		rateText := strings.SplitN(parts[1], "k", 2)[0]
		rate, err := strconv.Atoi(rateText)
		if err != nil {
			t.Fatalf("invalid maxrate in args %q: %v", args, err)
		}
		if attempt > 0 && rate >= previousRate {
			t.Fatalf("retry %d bitrate %d did not decrease from %d", attempt, rate, previousRate)
		}
		previousRate = rate
	}
}

func TestTimelapseFrameSampling(t *testing.T) {
	task := models.Timelapse{FPS: 15, FrameSampling: "auto"}
	if got := timelapseFrameSampling(task, 12*time.Hour, 30*time.Second); got != "keyframes" {
		t.Fatalf("long range sampling = %q, want keyframes", got)
	}
	if got := timelapseFrameSampling(task, 110*time.Minute, 30*time.Second); got != "full" {
		t.Fatalf("shorter range sampling = %q, want full", got)
	}
	task.FrameSampling = "keyframes"
	if got := timelapseFrameSampling(task, 2*time.Minute, 30*time.Second); got != "keyframes" {
		t.Fatalf("forced keyframes sampling = %q", got)
	}
	task.FrameSampling = "full"
	if got := timelapseFrameSampling(task, 12*time.Hour, 30*time.Second); got != "full" {
		t.Fatalf("forced full sampling = %q", got)
	}
}

func TestFeishuTimelapsePostContainsOnlyBlankLineAndVideo(t *testing.T) {
	paragraphs := [][]feishuPostNode{feishuBlankParagraph(), {{Tag: "media", FileKey: "file-key"}}}
	if len(paragraphs) != 2 || len(paragraphs[0]) != 1 || paragraphs[0][0].Text != " " || len(paragraphs[1]) != 1 || paragraphs[1][0].Tag != "media" {
		t.Fatalf("unexpected timelapse post body: %#v", paragraphs)
	}
	payload, err := feishuBuildPostPayload("chat", "Daily timelapse", paragraphs)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	content, _ := decoded["content"].(string)
	if !strings.Contains(content, "Daily timelapse") || !strings.Contains(content, "file-key") {
		t.Fatalf("post payload missing title or video file key: %s", payload)
	}
}

func TestLatestDueTimelapseUsesMostRecentUnsentWindow(t *testing.T) {
	originalLocal := time.Local
	time.Local = time.FixedZone("test", 8*60*60)
	defer func() { time.Local = originalLocal }()

	now := time.Date(2026, time.January, 5, 12, 0, 0, 0, time.Local)
	task := models.Timelapse{Camera: "garden", Trigger: "20:00", Period: "custom", Start: "18:00", End: "19:00"}
	window, ok, err := latestDueTimelapse(models.Feishu{}, task, now, "2026-01-03")
	if err != nil || !ok {
		t.Fatalf("expected a catch-up window, got ok=%v err=%v", ok, err)
	}
	if got := window.day.Format("2006-01-02"); got != "2026-01-04" {
		t.Fatalf("catch-up day = %s, want most recent unsent day 2026-01-04", got)
	}
	if _, ok, err := latestDueTimelapse(models.Feishu{}, task, now, "2026-01-04"); err != nil || ok {
		t.Fatalf("already completed window should not be sent again: ok=%v err=%v", ok, err)
	}
}

func TestFeishuTimelapseStatePersists(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "frigate-notify-timelapse-state-")
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(tempDir, "config.yml")
	t.Setenv("FN_TIMELAPSE_STATE_FILE", statePath)
	defer func() {
		_ = os.RemoveAll(tempDir)
	}()

	want := feishuTimelapseState{LastSent: map[string]string{"task": "2026-01-04"}}
	if err := saveFeishuTimelapseState(want); err != nil {
		t.Fatal(err)
	}
	got, err := loadFeishuTimelapseState()
	if err != nil {
		t.Fatal(err)
	}
	if got.LastSent["task"] != want.LastSent["task"] {
		t.Fatalf("loaded state = %#v, want %#v", got, want)
	}
}
