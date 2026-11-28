package notifier

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
)

func healthTestConfig(t *testing.T) models.HealthAlerts {
	t.Helper()
	h := models.HealthAlerts{Enabled: true, StateFile: filepath.Join(t.TempDir(), "state.json"), FeishuProfiles: []int{0}}
	if err := h.Normalize(); err != nil {
		t.Fatal(err)
	}
	return h
}

func healthTestBatch(camera string, start time.Time) models.AlertmanagerWebhook {
	return models.AlertmanagerWebhook{Version: "4", Status: "firing", Alerts: []models.HealthAlert{{Status: "firing", Labels: map[string]string{"alertname": "FrigateCameraUnavailable", "camera_name": camera, "instance": "frigate"}, StartsAt: start}}}
}

func healthTestProfiles() map[int]models.Feishu {
	return map[int]models.Feishu{0: {AppID: "test-app", ChatID: "test-chat"}}
}

func TestHealthAlertCardFiringAndResolved(t *testing.T) {
	start := time.Date(2026, 11, 28, 21, 0, 0, 0, time.UTC)
	end := start.Add(75 * time.Minute)

	firing := healthAlertCard(models.HealthAlert{Status: "firing", StartsAt: start}, "前门 & <测试>")
	if firing.Schema != "2.0" {
		t.Errorf("Expected schema 2.0, Got: %v", firing.Schema)
	}
	if firing.Header.Template != "red" {
		t.Errorf("Expected: red, Got: %v", firing.Header.Template)
	}
	if firing.Header.Title.Content != "前门 & <测试> · 摄像头持续不可用" {
		t.Errorf("Unexpected title: %v", firing.Header.Title.Content)
	}
	if len(firing.Body.Elements) != 1 {
		t.Fatalf("Expected: 1 element, Got: %v", len(firing.Body.Elements))
	}
	body := firing.Body.Elements[0].Content
	for _, expected := range []string{
		"**摄像头**：前门 &amp; &lt;测试&gt;",
		"**状态**：持续不可用",
		"**开始时间**：" + start.Local().Format("2006-01-02 15:04:05"),
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("Expected %q in card body, Got: %v", expected, body)
		}
	}
	if strings.Contains(body, "解除时间") || strings.Contains(body, "持续时长") {
		t.Errorf("Firing card contains recovery fields: %v", body)
	}
	if strings.Contains(body, "Frigate 健康告警") || strings.Contains(body, "Frigate-Notify 转发") {
		t.Errorf("Health card contains a footer: %v", body)
	}

	resolved := healthAlertCard(models.HealthAlert{
		Status:   "resolved",
		StartsAt: start,
		EndsAt:   end,
	}, "前门")
	if resolved.Header.Template != "green" {
		t.Errorf("Expected: green, Got: %v", resolved.Header.Template)
	}
	if resolved.Header.Title.Content != "前门 · 摄像头已恢复" {
		t.Errorf("Unexpected title: %v", resolved.Header.Title.Content)
	}
	if len(resolved.Body.Elements) != 1 {
		t.Fatalf("Expected: 1 element, Got: %v", len(resolved.Body.Elements))
	}
	body = resolved.Body.Elements[0].Content
	for _, expected := range []string{
		"**状态**：已恢复",
		"**开始时间**：" + start.Local().Format("2006-01-02 15:04:05"),
		"**解除时间**：" + end.Local().Format("2006-01-02 15:04:05"),
		"**持续时长**：1 小时 15 分钟",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("Expected %q in card body, Got: %v", expected, body)
		}
	}
	if strings.Contains(body, "恢复已由 Frigate 实时帧确认") || strings.Contains(body, "Frigate-Notify 转发") {
		t.Errorf("Health card contains a footer: %v", body)
	}
}

func TestFeishuHumanDuration(t *testing.T) {
	cases := []struct {
		duration time.Duration
		expected string
	}{
		{0, "0 秒"},
		{30 * time.Second, "30 秒"},
		{90 * time.Second, "1 分钟"},
		{75 * time.Minute, "1 小时 15 分钟"},
		{26 * time.Hour, "1 天 2 小时"},
		{49*time.Hour + 3*time.Minute, "2 天 1 小时 3 分钟"},
	}
	for _, test := range cases {
		if got := feishuHumanDuration(test.duration); got != test.expected {
			t.Errorf("Expected: %v, Got: %v", test.expected, got)
		}
	}
}

func TestHealthExemptCamerasDoNotSendOrCreateReminderState(t *testing.T) {
	h := healthTestConfig(t)
	h.ExemptCameras = []string{"cam_test"}
	now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	batch := healthTestBatch("cam_test", now)
	var receiver healthAlertReceiver
	sends := 0
	send := func(models.Feishu, models.HealthAlert, string) error { sends++; return nil }
	for _, status := range []string{"firing", "resolved"} {
		batch.Alerts[0].Status = status
		batch.Alerts[0].EndsAt = now.Add(time.Minute)
		if _, err := receiver.receive(context.Background(), h, batch, healthTestProfiles(), now, send); err != nil {
			t.Fatal(err)
		}
	}
	if sends != 0 || len(receiver.state.Records) != 0 {
		t.Fatal("exempt camera produced a notification or reminder record")
	}
	// Exact IDs: exempting cam_test must not exempt cam_test_2.
	batch = healthTestBatch("cam_test_2", now)
	if _, err := receiver.receive(context.Background(), h, batch, healthTestProfiles(), now, send); err != nil {
		t.Fatal(err)
	}
	if sends != 1 {
		t.Fatalf("expected nonexempt camera to send, got %d", sends)
	}
	h.ExemptCameras = append(h.ExemptCameras, "cam_test_2")
	if _, err := receiver.receive(context.Background(), h, batch, healthTestProfiles(), now, send); err != nil {
		t.Fatal(err)
	}
	if len(receiver.state.Records) != 0 {
		t.Fatal("adding exemption did not discard the active reminder")
	}
}

func TestHealthExponentialRemindersPersistAndCap(t *testing.T) {
	h := healthTestConfig(t)
	now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	batch := healthTestBatch("garden", now)
	var receiver healthAlertReceiver
	count := 0
	send := func(models.Feishu, models.HealthAlert, string) error { count++; return nil }
	if _, err := receiver.receive(context.Background(), h, batch, healthTestProfiles(), now, send); err != nil {
		t.Fatal(err)
	}
	for _, interval := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 4 * time.Hour} {
		// Reconstruct the receiver before every heartbeat, like a process restart.
		receiver = healthAlertReceiver{}
		before := count
		if _, err := receiver.receive(context.Background(), h, batch, healthTestProfiles(), now.Add(interval-time.Second), send); err != nil {
			t.Fatal(err)
		}
		if count != before {
			t.Fatalf("reminder sent before %s", interval)
		}
		now = now.Add(interval)
		if _, err := receiver.receive(context.Background(), h, batch, healthTestProfiles(), now, send); err != nil {
			t.Fatal(err)
		}
		if count != before+1 {
			t.Fatalf("reminder not sent after %s", interval)
		}
	}
	if count != 7 {
		t.Fatalf("got %d sends", count)
	}
}

func TestHealthFailedDeliveryDoesNotAdvanceAndProfilesRetryIndependently(t *testing.T) {
	h := healthTestConfig(t)
	h.FeishuProfiles = []int{0, 1}
	profiles := healthTestProfiles()
	profiles[1] = models.Feishu{AppID: "test-app", ChatID: "second-chat"}
	now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	batch := healthTestBatch("garden", now)
	var receiver healthAlertReceiver
	counts := make(map[string]int)
	fail := true
	send := func(p models.Feishu, _ models.HealthAlert, _ string) error {
		counts[p.ChatID]++
		if fail && p.ChatID == "second-chat" {
			return errors.New("temporary delivery failure")
		}
		return nil
	}
	if _, err := receiver.receive(context.Background(), h, batch, profiles, now, send); err == nil {
		t.Fatal("expected delivery failure")
	}
	receiver = healthAlertReceiver{}
	fail = false
	if _, err := receiver.receive(context.Background(), h, batch, profiles, now.Add(time.Minute), send); err != nil {
		t.Fatal(err)
	}
	if counts["test-chat"] != 1 || counts["second-chat"] != 2 {
		t.Fatalf("unexpected delivery attempts: %v", counts)
	}
}

func TestHealthRecoveryIsImmediateAndOldMessagesCannotReopenIncident(t *testing.T) {
	h := healthTestConfig(t)
	now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	batch := healthTestBatch("garden", now)
	var receiver healthAlertReceiver
	var statuses []string
	send := func(_ models.Feishu, a models.HealthAlert, _ string) error {
		statuses = append(statuses, a.Status)
		return nil
	}
	receive := func(b models.AlertmanagerWebhook, at time.Time) {
		t.Helper()
		if _, err := receiver.receive(context.Background(), h, b, healthTestProfiles(), at, send); err != nil {
			t.Fatal(err)
		}
	}
	receive(batch, now)
	resolved := healthTestBatch("garden", now)
	resolved.Alerts[0].Status = "resolved"
	resolved.Alerts[0].EndsAt = now.Add(time.Minute)
	receive(resolved, now.Add(time.Minute))
	receive(resolved, now.Add(2*time.Minute))
	receive(batch, now.Add(3*time.Minute))
	next := healthTestBatch("garden", now.Add(4*time.Minute))
	receive(next, now.Add(4*time.Minute))
	receive(resolved, now.Add(5*time.Minute))
	receive(batch, now.Add(6*time.Minute))
	if len(statuses) != 3 || statuses[0] != "firing" || statuses[1] != "resolved" || statuses[2] != "firing" {
		t.Fatalf("unexpected lifecycle: %v", statuses)
	}
}

func TestHealthBatchValidationPreventsPartialSend(t *testing.T) {
	h := healthTestConfig(t)
	batch := healthTestBatch("garden", time.Now())
	batch.Alerts = append(batch.Alerts, models.HealthAlert{Status: "broken"})
	var receiver healthAlertReceiver
	sent := false
	_, err := receiver.receive(context.Background(), h, batch, healthTestProfiles(), time.Now(), func(models.Feishu, models.HealthAlert, string) error { sent = true; return nil })
	if err == nil || sent {
		t.Fatal("invalid batch was partially delivered")
	}
}

func TestHealthConcurrentWebhooksOnlySendOnce(t *testing.T) {
	h := healthTestConfig(t)
	batch := healthTestBatch("garden", time.Now())
	var receiver healthAlertReceiver
	var count atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := receiver.receive(context.Background(), h, batch, healthTestProfiles(), time.Now(), func(models.Feishu, models.HealthAlert, string) error { count.Add(1); return nil })
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatalf("got %d duplicate deliveries", count.Load())
	}
}

func TestHealthCorruptStateFailsWithoutSending(t *testing.T) {
	h := healthTestConfig(t)
	if err := os.WriteFile(h.StateFile, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	var receiver healthAlertReceiver
	_, err := receiver.receive(context.Background(), h, healthTestBatch("garden", time.Now()), healthTestProfiles(), time.Now(), func(models.Feishu, models.HealthAlert, string) error { t.Fatal("sent after corrupt state"); return nil })
	if err == nil {
		t.Fatal("corrupt state was ignored")
	}
}

func TestHealthRecoveryRequiresFreshFrames(t *testing.T) {
	previous := config.ConfigData
	t.Cleanup(func() { config.ConfigData = previous })
	var fps, updated atomic.Int64
	fps.Store(5)
	updated.Store(time.Now().Unix())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/stats" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(map[string]any{"cameras": map[string]any{"garden": map[string]any{"camera_fps": fps.Load()}}, "service": map[string]any{"last_updated": updated.Load()}})
	}))
	defer server.Close()
	config.ConfigData.Frigate.Server = server.URL
	if err := confirmHealthRecovery("garden"); err != nil {
		t.Fatal(err)
	}
	fps.Store(0)
	if err := confirmHealthRecovery("garden"); err == nil {
		t.Fatal("zero FPS was called recovered")
	}
	fps.Store(5)
	updated.Store(time.Now().Add(-10 * time.Minute).Unix())
	if err := confirmHealthRecovery("garden"); err == nil {
		t.Fatal("stale stats were called recovered")
	}
	if err := confirmHealthRecovery("unknown"); err == nil {
		t.Fatal("missing camera was called recovered")
	}
}
