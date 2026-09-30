package notifier

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
	"github.com/0x2142/frigate-notify/util"
)

type timelapseProgressFixture struct {
	progress           *feishuTimelapseProgress
	calls              map[string]int
	fail               string
	failures           int
	err                error
	snapshot           []byte
	cpuFallbacks       []bool
	inputArgs          []string
	outputArgs         []string
	failSentCheckpoint bool
}

func (fixture *timelapseProgressFixture) ops() feishuTimelapseOps {
	call := func(stage string) error {
		fixture.calls[stage]++
		if fixture.fail == stage && fixture.failures > 0 {
			fixture.failures--
			return fixture.err
		}
		return nil
	}
	return feishuTimelapseOps{
		cover: func() (string, error) { return "cover-key", call("cover") },
		start: func(input, output string, cpuFallback bool) (string, error) {
			fixture.cpuFallbacks = append(fixture.cpuFallbacks, cpuFallback)
			fixture.inputArgs = append(fixture.inputArgs, input)
			fixture.outputArgs = append(fixture.outputArgs, output)
			return "export-id", call("start")
		},
		wait:     func(string) (string, error) { return "/exports/daily.mp4", call("wait") },
		download: func(string) ([]byte, error) { return []byte("video"), call("download") },
		archive:  func(string) error { return call("archive") },
		upload:   func([]byte, time.Duration) (string, error) { return "file-key", call("upload") },
		send: func(cover, file string) error {
			if cover != "cover-key" || file != "file-key" {
				return errors.New("resource keys lost")
			}
			return call("send")
		},
		cleanup: func(string) { fixture.calls["cleanup"]++ },
		persist: func() error {
			if fixture.failSentCheckpoint && fixture.progress.Sent {
				fixture.failSentCheckpoint = false
				return errors.New("checkpoint temporarily unavailable")
			}
			var err error
			fixture.snapshot, err = json.Marshal(fixture.progress)
			return err
		},
	}
}

func newTimelapseProgressFixture() *timelapseProgressFixture {
	return &timelapseProgressFixture{progress: &feishuTimelapseProgress{Day: "2026-09-30"}, calls: make(map[string]int), err: errors.New("temporary failure")}
}

func timelapseProgressWindow() feishuTimelapseWindow {
	start := time.Date(2026, time.September, 30, 6, 0, 0, 0, time.UTC)
	return feishuTimelapseWindow{day: start, start: start, end: start.Add(12 * time.Hour)}
}

func TestTimelapseResumesOnlyFailedStage(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, stage := range []string{"cover", "start", "wait", "download", "archive", "upload", "send"} {
			name := stage
			if restart {
				name += "/restart"
			}
			t.Run(name, func(t *testing.T) {
				fixture := newTimelapseProgressFixture()
				fixture.fail, fixture.failures = stage, 1
				task := models.Timelapse{Camera: "garden", Encoder: "gpu", Collection: "daily", DurationSeconds: 30, FPS: 15}
				err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops())
				var stageErr *feishuTimelapseStageError
				wantStage := stage
				if stage == "start" || stage == "wait" {
					wantStage = "export"
				}
				if !errors.As(err, &stageErr) || stageErr.stage != wantStage {
					t.Fatalf("error = %v, want stage %s", err, wantStage)
				}
				if restart {
					fixture.progress = &feishuTimelapseProgress{}
					if err := json.Unmarshal(fixture.snapshot, fixture.progress); err != nil {
						t.Fatal(err)
					}
				}
				if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err != nil {
					t.Fatal(err)
				}
				for _, step := range []string{"cover", "start", "wait", "download", "archive", "upload", "send"} {
					want := 1
					if step == stage {
						want++
					}
					if restart && step == "download" && (stage == "archive" || stage == "upload") {
						want++
					}
					if fixture.calls[step] != want {
						t.Fatalf("%s called %d times, want %d; calls=%v", step, fixture.calls[step], want, fixture.calls)
					}
				}
				if !fixture.progress.Sent || fixture.calls["cleanup"] != 1 {
					t.Fatalf("task did not complete: %+v", fixture)
				}
			})
		}
	}
}

func TestTimelapseGPUOnlyNeverFallsBack(t *testing.T) {
	fixture := newTimelapseProgressFixture()
	fixture.fail, fixture.failures = "wait", 2
	fixture.err = errFrigateTimelapseExportFailed
	// Even stale CPU metadata cannot override the active GPU-only setting.
	fixture.progress.UseCPU = true
	task := models.Timelapse{Encoder: "gpu", DurationSeconds: 30, FPS: 15}
	for attempt := 0; attempt < 3; attempt++ {
		err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops())
		if (attempt < 2) != (err != nil) {
			t.Fatalf("attempt %d: unexpected error %v", attempt, err)
		}
	}
	for index, fallback := range fixture.cpuFallbacks {
		if fallback || !strings.Contains(fixture.inputArgs[index], "-hwaccel cuda") || !strings.Contains(fixture.outputArgs[index], "h264_nvenc") || strings.Contains(fixture.outputArgs[index], "libx264") {
			t.Fatalf("GPU-only attempt %d allowed CPU: input=%s output=%s fallback=%v", index, fixture.inputArgs[index], fixture.outputArgs[index], fallback)
		}
	}
	if fixture.calls["start"] != 3 || fixture.calls["cover"] != 1 {
		t.Fatalf("unexpected retry calls: %v", fixture.calls)
	}
}

func TestTimelapseAutoFallsBackOnlyAfterConfirmedExportFailure(t *testing.T) {
	fixture := newTimelapseProgressFixture()
	fixture.fail, fixture.failures = "wait", 1
	fixture.err = errFrigateTimelapseExportFailed
	task := models.Timelapse{Encoder: "auto", DurationSeconds: 30, FPS: 15}
	if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err != nil {
		t.Fatal(err)
	}
	if len(fixture.cpuFallbacks) != 2 || fixture.cpuFallbacks[0] || !fixture.cpuFallbacks[1] || !strings.Contains(fixture.outputArgs[1], "libx264") {
		t.Fatalf("unexpected auto encoder choices: %v %v", fixture.cpuFallbacks, fixture.outputArgs)
	}
}

func TestTimelapseMissingVideoRecreatesExportWithoutRepeatingCover(t *testing.T) {
	fixture := newTimelapseProgressFixture()
	fixture.fail, fixture.failures = "download", 1
	fixture.err = errFrigateTimelapseExportFailed
	task := models.Timelapse{Encoder: "gpu", DurationSeconds: 30, FPS: 15}
	if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err == nil {
		t.Fatal("missing video was not reported")
	}
	if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err != nil {
		t.Fatal(err)
	}
	if fixture.calls["start"] != 2 || fixture.calls["cover"] != 1 {
		t.Fatalf("unexpected recovery calls: %v", fixture.calls)
	}
}

func TestTimelapseSentCheckpointFailureDoesNotResend(t *testing.T) {
	fixture := newTimelapseProgressFixture()
	fixture.failSentCheckpoint = true
	task := models.Timelapse{Encoder: "gpu", DurationSeconds: 30, FPS: 15}
	if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err == nil {
		t.Fatal("checkpoint failure was not reported")
	}
	if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err != nil {
		t.Fatal(err)
	}
	if fixture.calls["send"] != 1 {
		t.Fatalf("message repeated after checkpoint failure: %v", fixture.calls)
	}
	// A saved sent marker also suppresses a send after restarting.
	fixture.progress = &feishuTimelapseProgress{}
	if err := json.Unmarshal(fixture.snapshot, fixture.progress); err != nil {
		t.Fatal(err)
	}
	if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err != nil {
		t.Fatal(err)
	}
	if fixture.calls["send"] != 1 {
		t.Fatal("persisted sent marker was ignored")
	}
}

func TestTimelapseProgressPersistsWithoutVideoBytes(t *testing.T) {
	t.Setenv("FN_TIMELAPSE_STATE_FILE", filepath.Join(t.TempDir(), "state.json"))
	progress := &feishuTimelapseProgress{Day: "2026-09-30", CoverKey: "cover", ExportID: "export", VideoPath: "daily.mp4", VideoReady: true, Archived: true, FileKey: "file", clip: []byte("video")}
	want := feishuTimelapseState{LastSent: map[string]string{"task": "2026-09-29"}, Pending: map[string]*feishuTimelapseProgress{"task": progress}}
	if err := saveFeishuTimelapseState(want); err != nil {
		t.Fatal(err)
	}
	got, err := loadFeishuTimelapseState()
	if err != nil {
		t.Fatal(err)
	}
	loaded := got.Pending["task"]
	if loaded == nil || loaded.FileKey != "file" || !loaded.Archived || loaded.clip != nil || got.LastSent["task"] != "2026-09-29" {
		t.Fatalf("invalid restored state: %+v", got)
	}
}

func TestTimelapseRetryNewStageRestartsBackoff(t *testing.T) {
	now := time.Now()
	var retry feishuTimelapseRetry
	for attempt := 0; attempt < 6; attempt++ {
		retry = retry.nextStage("2026-09-30", "export", now)
	}
	retry = retry.nextStage("2026-09-30", "archive", now)
	if retry.attempts != 1 || retry.after.Sub(now) != time.Minute {
		t.Fatalf("new stage inherited export backoff: %+v", retry)
	}
}

func TestTimelapseArchive500ResumesThroughRealAPIsAfterRestart(t *testing.T) {
	t.Setenv("FN_TIMELAPSE_STATE_FILE", filepath.Join(t.TempDir(), "state.json"))
	originalFrigate := config.ConfigData.Frigate
	originalTimeout, originalAttempts, originalAuth := util.HTTPTimeout, util.HTTPMaxAttempts, util.AuthEnabled
	t.Cleanup(func() {
		config.ConfigData.Frigate = originalFrigate
		util.HTTPTimeout, util.HTTPMaxAttempts, util.AuthEnabled = originalTimeout, originalAttempts, originalAuth
	})
	util.HTTPTimeout, util.HTTPMaxAttempts, util.AuthEnabled = 5, 1, false
	calls := make(map[string]int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		calls[path]++
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(path, "/api/export/custom/"):
			var body struct {
				CPUFallback bool   `json:"cpu_fallback"`
				Output      string `json:"ffmpeg_output_args"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.CPUFallback || !strings.Contains(body.Output, "h264_nvenc") {
				t.Errorf("GPU-only request allowed CPU: %+v", body)
			}
			w.Write([]byte(`{"success":true,"export_id":"export-id"}`))
		case strings.HasSuffix(path, "/snapshot.jpg"):
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write([]byte("cover"))
		case path == "/api/exports/export-id":
			w.Write([]byte(`{"in_progress":false,"video_path":"/media/frigate/exports/daily.mp4"}`))
		case path == "/exports/daily.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			w.Write([]byte("video"))
		case path == "/api/cases":
			if calls[path] == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Write([]byte(`[{"id":"case-id","name":"daily"}]`))
		case path == "/api/exports/reassign":
			w.Write([]byte(`{"success":true}`))
		case path == feishuTokenPath:
			w.Write([]byte(`{"code":0,"tenant_access_token":"test-token","expire":7200}`))
		case path == feishuImagePath:
			w.Write([]byte(`{"code":0,"data":{"image_key":"cover-key"}}`))
		case path == feishuFilePath:
			w.Write([]byte(`{"code":0,"data":{"file_key":"file-key"}}`))
		case path == feishuMessagePath:
			w.Write([]byte(`{"code":0}`))
		case path == "/api/config":
			w.Write([]byte(`{"cameras":{}}`))
		default:
			t.Errorf("unexpected API request: %s", path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	config.ConfigData.Frigate.Server = server.URL
	profile := models.Feishu{Server: server.URL, AppID: "progress-integration", ChatID: "chat"}
	task := models.Timelapse{Camera: "garden", Encoder: "gpu", Collection: "daily", DeletePolicy: "never", DurationSeconds: 30, FPS: 15}
	state := feishuTimelapseState{LastSent: make(map[string]string)}
	window := timelapseProgressWindow()
	if err := feishuSendTimelapse(profile, task, window, &state); err == nil {
		t.Fatal("archive 500 was not reported")
	}
	restored, err := loadFeishuTimelapseState()
	if err != nil {
		t.Fatal(err)
	}
	if err := feishuSendTimelapse(profile, task, window, &restored); err != nil {
		t.Fatal(err)
	}
	if calls[feishuImagePath] != 1 || calls[feishuFilePath] != 1 || calls[feishuMessagePath] != 1 || calls["/api/cases"] != 2 || calls["/exports/daily.mp4"] != 2 {
		t.Fatalf("unexpected API stage replay: %v", calls)
	}
	for path, count := range calls {
		if strings.HasPrefix(path, "/api/export/custom/") && count != 1 {
			t.Fatalf("video was regenerated: %v", calls)
		}
	}
}

func TestTimelapseOversizedGPUVideoReencodesWithoutCPU(t *testing.T) {
	fixture := newTimelapseProgressFixture()
	fixture.fail, fixture.failures, fixture.err = "download", 2, errFrigateTimelapseTooLarge
	task := models.Timelapse{Encoder: "gpu", DurationSeconds: 30, FPS: 15}
	if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err != nil {
		t.Fatal(err)
	}
	if fixture.calls["start"] != 3 || fixture.calls["cover"] != 1 {
		t.Fatalf("unexpected size retry: %v", fixture.calls)
	}
	for _, fallback := range fixture.cpuFallbacks {
		if fallback {
			t.Fatal("size retry enabled CPU")
		}
	}
	if fixture.outputArgs[0] == fixture.outputArgs[1] || fixture.outputArgs[1] == fixture.outputArgs[2] {
		t.Fatal("size retries did not lower the encoding budget")
	}
}

func TestTimelapseSizeRetriesAreBoundedAndResumeWithGPU(t *testing.T) {
	fixture := newTimelapseProgressFixture()
	fixture.fail, fixture.failures, fixture.err = "download", 6, errFrigateTimelapseTooLarge
	task := models.Timelapse{Encoder: "gpu", DurationSeconds: 30, FPS: 15}
	if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err == nil {
		t.Fatal("size retry budget was ignored")
	}
	if fixture.calls["start"] != 5 {
		t.Fatalf("size attempts = %d, want 5", fixture.calls["start"])
	}
	if err := resumeFeishuTimelapse(task, timelapseProgressWindow(), fixture.progress, fixture.ops()); err != nil {
		t.Fatal(err)
	}
	if fixture.calls["start"] != 7 || fixture.calls["cover"] != 1 {
		t.Fatalf("unexpected later recovery: %v", fixture.calls)
	}
	for _, fallback := range fixture.cpuFallbacks {
		if fallback {
			t.Fatal("size retry enabled CPU")
		}
	}
}

func TestTimelapseSettingsChangeInvalidatesCachedOutput(t *testing.T) {
	window := timelapseProgressWindow()
	task := models.Timelapse{Encoder: "cpu", DurationSeconds: 30}
	original := feishuTimelapseSettingsKey(task, window)
	task.Encoder = "gpu"
	if feishuTimelapseSettingsKey(task, window) == original {
		t.Fatal("switching to GPU-only reused CPU output identity")
	}
	original = feishuTimelapseSettingsKey(task, window)
	window.end = window.end.Add(time.Minute)
	if feishuTimelapseSettingsKey(task, window) == original {
		t.Fatal("changed recording range reused old output identity")
	}
}

func TestTimelapseRollingCleanupProtectsPendingExport(t *testing.T) {
	originalFrigate := config.ConfigData.Frigate
	originalTimeout, originalAttempts, originalAuth := util.HTTPTimeout, util.HTTPMaxAttempts, util.AuthEnabled
	t.Cleanup(func() {
		config.ConfigData.Frigate = originalFrigate
		util.HTTPTimeout, util.HTTPMaxAttempts, util.AuthEnabled = originalTimeout, originalAttempts, originalAuth
	})
	util.HTTPTimeout, util.HTTPMaxAttempts, util.AuthEnabled = 5, 1, false
	key := "0123456789abcdef0123456789abcdef"
	name := "Frigate-Notify timelapse [0123456789abcdef] garden 2026-09-28"
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/exports" {
			json.NewEncoder(w).Encode([]frigateExportListItem{{ID: "pending", Name: name, Date: 1}, {ID: "expired", Name: name, Date: 1}})
			return
		}
		if r.URL.Path != "/api/exports/delete" {
			t.Errorf("unexpected cleanup request: %s", r.URL.Path)
		}
		var body struct {
			IDs []string `json:"ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		deleted = body.IDs
		w.Write([]byte(`{"success":true}`))
	}))
	defer server.Close()
	config.ConfigData.Frigate.Server = server.URL
	if err := pruneFrigateTimelapseExports(key, 1, time.Now(), "pending"); err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0] != "expired" {
		t.Fatalf("pending export was not protected: %v", deleted)
	}
}
