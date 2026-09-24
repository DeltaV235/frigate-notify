package config

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/0x2142/frigate-notify/models"
)

func TestValidateFeishuTimelapseFields(t *testing.T) {
	lat, lon := 37.7749, -122.4194
	tests := []struct {
		name      string
		task      models.Timelapse
		latitude  *float64
		longitude *float64
		wantError string
	}{
		{
			name:      "valid solar schedule",
			task:      models.Timelapse{Camera: "garden", Trigger: "sunset", Period: "sunrise_sunset"},
			latitude:  &lat,
			longitude: &lon,
		},
		{
			name: "valid custom cross midnight",
			task: models.Timelapse{Camera: "garden", Trigger: "20:30", Period: "custom", Start: "22:00", End: "06:00"},
		},
		{
			name: "valid keyframe sampling",
			task: models.Timelapse{Camera: "garden", Trigger: "20:30", Period: "custom", Start: "18:00", End: "20:00", FrameSampling: "keyframes"},
		},
		{
			name:      "invalid frame sampling",
			task:      models.Timelapse{Camera: "garden", Trigger: "20:30", Period: "custom", Start: "18:00", End: "20:00", FrameSampling: "random"},
			wantError: "frame_sampling must be",
		},
		{
			name:      "invalid trigger",
			task:      models.Timelapse{Camera: "garden", Trigger: "dusk", Period: "custom", Start: "22:00", End: "06:00"},
			wantError: "trigger must be",
		},
		{
			name:      "invalid clock",
			task:      models.Timelapse{Camera: "garden", Trigger: "25:10", Period: "custom", Start: "22:00", End: "06:00"},
			wantError: "trigger must be",
		},
		{
			name:      "missing solar coordinates",
			task:      models.Timelapse{Camera: "garden", Trigger: "sunrise", Period: "sunrise_sunset"},
			wantError: "needs latitude and longitude",
		},
		{
			name:      "custom period requires valid times",
			task:      models.Timelapse{Camera: "garden", Trigger: "20:00", Period: "custom", Start: "8:00", End: "19:00"},
			wantError: "custom start must be a valid HH:MM",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := Config{Alerts: models.Alerts{Feishu: []models.Feishu{{Latitude: test.latitude, Longitude: test.longitude, Timelapses: []models.Timelapse{test.task}}}}}
			errs := c.validateFeishuTimelapseFields(0)
			joined := strings.Join(errs, "\n")
			if test.wantError == "" && len(errs) > 0 {
				t.Fatalf("unexpected validation errors: %s", joined)
			}
			if test.wantError != "" && !strings.Contains(joined, test.wantError) {
				t.Fatalf("errors %q do not contain %q", joined, test.wantError)
			}
		})
	}
}

func TestValidateFeishuTimelapseCameraNames(t *testing.T) {
	profile := &models.Feishu{Timelapses: []models.Timelapse{
		{Camera: "garden"},
		{Camera: "porch"},
	}}
	cameras := map[string]json.RawMessage{"garden": json.RawMessage(`{}`)}
	errs := validateFeishuTimelapseCameras(2, profile, cameras)
	if len(errs) != 1 || !strings.Contains(errs[0], `unknown Frigate camera "porch"`) {
		t.Fatalf("unexpected camera validation errors: %v", errs)
	}
}
