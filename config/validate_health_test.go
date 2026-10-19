package config

import (
	"github.com/0x2142/frigate-notify/models"
	"testing"
)

func TestValidateHealthAlerts(t *testing.T) {
	c := Config{App: models.App{API: models.API{Enabled: true}}, Alerts: models.Alerts{Health: models.HealthAlerts{Enabled: true, FeishuProfiles: []int{0}}, Feishu: []models.Feishu{{AlertCommon: models.AlertCommon{Enabled: true}}}}}
	if errs := c.validateHealthAlerts(); len(errs) != 0 {
		t.Fatal(errs)
	}
	if c.Alerts.Health.Reminder.InitialInterval != "15m" || c.Alerts.Health.CameraLabel != "camera_name" {
		t.Fatal("missing defaults")
	}
	for _, test := range []struct {
		name   string
		change func(*Config)
	}{
		{"api disabled", func(c *Config) { c.App.API.Enabled = false }},
		{"no profiles", func(c *Config) { c.Alerts.Health.FeishuProfiles = nil }},
		{"bad profile", func(c *Config) { c.Alerts.Health.FeishuProfiles = []int{2} }},
		{"duplicate profile", func(c *Config) { c.Alerts.Health.FeishuProfiles = []int{0, 0} }},
		{"bad duration", func(c *Config) { c.Alerts.Health.Reminder.InitialInterval = "tomorrow" }},
		{"bad cap", func(c *Config) { c.Alerts.Health.Reminder.MaxInterval = "1m" }},
		{"bad multiplier", func(c *Config) { c.Alerts.Health.Reminder.Multiplier = -1 }},
		{"blank exemption", func(c *Config) { c.Alerts.Health.ExemptCameras = []string{" "} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed := c
			test.change(&changed)
			if len(changed.validateHealthAlerts()) == 0 {
				t.Fatal("invalid config accepted")
			}
		})
	}
}
