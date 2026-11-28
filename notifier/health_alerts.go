package notifier

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
	"github.com/0x2142/frigate-notify/util"
)

type HealthAlertResult struct {
	Sent    int `json:"sent"`
	Skipped int `json:"skipped"`
}

type healthAlertRecord struct {
	StartsAt     time.Time     `json:"starts_at"`
	LastSent     time.Time     `json:"last_sent"`
	NextInterval time.Duration `json:"next_interval"`
	Closed       bool          `json:"closed"`
	UpdatedAt    time.Time     `json:"updated_at"`
}

type healthAlertState struct {
	Version int                          `json:"version"`
	Records map[string]healthAlertRecord `json:"records"`
}

// One receiver owns each state file. Its mutex also serializes concurrent and
// duplicate webhook deliveries before any messages are sent.
type healthAlertReceiver struct {
	mu    sync.Mutex
	path  string
	state healthAlertState
	dirty bool
}

var healthReceiver healthAlertReceiver

// ValidateHealthWebhook validates the complete batch before any side effects.
func ValidateHealthWebhook(h models.HealthAlerts, batch models.AlertmanagerWebhook) error {
	if err := h.Normalize(); err != nil {
		return err
	}
	if batch.Status != "firing" && batch.Status != "resolved" {
		return errors.New("webhook status must be firing or resolved")
	}
	if len(batch.Alerts) == 0 || len(batch.Alerts) > 100 {
		return errors.New("webhook must contain 1 to 100 alerts")
	}
	for _, alert := range batch.Alerts {
		if alert.Status != "firing" && alert.Status != "resolved" {
			return errors.New("alert status must be firing or resolved")
		}
		if alert.StartsAt.IsZero() {
			return errors.New("alert startsAt is required")
		}
		if alert.Status == "resolved" && (alert.EndsAt.IsZero() || alert.EndsAt.Before(alert.StartsAt)) {
			return errors.New("resolved alert endsAt must be at or after startsAt")
		}
		if slices.Contains(h.AlertNames, alert.Labels["alertname"]) && strings.TrimSpace(alert.Labels[h.CameraLabel]) == "" {
			return fmt.Errorf("camera health alert requires label %s", h.CameraLabel)
		}
	}
	return nil
}

// ReceiveHealthAlerts reuses Feishu profiles but bypasses object/review filters.
// Alertmanager heartbeats drive reminders, so silences and inhibitions continue
// to stop delivery without an independent reminder timer.
func ReceiveHealthAlerts(ctx context.Context, batch models.AlertmanagerWebhook) (HealthAlertResult, error) {
	h := config.ConfigData.Alerts.Health
	if err := h.Normalize(); err != nil {
		return HealthAlertResult{}, err
	}
	profiles := make(map[int]models.Feishu)
	for _, id := range h.FeishuProfiles {
		if id < 0 || id >= len(config.ConfigData.Alerts.Feishu) || !config.ConfigData.Alerts.Feishu[id].Enabled {
			return HealthAlertResult{}, errors.New("health Feishu profile is not enabled")
		}
		profiles[id] = config.ConfigData.Alerts.Feishu[id]
	}
	if len(profiles) == 0 {
		return HealthAlertResult{}, errors.New("health Feishu profiles are not configured")
	}
	return healthReceiver.receive(ctx, h, batch, profiles, time.Now(), sendHealthAlert)
}

func (r *healthAlertReceiver) receive(ctx context.Context, h models.HealthAlerts, batch models.AlertmanagerWebhook, profiles map[int]models.Feishu, now time.Time, send func(models.Feishu, models.HealthAlert, string) error) (HealthAlertResult, error) {
	var result HealthAlertResult
	if err := h.Normalize(); err != nil {
		return result, err
	}
	if err := ValidateHealthWebhook(h, batch); err != nil {
		return result, err
	}
	initial, _ := time.ParseDuration(h.Reminder.InitialInterval)
	maximum, _ := time.ParseDuration(h.Reminder.MaxInterval)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.load(h.StateFile); err != nil {
		return result, err
	}
	// Retry a failed checkpoint before sending anything else. The in-memory
	// record already includes successful deliveries from the previous attempt.
	if r.dirty {
		if err := r.save(); err != nil {
			return result, err
		}
	}
	var sendErrors []error
	for _, alert := range batch.Alerts {
		if !slices.Contains(h.AlertNames, alert.Labels["alertname"]) {
			result.Skipped++
			continue
		}
		camera := alert.Labels[h.CameraLabel]
		for _, id := range h.FeishuProfiles {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			profile, ok := profiles[id]
			if !ok {
				return result, errors.New("health Feishu profile is unavailable")
			}
			key := healthAlertKey(profile, alert)
			record, exists := r.state.Records[key]
			if slices.Contains(h.ExemptCameras, camera) {
				if exists {
					delete(r.state.Records, key)
					r.dirty = true
				}
				result.Skipped++
				continue
			}
			if exists && alert.StartsAt.Before(record.StartsAt) {
				result.Skipped++
				continue
			}
			if !exists || alert.StartsAt.After(record.StartsAt) {
				record = healthAlertRecord{StartsAt: alert.StartsAt, NextInterval: initial}
			}
			if record.Closed {
				result.Skipped++
				continue
			}
			if alert.Status == "resolved" {
				// Never emit a recovery notification for an incident we did not announce.
				if !record.LastSent.IsZero() {
					if err := send(profile, alert, camera); err != nil {
						sendErrors = append(sendErrors, err)
						continue
					}
					result.Sent++
				} else {
					result.Skipped++
				}
				record.Closed = true
			} else {
				interval := min(maximum, max(initial, record.NextInterval))
				if !record.LastSent.IsZero() && now.Before(record.LastSent.Add(interval)) {
					result.Skipped++
					continue
				}
				if err := send(profile, alert, camera); err != nil {
					sendErrors = append(sendErrors, err)
					continue
				}
				result.Sent++
				if record.LastSent.IsZero() {
					record.NextInterval = initial
				} else if float64(interval) >= float64(maximum)/h.Reminder.Multiplier {
					record.NextInterval = maximum
				} else {
					record.NextInterval = time.Duration(float64(interval) * h.Reminder.Multiplier)
				}
				record.LastSent = now
			}
			record.UpdatedAt = now
			r.state.Records[key] = record
			r.dirty = true
			if err := r.save(); err != nil {
				return result, err
			}
		}
	}
	// Keep tombstones long enough to reject delayed firing deliveries, while
	// bounding storage for incidents whose series labels change over time.
	for key, record := range r.state.Records {
		if record.Closed && now.Sub(record.UpdatedAt) > 30*24*time.Hour {
			delete(r.state.Records, key)
			r.dirty = true
		}
	}
	if r.dirty {
		if err := r.save(); err != nil {
			return result, err
		}
	}
	return result, errors.Join(sendErrors...)
}

func healthAlertKey(profile models.Feishu, alert models.HealthAlert) string {
	// Derive identity from labels instead of trusting the supplied fingerprint.
	data, _ := json.Marshal(struct {
		AppID, ChatID string
		Labels        map[string]string
	}{profile.AppID, profile.ChatID, alert.Labels})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (r *healthAlertReceiver) load(path string) error {
	if r.path == path && r.state.Records != nil {
		return nil
	}
	state := healthAlertState{Version: 1, Records: make(map[string]healthAlertRecord)}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read health alert state: %w", err)
	}
	if err == nil {
		if err := json.Unmarshal(data, &state); err != nil {
			return fmt.Errorf("decode health alert state: %w", err)
		}
		if state.Version != 1 || state.Records == nil {
			return errors.New("unsupported health alert state")
		}
	}
	r.path, r.state, r.dirty = path, state, false
	return nil
}

func (r *healthAlertReceiver) save() error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0755); err != nil {
		return err
	}
	data, err := json.Marshal(r.state)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(r.path), ".health-alert-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), r.path); err != nil {
		return err
	}
	r.dirty = false
	return nil
}

func sendHealthAlert(profile models.Feishu, alert models.HealthAlert, camera string) error {
	cameraName := feishuCameraName(camera)
	if alert.Status == "resolved" {
		// A resolved Prometheus expression can also mean missing telemetry. Require
		// fresh frames before claiming the camera has recovered.
		if err := confirmHealthRecovery(camera); err != nil {
			return err
		}
	}
	feishuMessageMu.Lock()
	defer feishuMessageMu.Unlock()
	return feishuSendCard(profile, healthAlertCard(alert, cameraName))
}

// healthAlertCard renders a camera health notification as a Card JSON 2.0
// message. Alertmanager annotations and internal alert names are deliberately
// omitted: only the display name, state, and incident times are shown.
func healthAlertCard(alert models.HealthAlert, cameraName string) feishuCard {
	resolved := alert.Status == "resolved"
	template := "red"
	state := "持续不可用"
	title := cameraName + " · 摄像头持续不可用"
	footer := "<font color='grey'>Frigate 健康告警 · 由 Frigate-Notify 转发</font>"
	if resolved {
		template = "green"
		state = "已恢复"
		title = cameraName + " · 摄像头已恢复"
		footer = "<font color='grey'>恢复已由 Frigate 实时帧确认 · 由 Frigate-Notify 转发</font>"
	}
	fields := []feishuCardField{
		{Label: "摄像头", Value: cameraName},
		{Label: "状态", Value: state},
		{Label: "开始时间", Value: alert.StartsAt.Local().Format("2006-01-02 15:04:05")},
	}
	if resolved {
		fields = append(fields,
			feishuCardField{Label: "解除时间", Value: alert.EndsAt.Local().Format("2006-01-02 15:04:05")},
			feishuCardField{Label: "持续时长", Value: feishuHumanDuration(alert.EndsAt.Sub(alert.StartsAt))},
		)
	}
	return feishuBuildNoticeCard(title, template, fields, footer)
}

// feishuHumanDuration renders an incident duration in readable Chinese units.
// Seconds are only shown when the incident is shorter than a minute.
func feishuHumanDuration(d time.Duration) string {
	if d <= 0 {
		return "0 秒"
	}
	total := int64(d.Round(time.Second) / time.Second)
	days := total / 86400
	hours := total % 86400 / 3600
	minutes := total % 3600 / 60
	seconds := total % 60
	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%d 天", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%d 小时", hours))
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%d 分钟", minutes))
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%d 秒", seconds))
	}
	return strings.Join(parts, " ")
}

func confirmHealthRecovery(camera string) error {
	response, err := util.HTTPGet(strings.TrimRight(config.ConfigData.Frigate.Server, "/")+"/api/stats", config.ConfigData.Frigate.Insecure, "", config.ConfigData.Frigate.Headers...)
	if err != nil {
		return fmt.Errorf("verify camera recovery: %w", err)
	}
	var stats struct {
		Cameras map[string]struct {
			CameraFPS float64 `json:"camera_fps"`
		} `json:"cameras"`
		Service struct {
			LastUpdated float64 `json:"last_updated"`
		} `json:"service"`
	}
	if err := json.Unmarshal([]byte(response), &stats); err != nil {
		return err
	}
	age := float64(time.Now().Unix()) - stats.Service.LastUpdated
	if age < -30 || age > 120 || stats.Cameras[camera].CameraFPS <= 0 {
		return errors.New("camera recovery is not confirmed by fresh Frigate frames")
	}
	return nil
}
