package models

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// HealthAlerts is independent of object/review notification filters.
type HealthAlerts struct {
	Enabled        bool           `koanf:"enabled" json:"enabled" default:"false"`
	CameraLabel    string         `koanf:"camera_label" json:"camera_label,omitempty" default:"camera_name"`
	AlertNames     []string       `koanf:"alert_names" json:"alert_names,omitempty"`
	ExemptCameras  []string       `koanf:"exempt_cameras" json:"exempt_cameras,omitempty" doc:"Exact Frigate camera IDs exempt from all health notifications"`
	FeishuProfiles []int          `koanf:"feishu_profiles" json:"feishu_profiles,omitempty" doc:"Zero-based Feishu profile indexes used for health notifications"`
	StateFile      string         `koanf:"state_file" json:"state_file,omitempty" default:"/app/log/health-alert-state.json"`
	Reminder       HealthReminder `koanf:"reminder" json:"reminder"`
}

type HealthReminder struct {
	Strategy        string  `koanf:"strategy" json:"strategy,omitempty" default:"exponential"`
	InitialInterval string  `koanf:"initial_interval" json:"initial_interval,omitempty" default:"15m"`
	Multiplier      float64 `koanf:"multiplier" json:"multiplier,omitempty" default:"2"`
	MaxInterval     string  `koanf:"max_interval" json:"max_interval,omitempty" default:"4h"`
}

// Normalize fills omitted settings and checks the reminder policy without I/O.
func (h *HealthAlerts) Normalize() error {
	if h.CameraLabel == "" {
		h.CameraLabel = "camera_name"
	}
	if len(h.AlertNames) == 0 {
		h.AlertNames = []string{"FrigateCameraUnavailable"}
	}
	if h.StateFile == "" {
		h.StateFile = "/app/log/health-alert-state.json"
	}
	if h.Reminder.Strategy == "" {
		h.Reminder.Strategy = "exponential"
	}
	if h.Reminder.InitialInterval == "" {
		h.Reminder.InitialInterval = "15m"
	}
	if h.Reminder.Multiplier == 0 {
		h.Reminder.Multiplier = 2
	}
	if h.Reminder.MaxInterval == "" {
		h.Reminder.MaxInterval = "4h"
	}
	initial, err := time.ParseDuration(h.Reminder.InitialInterval)
	if err != nil || initial < time.Second {
		return fmt.Errorf("health reminder initial_interval must be at least 1s")
	}
	maximum, err := time.ParseDuration(h.Reminder.MaxInterval)
	if err != nil || maximum < initial {
		return fmt.Errorf("health reminder max_interval must be at least initial_interval")
	}
	if h.Reminder.Strategy != "exponential" {
		return fmt.Errorf("health reminder strategy must be exponential")
	}
	if math.IsNaN(h.Reminder.Multiplier) || math.IsInf(h.Reminder.Multiplier, 0) || h.Reminder.Multiplier < 1 || h.Reminder.Multiplier > 16 {
		return fmt.Errorf("health reminder multiplier must be between 1 and 16")
	}
	for _, list := range [][]string{h.ExemptCameras, h.AlertNames} {
		for _, id := range list {
			if strings.TrimSpace(id) != id || id == "" {
				return fmt.Errorf("health camera IDs and alert names must be nonempty and have no surrounding whitespace")
			}
		}
	}
	return nil
}

// AlertmanagerWebhook accepts the standard v4 webhook, including additional
// fields retained here so Huma does not reject ordinary Alertmanager payloads.
type AlertmanagerWebhook struct {
	Version            string            `json:"version,omitempty"`
	GroupKey           string            `json:"groupKey,omitempty"`
	TruncatedAlerts    int               `json:"truncatedAlerts,omitempty"`
	Status             string            `json:"status"`
	Receiver           string            `json:"receiver,omitempty"`
	GroupLabels        map[string]string `json:"groupLabels,omitempty"`
	RouteLabels        map[string]string `json:"routeLabels,omitempty"`
	CommonLabels       map[string]string `json:"commonLabels,omitempty"`
	CommonAnnotations  map[string]string `json:"commonAnnotations,omitempty"`
	ExternalURL        string            `json:"externalURL,omitempty"`
	NotificationReason string            `json:"notification_reason,omitempty"`
	Alerts             []HealthAlert     `json:"alerts" minItems:"1" maxItems:"100"`
}

type HealthAlert struct {
	Status       string            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations,omitempty"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt,omitempty"`
	GeneratorURL string            `json:"generatorURL,omitempty"`
	Fingerprint  string            `json:"fingerprint,omitempty"`
}
