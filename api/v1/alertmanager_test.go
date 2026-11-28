package apiv1

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
	"github.com/danielgtaylor/huma/v2/humatest"
)

func TestAlertmanagerAdmission(t *testing.T) {
	previous, previousInternal := config.ConfigData, config.Internal
	t.Cleanup(func() { config.ConfigData, config.Internal = previous, previousInternal })
	_, api := humatest.New(t)
	Registerv1Routes(api)
	batch := models.AlertmanagerWebhook{Status: "firing", Alerts: []models.HealthAlert{{Status: "firing", Labels: map[string]string{"alertname": "FrigateCameraUnavailable", "camera_name": "garden"}, StartsAt: time.Now()}}}
	post := func() int {
		data, err := json.Marshal(batch)
		if err != nil {
			t.Fatal(err)
		}
		return api.Post("/api/v1/alertmanager", bytes.NewReader(data)).Code
	}
	config.ConfigData.Alerts.Health = models.HealthAlerts{}
	if got := post(); got != http.StatusNotFound {
		t.Fatalf("disabled receiver returned %d", got)
	}
	config.ConfigData.Alerts.Health.Enabled = true
	config.Internal.Status.Notifications.Enabled = false
	if got := post(); got != http.StatusOK {
		t.Fatalf("muted receiver returned %d", got)
	}
	batch.Alerts[0].StartsAt = time.Time{}
	if got := post(); got != http.StatusBadRequest {
		t.Fatalf("invalid alert returned %d", got)
	}
	batch.Alerts[0].StartsAt = time.Now()
	delete(batch.Alerts[0].Labels, "camera_name")
	if got := post(); got != http.StatusBadRequest {
		t.Fatalf("missing camera label returned %d", got)
	}
}

func TestAlertmanagerForwardsOnlyNonexemptCameraAndDeduplicates(t *testing.T) {
	previous, previousInternal := config.ConfigData, config.Internal
	t.Cleanup(func() { config.ConfigData, config.Internal = previous, previousInternal })
	var messages atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			w.Write([]byte(`{"code":0,"tenant_access_token":"fake-health-test-token","expire":7200}`))
		case "/open-apis/im/v1/messages":
			var request struct {
				ReceiveID string `json:"receive_id"`
				MsgType   string `json:"msg_type"`
				Content   string `json:"content"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if request.ReceiveID != "health-room" || request.MsgType != "interactive" {
				t.Errorf("wrong destination/type: %+v", request)
			}
			var card struct {
				Schema string `json:"schema"`
				Header struct {
					Template string `json:"template"`
				} `json:"header"`
			}
			if err := json.Unmarshal([]byte(request.Content), &card); err != nil {
				t.Errorf("card content is not JSON: %v", err)
			} else {
				if card.Schema != "2.0" {
					t.Errorf("wrong card schema: %s", card.Schema)
				}
				expectedTemplate := "red"
				if messages.Load() == 1 {
					expectedTemplate = "green"
				}
				if card.Header.Template != expectedTemplate {
					t.Errorf("wrong card template: got %s, want %s", card.Header.Template, expectedTemplate)
				}
			}
			if !strings.Contains(request.Content, "后院") {
				t.Errorf("health notification did not use the friendly name: %s", request.Content)
			}
			for _, unwanted := range []string{"garden", "FrigateCameraUnavailable", "请检查上游", "不会自动重启"} {
				if strings.Contains(request.Content, unwanted) {
					t.Errorf("health notification contains internal ID or operational advice: %s", unwanted)
				}
			}
			messages.Add(1)
			w.Write([]byte(`{"code":0}`))
		case "/api/stats":
			json.NewEncoder(w).Encode(map[string]any{"cameras": map[string]any{"garden": map[string]int{"camera_fps": 5}}, "service": map[string]int64{"last_updated": time.Now().Unix()}})
		case "/api/config":
			w.Write([]byte(`{"cameras":{"garden":{"friendly_name":"后院"}}}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	config.ConfigData.Alerts.Health = models.HealthAlerts{Enabled: true, StateFile: filepath.Join(t.TempDir(), "health.json"), FeishuProfiles: []int{0}, ExemptCameras: []string{"maintenance"}}
	config.ConfigData.Alerts.Feishu = []models.Feishu{{AlertCommon: models.AlertCommon{Enabled: true}, Server: server.URL, AppID: "health-api-test", AppSecret: "fake-test-value", ChatID: "health-room"}}
	config.ConfigData.Frigate.Server = server.URL
	config.Internal.Status.Notifications.Enabled = true
	_, api := humatest.New(t)
	Registerv1Routes(api)
	start := time.Now().Add(-10 * time.Minute)
	batch := models.AlertmanagerWebhook{Version: "4", Status: "firing", RouteLabels: map[string]string{"source": "camera-health"}, NotificationReason: "first notification", Alerts: []models.HealthAlert{
		{Status: "firing", Labels: map[string]string{"alertname": "FrigateCameraUnavailable", "camera_name": "garden"}, Annotations: map[string]string{"summary": "garden 持续不可用", "description": "请检查上游；此告警不会自动重启服务。"}, StartsAt: start},
		{Status: "firing", Labels: map[string]string{"alertname": "FrigateCameraUnavailable", "camera_name": "maintenance"}, StartsAt: start},
	}}
	post := func() {
		t.Helper()
		data, err := json.Marshal(batch)
		if err != nil {
			t.Fatal(err)
		}
		response := api.Post("/api/v1/alertmanager", bytes.NewReader(data))
		if response.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", response.Code, response.Body.String())
		}
	}
	post()
	post()
	if got := messages.Load(); got != 1 {
		t.Fatalf("got %d initial messages; want one nonexempt camera", got)
	}
	batch.Status = "resolved"
	for i := range batch.Alerts {
		batch.Alerts[i].Status = "resolved"
		batch.Alerts[i].EndsAt = time.Now()
	}
	post()
	post()
	if got := messages.Load(); got != 2 {
		t.Fatalf("got %d total messages; want one outage and one recovery", got)
	}
}
