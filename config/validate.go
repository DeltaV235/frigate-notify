package config

import (
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/0x2142/frigate-notify/models"
	"github.com/0x2142/frigate-notify/util"
	"github.com/rs/zerolog/log"
)

func (c *Config) Validate() []string {
	var validationErrors []string
	log.Debug().Msg("Starting config validation...")

	// Check Frigate Connectivity
	if results := c.validateFrigateServer(); len(results) > 0 {
		validationErrors = append(validationErrors, results...)
	}

	// Validate App Mode
	if results := c.validateAppMode(); len(results) > 0 {
		validationErrors = append(validationErrors, results...)
	}

	// Validate API settings
	if c.App.API.Enabled {
		if results := c.validateAPI(); len(results) > 0 {
			validationErrors = append(validationErrors, results...)
		}
	}

	// Validate Internal settings
	c.validateInternal()
	validationErrors = append(validationErrors, c.validateHealthAlerts()...)

	// Validate Frigate polling method
	if results := c.validateFrigatePolling(); len(results) > 0 {
		validationErrors = append(validationErrors, results...)
	}

	// Validate MQTT settings
	if c.Frigate.MQTT.Enabled {
		if results := c.validateMQTT(); len(results) > 0 {
			validationErrors = append(validationErrors, results...)
		}
	}

	// Check / Log info on Camera exclusions
	c.validateCameraExclusions()

	// Validate Quiet Hours Config
	if results := c.validateQuietHours(); len(results) > 0 {
		validationErrors = append(validationErrors, results...)
	}

	// Validate alert general section settings
	if results := c.validateAlertGeneral(); len(results) > 0 {
		validationErrors = append(validationErrors, results...)
	}

	// Validate Zone Filters
	if results := c.validateZoneFilters(); len(results) > 0 {
		validationErrors = append(validationErrors, results...)
	}

	// Validate Label Filters
	if results := c.validateLabelFiltering(); len(results) > 0 {
		validationErrors = append(validationErrors, results...)
	}

	// Validate Apprise API
	Internal.Status.Notifications.AppriseAPI = make([]models.NotifierStatus, len(c.Alerts.AppriseAPI))
	for id, profile := range c.Alerts.AppriseAPI {
		Internal.Status.Notifications.AppriseAPI[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateAppriseAPI(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Discord
	Internal.Status.Notifications.Discord = make([]models.NotifierStatus, len(c.Alerts.Discord))
	for id, profile := range c.Alerts.Discord {
		Internal.Status.Notifications.Discord[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateDiscord(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Feishu
	Internal.Status.Notifications.Feishu = make([]models.NotifierStatus, len(c.Alerts.Feishu))
	for id, profile := range c.Alerts.Feishu {
		Internal.Status.Notifications.Feishu[id].InitNotifStatus(id, profile.Enabled)
		if results := c.validateFeishuTimelapses(id); len(results) > 0 {
			validationErrors = append(validationErrors, results...)
		}
		if profile.Enabled {
			if results := c.validateFeishu(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Gotify
	Internal.Status.Notifications.Gotify = make([]models.NotifierStatus, len(c.Alerts.Gotify))
	for id, profile := range c.Alerts.Gotify {
		Internal.Status.Notifications.Gotify[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateGotify(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Matrix
	Internal.Status.Notifications.Matrix = make([]models.NotifierStatus, len(c.Alerts.Matrix))
	for id, profile := range c.Alerts.Matrix {
		Internal.Status.Notifications.Matrix[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateMatrix(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Mattermost
	Internal.Status.Notifications.Mattermost = make([]models.NotifierStatus, len(c.Alerts.Mattermost))
	for id, profile := range c.Alerts.Mattermost {
		Internal.Status.Notifications.Mattermost[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateMattermost(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Ntfy
	Internal.Status.Notifications.Ntfy = make([]models.NotifierStatus, len(c.Alerts.Ntfy))
	for id, profile := range c.Alerts.Ntfy {
		Internal.Status.Notifications.Ntfy[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateNtfy(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Pushover
	Internal.Status.Notifications.Pushover = make([]models.NotifierStatus, len(c.Alerts.Pushover))
	for id, profile := range c.Alerts.Pushover {
		Internal.Status.Notifications.Pushover[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validatePushover(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Signal
	Internal.Status.Notifications.Signal = make([]models.NotifierStatus, len(c.Alerts.Signal))
	for id, profile := range c.Alerts.Signal {
		Internal.Status.Notifications.Signal[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateSignal(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate SMTP
	Internal.Status.Notifications.SMTP = make([]models.NotifierStatus, len(c.Alerts.SMTP))
	for id, profile := range c.Alerts.SMTP {
		Internal.Status.Notifications.SMTP[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateSMTP(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Telegram
	Internal.Status.Notifications.Telegram = make([]models.NotifierStatus, len(c.Alerts.Telegram))
	for id, profile := range c.Alerts.Telegram {
		Internal.Status.Notifications.Telegram[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateTelegram(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate Webhook
	Internal.Status.Notifications.Webhook = make([]models.NotifierStatus, len(c.Alerts.Webhook))
	for id, profile := range c.Alerts.Webhook {
		Internal.Status.Notifications.Webhook[id].InitNotifStatus(id, profile.Enabled)
		if profile.Enabled {
			if results := c.validateWebhook(id); len(results) > 0 {
				validationErrors = append(validationErrors, results...)
			}
		}
	}

	// Validate that at least one alert profile is enabled
	if result := c.validateAlertingEnabled(); result != "" {
		validationErrors = append(validationErrors, result)
	}

	// Validate app health check / monitoring config
	if c.Monitor.Enabled {
		if results := c.validateAppMonitoring(); len(results) > 0 {
			validationErrors = append(validationErrors, results...)
		}
	}
	return validationErrors
}

func (c *Config) validateFeishuTimelapses(id int) []string {
	errs := c.validateFeishuTimelapseFields(id)
	if len(errs) > 0 {
		return errs
	}
	profile := &c.Alerts.Feishu[id]
	if len(profile.Timelapses) == 0 {
		return nil
	}

	// Camera names are validated against Frigate's active config, so typos fail at
	// startup instead of producing a daily export error.
	response, err := util.HTTPGet(c.Frigate.Server+"/api/config", c.Frigate.Insecure, "", c.Frigate.Headers...)
	if err != nil {
		return []string{fmt.Sprintf("Unable to validate Feishu timelapse cameras for profile %v: %v", id, err)}
	}
	var frigateConfig struct {
		Cameras map[string]json.RawMessage `json:"cameras"`
	}
	if err := json.Unmarshal(response, &frigateConfig); err != nil {
		return []string{fmt.Sprintf("Unable to parse Frigate camera config for Feishu timelapses, profile %v: %v", id, err)}
	}
	return validateFeishuTimelapseCameras(id, profile, frigateConfig.Cameras)
}

func (c *Config) validateFeishuTimelapseFields(id int) []string {
	profile := &c.Alerts.Feishu[id]
	if len(profile.Timelapses) == 0 {
		return nil
	}

	var errs []string
	needsSolar := false
	seen := make(map[string]bool, len(profile.Timelapses))
	for taskID := range profile.Timelapses {
		task := &profile.Timelapses[taskID]
		task.Camera = strings.TrimSpace(task.Camera)
		task.Trigger = strings.ToLower(strings.TrimSpace(task.Trigger))
		task.Period = strings.ToLower(strings.TrimSpace(task.Period))
		task.Start = strings.TrimSpace(task.Start)
		task.End = strings.TrimSpace(task.End)
		task.Collection = strings.TrimSpace(task.Collection)
		task.DeletePolicy = strings.ToLower(strings.TrimSpace(task.DeletePolicy))
		if task.DeletePolicy == "" {
			task.DeletePolicy = "after_send"
		}
		task.Encoder = strings.ToLower(strings.TrimSpace(task.Encoder))
		if task.Encoder == "" {
			task.Encoder = "auto"
		}
		task.FrameSampling = strings.ToLower(strings.TrimSpace(task.FrameSampling))
		if task.FrameSampling == "" {
			task.FrameSampling = "auto"
		}
		if task.FPS == 0 {
			task.FPS = 15
		}
		if task.DurationSeconds == 0 {
			task.DurationSeconds = 60
		}
		prefix := fmt.Sprintf("Feishu timelapses task %v, profile %v", taskID, id)

		if task.Camera == "" {
			errs = append(errs, prefix+": camera is required")
		}
		switch task.Trigger {
		case "sunrise", "sunset":
			needsSolar = true
		default:
			if !validTimelapseClock(task.Trigger) {
				errs = append(errs, prefix+": trigger must be sunrise, sunset, or a valid HH:MM time")
			}
		}
		switch task.Period {
		case "sunrise_sunset", "sunset_sunrise":
			needsSolar = true
		case "custom":
			if !validTimelapseClock(task.Start) {
				errs = append(errs, prefix+": custom start must be a valid HH:MM time")
			}
			if !validTimelapseClock(task.End) {
				errs = append(errs, prefix+": custom end must be a valid HH:MM time")
			}
		default:
			errs = append(errs, prefix+": period must be sunrise_sunset, sunset_sunrise, or custom")
		}
		if task.Period != "custom" && (task.Start != "" || task.End != "") {
			errs = append(errs, prefix+": start and end are only valid for period custom")
		}
		if task.Title != "" {
			if _, err := template.New("timelapse-title").Parse(task.Title); err != nil {
				errs = append(errs, prefix+": invalid title template: "+err.Error())
			}
		}
		if utf8.RuneCountInString(task.Collection) > 100 {
			errs = append(errs, prefix+": collection must be at most 100 characters")
		}
		switch task.DeletePolicy {
		case "after_send", "never":
			if task.RetentionDays != 0 {
				errs = append(errs, prefix+": retention_days is only valid with delete_policy rolling")
			}
		case "rolling":
			if task.RetentionDays <= 0 || task.RetentionDays > 3650 || math.IsNaN(task.RetentionDays) || math.IsInf(task.RetentionDays, 0) {
				errs = append(errs, prefix+": rolling delete_policy requires retention_days between 0 and 3650")
			}
		default:
			errs = append(errs, prefix+": delete_policy must be after_send, never, or rolling")
		}
		if task.FPS < 1 || task.FPS > 60 {
			errs = append(errs, prefix+": fps must be between 1 and 60")
		}
		if task.Height != 0 && (task.Height < 144 || task.Height > 2160 || task.Height%2 != 0) {
			errs = append(errs, prefix+": height must be an even number between 144 and 2160, or omitted for native resolution")
		}
		if task.Encoder != "auto" && task.Encoder != "gpu" && task.Encoder != "cpu" {
			errs = append(errs, prefix+": encoder must be auto, gpu, or cpu")
		}
		if task.FrameSampling != "auto" && task.FrameSampling != "keyframes" && task.FrameSampling != "full" {
			errs = append(errs, prefix+": frame_sampling must be auto, keyframes, or full")
		}
		if task.DurationSeconds < 1 || task.DurationSeconds > 600 {
			errs = append(errs, prefix+": duration_seconds must be between 1 and 600")
		}

		key := strings.Join([]string{task.Camera, task.Trigger, task.Period, task.Start, task.End}, "|")
		if seen[key] {
			errs = append(errs, prefix+": duplicate timelapse task")
		}
		seen[key] = true
	}

	if (profile.Latitude == nil) != (profile.Longitude == nil) {
		errs = append(errs, fmt.Sprintf("Feishu profile %v must configure both latitude and longitude", id))
	}
	if profile.Latitude != nil && (*profile.Latitude < -90 || *profile.Latitude > 90) {
		errs = append(errs, fmt.Sprintf("Feishu profile %v latitude must be between -90 and 90", id))
	}
	if profile.Longitude != nil && (*profile.Longitude < -180 || *profile.Longitude > 180) {
		errs = append(errs, fmt.Sprintf("Feishu profile %v longitude must be between -180 and 180", id))
	}
	if needsSolar && (profile.Latitude == nil || profile.Longitude == nil) {
		errs = append(errs, fmt.Sprintf("Feishu profile %v needs latitude and longitude for sunrise/sunset timelapse tasks", id))
	}

	return errs
}

func validTimelapseClock(value string) bool {
	if len(value) != len("15:04") {
		return false
	}
	_, err := time.Parse("15:04", value)
	return err == nil
}

func validateFeishuTimelapseCameras(id int, profile *models.Feishu, cameras map[string]json.RawMessage) []string {
	var errs []string
	for taskID, task := range profile.Timelapses {
		if task.Camera != "" {
			if _, ok := cameras[task.Camera]; !ok {
				errs = append(errs, fmt.Sprintf("Feishu timelapses task %v, profile %v: unknown Frigate camera %q", taskID, id, task.Camera))
			}
		}
	}
	return errs
}

func (c *Config) validateAppMode() []string {
	var appErrors []string
	if c.App.Mode == "" {
		c.App.Mode = "reviews"
	}
	if strings.ToLower(c.App.Mode) != "events" && strings.ToLower(c.App.Mode) != "reviews" {
		appErrors = append(appErrors, "MQTT mode must be 'events' or 'reviews'")
	}
	if Internal.FrigateVersion < 14 && strings.ToLower(c.App.Mode) == "reviews" {
		appErrors = append(appErrors, "Frigate must be version 0.14 or higher to use 'reviews' mode. Please use 'events' mode or update Frigate.")
	}
	log.Debug().Msgf("App mode: %v", c.App.Mode)
	return appErrors
}

func (c *Config) validateAPI() []string {
	var apiErrors []string
	if c.App.API.Port == 0 {
		c.App.API.Port = 8000
	}
	if c.App.API.Port <= 0 || c.App.API.Port > 65535 {
		apiErrors = append(apiErrors, "Invalid API port")
	}

	return apiErrors
}

func (c *Config) validateInternal() {
	// Set defaults
	if c.App.Internal.HTTP.Timeout == 0 {
		c.App.Internal.HTTP.Timeout = 10
	}
	if c.App.Internal.HTTP.Attempts == 0 {
		c.App.Internal.HTTP.Attempts = 6
	}
	util.HTTPMaxAttempts = c.App.Internal.HTTP.Attempts
	util.HTTPTimeout = c.App.Internal.HTTP.Timeout
}

func (c *Config) validateFrigatePolling() []string {
	var pollingErrors []string
	webapi := c.Frigate.WebAPI.Enabled
	mqtt := c.Frigate.MQTT.Enabled

	if c.Frigate.WebAPI.Interval == 0 {
		c.Frigate.WebAPI.Interval = 30
	}

	// Check that only one polling method is configured
	if (webapi && mqtt) || (!webapi && !mqtt) {
		pollingErrors = append(pollingErrors, "Please configure only one polling method: Frigate Web API or MQTT")
	}
	if webapi {
		log.Debug().Msgf("Event polling method: Web API")
	}
	if mqtt {
		log.Debug().Msgf("Event polling method: MQTT")
	}

	// Warn on test mode being enabled
	if c.Frigate.WebAPI.Enabled && c.Frigate.WebAPI.TestMode {
		log.Warn().Msg("~~~~~~~~~~~~~~~~~~~")
		log.Warn().Msg("WARNING: Test Mode is enabled.")
		log.Warn().Msg("This is intended for development only & will only query Frigate for the last event.")
		log.Warn().Msg("Do not enable this in production! App will not accurately check for events.")
		log.Warn().Msg("~~~~~~~~~~~~~~~~~~~")
	}

	return pollingErrors
}

func (c *Config) validateFrigateServer() []string {
	var err error
	var connectivityErrors []string

	url := c.Frigate.Server
	max_attempts := c.Frigate.StartupCheck.Attempts
	interval := c.Frigate.StartupCheck.Interval

	if max_attempts == 0 {
		max_attempts = 5
	}
	if interval == 0 {
		interval = 30
	}

	if c.Frigate.Server == "" {
		connectivityErrors = append(connectivityErrors, "No Frigate server specified!")
		return connectivityErrors
	}

	// Check if Frigate server URL contains protocol, assume HTTP if not specified
	if !strings.Contains(url, "http://") && !strings.Contains(url, "https://") {
		log.Warn().Msgf("No protocol specified on Frigate server URL, so we'll try http://%s. If this is incorrect, please adjust the config file.", c.Frigate.Server)
		c.Frigate.Server = fmt.Sprintf("http://%s", url)
		url = c.Frigate.Server
	}

	// Check Public / External URL if set
	if c.Frigate.PublicURL != "" {
		if !strings.Contains(c.Frigate.PublicURL, "http://") && !strings.Contains(c.Frigate.PublicURL, "https://") {
			connectivityErrors = append(connectivityErrors, "Public URL must include http:// or https://")
		}
	} else {
		// If Public URL not explicitly set, use local Frigate URL
		c.Frigate.PublicURL = c.Frigate.Server
	}
	// Save Frigate server for auth checks
	util.FrigateServer = c.Frigate.Server
	util.FrigateInsecure = c.Frigate.Insecure

	// Set HTTP User Agent
	util.AppUserAgent = "Frigate-Notify/" + Internal.AppVersion

	// Check username & password set
	if c.Frigate.Username != "" && c.Frigate.Password == "" {
		connectivityErrors = append(connectivityErrors, "Frigate username & password must be specified")
		return connectivityErrors
	}
	if c.Frigate.Username != "" && c.Frigate.Password != "" {
		log.Debug().Msg("Frigate authentication: enabled")
		util.AuthEnabled = true
		util.FrigateUser = c.Frigate.Username
		util.FrigatePass = c.Frigate.Password
	}

	// Check HTTP header template syntax
	if msg := validateTemplate("Frigate HTTP Headers", c.Alerts.General.Title); msg != "" {
		connectivityErrors = append(connectivityErrors, msg)
	}

	// Test connectivity to Frigate
	log.Debug().Msg("Checking connection to Frigate server...")
	current_attempt := 1
	var version int
	for current_attempt < max_attempts {
		version, err = util.GetFrigateVersion(c.Frigate.Headers)
		if err != nil {
			Internal.Status.Frigate.API = "unreachable"
			log.Warn().
				Err(err).
				Int("attempt", current_attempt).
				Int("max_tries", max_attempts).
				Int("interval", interval).
				Msgf("Cannot reach Frigate server at %v", url)
			time.Sleep(time.Duration(interval) * time.Second)
			current_attempt += 1
		} else {
			Internal.FrigateVersion = version
			break
		}
	}
	if current_attempt == max_attempts {
		Internal.Status.Frigate.API = "unreachable"
		log.Error().
			Err(err).
			Msgf("Max attempts reached - Cannot reach Frigate server at %v", url)
		connectivityErrors = append(connectivityErrors, "Max attempts reached - Cannot reach Frigate server at "+url)
	}

	log.Info().Msgf("Successfully connected to %v", url)
	Internal.Status.Frigate.API = "ok"
	log.Debug().Msgf("Frigate server version: %v", Internal.FrigateVersion)
	return connectivityErrors
}

func (c *Config) validateMQTT() []string {
	var configErrors []string
	// Check MQTT Config
	log.Debug().Msg("MQTT Enabled.")
	if c.Frigate.MQTT.ClientID == "" {
		c.Frigate.MQTT.ClientID = "frigate-notify"
	}
	if c.Frigate.MQTT.Server == "" {
		configErrors = append(configErrors, "No MQTT server address specified")
	}
	if c.Frigate.MQTT.Port == 0 {
		c.Frigate.MQTT.Port = 1883
	}
	if c.Frigate.MQTT.TopicPrefix == "" {
		c.Frigate.MQTT.TopicPrefix = "frigate"
	}
	if c.Frigate.MQTT.Username != "" && c.Frigate.MQTT.Password == "" {
		configErrors = append(configErrors, "MQTT user provided, but no password")
	}

	return configErrors
}

func (c *Config) validateCameraExclusions() {
	// Check for camera exclusions
	if len(c.Frigate.Cameras.Exclude) > 0 {
		log.Debug().Msg("Cameras to exclude from alerting:")
		for _, c := range c.Frigate.Cameras.Exclude {
			log.Debug().Msgf(" - %v", c)
		}
	}
}

func (c *Config) validateQuietHours() []string {
	var quietHoursErrors []string
	// Check quiet hours config
	if c.Alerts.Quiet.Start != "" || c.Alerts.Quiet.End != "" {
		timeformat := "15:04"
		validstart := true
		validend := true
		if _, ok := time.Parse(timeformat, c.Alerts.Quiet.Start); ok != nil {
			quietHoursErrors = append(quietHoursErrors, "Start time for quiet hours does not match format: 00:00")
			validstart = false
		}
		if _, ok := time.Parse(timeformat, c.Alerts.Quiet.End); ok != nil {
			quietHoursErrors = append(quietHoursErrors, "End time for quiet hours does not match format: 00:00")
			validend = false
		}
		if validstart && validend {
			log.Debug().Msgf("Quiet hours enabled. Start: %v, End: %v", c.Alerts.Quiet.Start, c.Alerts.Quiet.End)
		}
	}
	return quietHoursErrors
}

func (c *Config) validateAlertGeneral() []string {
	var alertErrors []string
	if c.Alerts.General.Title == "" {
		c.Alerts.General.Title = "Frigate Alert"
	}
	// Check action on no snapshot available
	if c.Alerts.General.NoSnap == "" {
		c.Alerts.General.NoSnap = "allow"
	}
	if strings.ToLower(c.Alerts.General.NoSnap) != "allow" && strings.ToLower(c.Alerts.General.NoSnap) != "drop" {
		alertErrors = append(alertErrors, "Option for nosnap must be 'allow' or 'drop'")
	} else {
		log.Debug().Msgf("Events without a snapshot: %v", strings.ToLower(c.Alerts.General.NoSnap))
	}

	// Check action on audio-only events
	if c.Alerts.General.AudioOnly == "" {
		c.Alerts.General.AudioOnly = "allow"
	}
	if strings.ToLower(c.Alerts.General.AudioOnly) != "allow" && strings.ToLower(c.Alerts.General.AudioOnly) != "drop" {
		alertErrors = append(alertErrors, "Option for audio_only must be 'allow' or 'drop'")
	} else {
		log.Debug().Msgf("Audio-only events: %v", strings.ToLower(c.Alerts.General.AudioOnly))
	}

	// Notify_Once
	log.Debug().Msgf("Notify only once per event: %v", c.Alerts.General.NotifyOnce)

	// Notify_Detections
	log.Debug().Msgf("Notify on Detections: %v", c.Alerts.General.NotifyDetections)

	// Check title template syntax
	if msg := validateTemplate("Alert Title", c.Alerts.General.Title); msg != "" {
		alertErrors = append(alertErrors, msg)
	}
	if c.Alerts.General.MaxSnapRetry == 0 {
		c.Alerts.General.MaxSnapRetry = 10
	}
	log.Debug().Msgf("Max retry attempts for snapshots: %v", c.Alerts.General.MaxSnapRetry)

	return alertErrors
}

func (c *Config) validateZoneFilters() []string {
	var filterErrors []string
	// Check Zone filtering config
	if c.Alerts.Zones.Unzoned == "" {
		c.Alerts.Zones.Unzoned = "allow"
	}
	if strings.ToLower(c.Alerts.Zones.Unzoned) != "allow" && strings.ToLower(c.Alerts.Zones.Unzoned) != "drop" {
		filterErrors = append(filterErrors, "Option for unzoned events must be 'allow' or 'drop'")
	} else {
		log.Debug().Msgf("Events outside a zone: %v", strings.ToLower(c.Alerts.Zones.Unzoned))
	}

	if len(c.Alerts.Zones.Allow) > 0 {
		log.Debug().Msg("Zones to generate alerts for:")
		for _, c := range c.Alerts.Zones.Allow {
			log.Debug().Msgf(" - %v", c)
		}
	} else {
		log.Debug().Msg("All zones included in alerts")
	}
	if len(c.Alerts.Zones.Block) > 0 {
		log.Debug().Msg("Zones to exclude from alerting:")
		for _, c := range c.Alerts.Zones.Block {
			log.Debug().Msgf(" - %v", c)
		}
	} else {
		log.Debug().Msg("No zones excluded")
	}
	return filterErrors
}

func (c *Config) validateLabelFiltering() []string {
	var labelErrors []string
	// Check Label filtering config
	if c.Alerts.Labels.MinScore > 0 {
		log.Debug().Msgf("Label required minimum score: %v", c.Alerts.Labels.MinScore)
	}
	if len(c.Alerts.Labels.Allow) > 0 {
		log.Debug().Msg("Labels to generate alerts for:")
		for _, c := range c.Alerts.Labels.Allow {
			log.Debug().Msgf(" - %v", c)
		}
	} else {
		log.Debug().Msg("All labels included in alerts")
	}
	if len(c.Alerts.Labels.Block) > 0 {
		log.Debug().Msg("Labels to exclude from alerting:")
		for _, c := range c.Alerts.Labels.Block {
			log.Debug().Msgf(" - %v", c)
		}
	} else {
		log.Debug().Msg("No labels excluded")
	}

	// Check Subabel filtering config
	if len(c.Alerts.SubLabels.Allow) > 0 {
		log.Debug().Msg("Sublabels to generate alerts for:")
		for _, c := range c.Alerts.SubLabels.Allow {
			log.Debug().Msgf(" - %v", c)
		}
	} else {
		log.Debug().Msg("All Sublabels included in alerts")
	}
	if len(c.Alerts.SubLabels.Block) > 0 {
		log.Debug().Msg("Sublabels to exclude from alerting:")
		for _, c := range c.Alerts.SubLabels.Block {
			log.Debug().Msgf(" - %v", c)
		}
	} else {
		log.Debug().Msg("No Sublabels excluded")
	}

	// Check license plate filtering config
	log.Debug().Msgf("Wait for license plate recognition: %v", c.Alerts.LicensePlate.Enabled)
	if len(c.Alerts.LicensePlate.Allow) > 0 {
		log.Debug().Msg("license plates to generate alerts for:")
		for _, c := range c.Alerts.LicensePlate.Allow {
			log.Debug().Msgf(" - %v", c)
		}
	} else {
		log.Debug().Msg("All license plates included in alerts")
	}
	if len(c.Alerts.LicensePlate.Block) > 0 {
		log.Debug().Msg("License plates to exclude from alerting:")
		for _, c := range c.Alerts.LicensePlate.Block {
			log.Debug().Msgf(" - %v", c)
		}
	} else {
		log.Debug().Msg("No license plates excluded")
	}

	return labelErrors
}

func (c *Config) validateAppriseAPI(id int) []string {
	var appriseapiErrors []string
	log.Debug().Msgf("Alerting enabled for Apprise API profile ID %v", id)
	if c.Alerts.AppriseAPI[id].Server == "" {
		appriseapiErrors = append(appriseapiErrors, fmt.Sprintf("No Apprise API server specified! Profile ID %v", id))
	}
	if c.Alerts.AppriseAPI[id].Token == "" && len(c.Alerts.AppriseAPI[id].URLs) == 0 {
		appriseapiErrors = append(appriseapiErrors, fmt.Sprintf("No Apprise API token or notification URLs specified! Profile ID %v", id))
	}
	if c.Alerts.AppriseAPI[id].Token != "" && len(c.Alerts.AppriseAPI[id].URLs) != 0 {
		appriseapiErrors = append(appriseapiErrors, fmt.Sprintf("Only Apprise API token or notification URLs may be configured, not both! Profile ID %v", id))
	}
	if c.Alerts.AppriseAPI[id].Token != "" && len(c.Alerts.AppriseAPI[id].Tags) == 0 {
		appriseapiErrors = append(appriseapiErrors, fmt.Sprintf("If using Apprise API token, tags must also be configured! Profile ID %v", id))
	}

	// Check if Apprise API server URL contains protocol, assume HTTP if not specified
	if !strings.Contains(c.Alerts.AppriseAPI[id].Server, "http://") && !strings.Contains(c.Alerts.AppriseAPI[id].Server, "https://") {
		log.Debug().Msgf("No protocol specified on Apprise API Server. Assuming http://. If this is incorrect, please adjust the config file. Profile ID %v", id)
		c.Alerts.AppriseAPI[id].Server = fmt.Sprintf("http://%s", c.Alerts.AppriseAPI[id].Server)
	}
	// Check template syntax
	if msg := validateTemplate("Apprise API", c.Alerts.AppriseAPI[id].Template); msg != "" {
		appriseapiErrors = append(appriseapiErrors, msg+fmt.Sprintf(" Profile ID %v", id))
	}
	return appriseapiErrors
}

func (c *Config) validateDiscord(id int) []string {
	var discordErrors []string
	log.Debug().Msgf("Alerting enabled for Discord profile ID %v", id)
	if c.Alerts.Discord[id].Webhook == "" {
		discordErrors = append(discordErrors, fmt.Sprintf("No Discord webhook specified! Profile ID %v", id))
	}
	// Check template syntax
	if msg := validateTemplate("Discord", c.Alerts.Discord[id].Template); msg != "" {
		discordErrors = append(discordErrors, msg+fmt.Sprintf(" Profile ID %v", id))
	}
	return discordErrors
}

func (c *Config) validateFeishu(id int) []string {
	var feishuErrors []string
	log.Debug().Msgf("Alerting enabled for Feishu profile ID %v", id)
	if c.Alerts.Feishu[id].AppID == "" {
		feishuErrors = append(feishuErrors, fmt.Sprintf("No Feishu app ID specified! Profile ID %v", id))
	}
	if c.Alerts.Feishu[id].AppSecret == "" {
		feishuErrors = append(feishuErrors, fmt.Sprintf("No Feishu app secret specified! Profile ID %v", id))
	}
	if c.Alerts.Feishu[id].ChatID == "" {
		feishuErrors = append(feishuErrors, fmt.Sprintf("No Feishu chat ID specified! Profile ID %v", id))
	}

	// Set defaults (alert providers are slices, so app defaults cannot be applied via the config file defaults)
	if c.Alerts.Feishu[id].Server == "" {
		c.Alerts.Feishu[id].Server = "https://open.feishu.cn"
	}
	// Check if Feishu server URL contains protocol, assume HTTPS if not specified
	if !strings.Contains(c.Alerts.Feishu[id].Server, "http://") && !strings.Contains(c.Alerts.Feishu[id].Server, "https://") {
		log.Debug().Msgf("No protocol specified on Feishu Server. Assuming https://. If this is incorrect, please adjust the config file. Profile ID %v", id)
		c.Alerts.Feishu[id].Server = fmt.Sprintf("https://%s", c.Alerts.Feishu[id].Server)
	}
	c.Alerts.Feishu[id].Server = strings.TrimSuffix(c.Alerts.Feishu[id].Server, "/")

	// A negative timeout disables waiting for a GenAI review description
	if c.Alerts.Feishu[id].GenAITimeout < 0 {
		c.Alerts.Feishu[id].GenAITimeout = 0
	} else if c.Alerts.Feishu[id].GenAITimeout == 0 {
		c.Alerts.Feishu[id].GenAITimeout = 20
	}

	if c.Alerts.Feishu[id].GIFRepeats < 1 {
		c.Alerts.Feishu[id].GIFRepeats = 1
	}

	if c.Alerts.Feishu[id].PreviewFormat == "" {
		c.Alerts.Feishu[id].PreviewFormat = "gif"
	}
	if !slices.Contains([]string{"gif", "mp4"}, strings.ToLower(c.Alerts.Feishu[id].PreviewFormat)) {
		feishuErrors = append(feishuErrors, fmt.Sprintf("Feishu preview format must be 'gif' or 'mp4'! Profile ID %v", id))
	}

	if c.Alerts.Feishu[id].ClipSource == "" {
		c.Alerts.Feishu[id].ClipSource = "review"
	}
	if !slices.Contains([]string{"event", "review"}, strings.ToLower(c.Alerts.Feishu[id].ClipSource)) {
		feishuErrors = append(feishuErrors, fmt.Sprintf("Feishu clip source must be 'event' or 'review'! Profile ID %v", id))
	}

	// A negative window disables merging, matching how genai_timeout is disabled
	switch window := c.Alerts.Feishu[id].MergeWindow; {
	case window == 0:
		c.Alerts.Feishu[id].MergeWindow = 15
	case window > 60:
		log.Warn().Msgf("Feishu merge window is capped at 60 seconds. Profile ID %v", id)
		c.Alerts.Feishu[id].MergeWindow = 60
	}

	// Drop blank & repeated entries, so a camera is never requested twice
	if cameras := c.Alerts.Feishu[id].ExtraCameras; len(cameras) > 0 {
		cleaned := make(map[string][]string, len(cameras))
		for trigger, extras := range cameras {
			trigger = strings.TrimSpace(trigger)
			if trigger == "" {
				continue
			}
			var list []string
			for _, camera := range extras {
				camera = strings.TrimSpace(camera)
				// A camera is never an extra angle of itself
				if camera == "" || camera == trigger || slices.Contains(list, camera) {
					continue
				}
				list = append(list, camera)
			}
			if len(list) > 0 {
				cleaned[trigger] = list
			}
		}
		c.Alerts.Feishu[id].ExtraCameras = cleaned
		if len(cleaned) > 0 && !c.Alerts.Feishu[id].SendClip {
			log.Warn().Msgf("Feishu 'extra_cameras' has no effect unless 'send_clip' is enabled. Profile ID %v", id)
		}
	}

	if c.Alerts.Feishu[id].MaxClips < 1 {
		c.Alerts.Feishu[id].MaxClips = 15
	}

	// Warn if nothing would ever be sent
	healthTarget := c.Alerts.Health.Enabled && slices.Contains(c.Alerts.Health.FeishuProfiles, id)
	if !healthTarget && !c.Alerts.Feishu[id].SendText && !c.Alerts.Feishu[id].SendSnapshot && !c.Alerts.Feishu[id].SendPreview && !c.Alerts.Feishu[id].SendClip && len(c.Alerts.Feishu[id].Timelapses) == 0 {
		log.Warn().Msgf("Feishu profile ID %v is enabled, but send_text, send_snapshot, send_preview & send_clip are all disabled. No notifications will be sent.", id)
	}

	// Review end media is only reachable from the reviews MQTT topic, which requires
	// both `app.mode: reviews` and MQTT event collection
	if c.Alerts.Feishu[id].SendPreview || c.Alerts.Feishu[id].SendClip {
		if c.Frigate.WebAPI.Enabled {
			log.Warn().Msgf("Feishu 'send_preview' & 'send_clip' require MQTT event collection (app.mode: reviews & frigate.mqtt.enabled). Review end media will not be sent. Profile ID %v", id)
		} else if !strings.EqualFold(c.App.Mode, "reviews") {
			log.Warn().Msgf("Feishu 'send_preview' & 'send_clip' require app mode 'reviews'. Review end media will not be sent. Profile ID %v", id)
		}
	}

	// Reviews are only reported as ended over MQTT, so merging can never trigger without it
	if c.Alerts.Feishu[id].MergeWindow > 0 && c.Frigate.WebAPI.Enabled {
		log.Warn().Msgf("Feishu 'merge_window' requires MQTT event collection. Overlapping reviews will not be merged. Profile ID %v", id)
	}

	// Check template syntax
	if msg := validateTemplate("Feishu", c.Alerts.Feishu[id].Template); msg != "" {
		feishuErrors = append(feishuErrors, msg+fmt.Sprintf(" Profile ID %v", id))
	}
	return feishuErrors
}

func (c *Config) validateGotify(id int) []string {
	var gotifyErrors []string
	log.Debug().Msgf("Alerting enabled for Gotify profile ID %v", id)
	if c.Alerts.Gotify[id].Server == "" {
		gotifyErrors = append(gotifyErrors, fmt.Sprintf("No Gotify server specified! Profile ID %v", id))
	}
	if c.Alerts.Gotify[id].Token == "" {
		gotifyErrors = append(gotifyErrors, fmt.Sprintf("No Gotify token specified! Profile ID %v", id))
	}
	// Check if Gotify server URL contains protocol, assume HTTP if not specified
	if !strings.Contains(c.Alerts.Gotify[id].Server, "http://") && !strings.Contains(c.Alerts.Gotify[id].Server, "https://") {
		log.Debug().Msgf("No protocol specified on Gotify Server. Assuming http://. If this is incorrect, please adjust the config file. Profile ID %v", id)
		c.Alerts.Gotify[id].Server = fmt.Sprintf("http://%s", c.Alerts.Gotify[id].Server)
	}
	// Check template syntax
	if msg := validateTemplate("Gotify", c.Alerts.Gotify[id].Template); msg != "" {
		gotifyErrors = append(gotifyErrors, msg+fmt.Sprintf(" Profile ID %v", id))
	}
	return gotifyErrors
}

func (c *Config) validateMatrix(id int) []string {
	var matrixErrors []string
	log.Debug().Msgf("Alerting enabled for Matrix profile ID %v", id)
	if c.Alerts.Matrix[id].Server == "" {
		matrixErrors = append(matrixErrors, fmt.Sprintf("No Matrix homeserver specified! Profile ID %v", id))
	}
	// Check username / auth token
	if c.Alerts.Matrix[id].Username == "" {
		matrixErrors = append(matrixErrors, fmt.Sprintf("No Matrix username specified! Profile ID %v", id))
	}
	if c.Alerts.Matrix[id].Password == "" {
		matrixErrors = append(matrixErrors, fmt.Sprintf("No Matrix password specified! Profile ID %v", id))
	}
	if c.Alerts.Matrix[id].RoomID == "" {
		matrixErrors = append(matrixErrors, fmt.Sprintf("No Matrix room ID specified! Profile ID %v", id))
	}
	// Check template syntax
	if msg := validateTemplate("Matrix", c.Alerts.Matrix[id].Template); msg != "" {
		matrixErrors = append(matrixErrors, msg+fmt.Sprintf(" Profile ID %v", id))
	}
	return matrixErrors
}

func (c *Config) validateMattermost(id int) []string {
	var mattermostErrors []string
	log.Debug().Msgf("Alerting enabled for Mattermost profile ID %v", id)
	if c.Alerts.Mattermost[id].Webhook == "" {
		mattermostErrors = append(mattermostErrors, fmt.Sprintf("No Mattermost webhook specified! Profile ID %v", id))
	}
	// Set default priority if not specified
	if c.Alerts.Mattermost[id].Priority == "" {
		c.Alerts.Mattermost[id].Priority = "standard"
	}
	// Check valid priority if set
	validPriorities := []string{"standard", "important", "urgent"}
	if !slices.Contains(validPriorities, strings.ToLower(c.Alerts.Mattermost[id].Priority)) {
		mattermostErrors = append(mattermostErrors, fmt.Sprintf("Invalid priority for Mattermost (valid: standard, urgent, or important). Profile ID %v", id))
	}
	// Check template syntax
	if msg := validateTemplate("Mattermost", c.Alerts.Mattermost[id].Template); msg != "" {
		mattermostErrors = append(mattermostErrors, msg+fmt.Sprintf(" Profile ID %v", id))
	}
	return mattermostErrors
}

func (c *Config) validateNtfy(id int) []string {
	var ntfyErrors []string
	log.Debug().Msgf("Alerting enabled for Ntfy profile ID %v", id)
	if c.Alerts.Ntfy[id].Server == "" {
		ntfyErrors = append(ntfyErrors, fmt.Sprintf("No Ntfy server specified! Profile ID %v", id))
	}
	if c.Alerts.Ntfy[id].Topic == "" {
		ntfyErrors = append(ntfyErrors, fmt.Sprintf("No Ntfy topic specified! Profile ID %v", id))
	}
	// Check template syntax
	if msg := validateTemplate("Ntfy", c.Alerts.Ntfy[id].Template); msg != "" {
		ntfyErrors = append(ntfyErrors, msg+fmt.Sprintf("Profile ID %v", id))
	}

	// Check HTTP header template syntax
	if msg := validateTemplate("Ntfy HTTP Headers", c.Alerts.General.Title); msg != "" {
		ntfyErrors = append(ntfyErrors, msg+fmt.Sprintf("Profile ID %v", id))
	}

	return ntfyErrors
}

func (c *Config) validatePushover(id int) []string {
	var pushoverErrors []string
	log.Debug().Msgf("Alerting enabled for Pushover profile ID %v", id)
	if c.Alerts.Pushover[id].Token == "" {
		pushoverErrors = append(pushoverErrors, fmt.Sprintf("No Pushover API token specified! Profile ID %v", id))
	}
	if c.Alerts.Pushover[id].Userkey == "" {
		pushoverErrors = append(pushoverErrors, fmt.Sprintf("No Pushover user key specified! Profile ID %v", id))
	}
	if c.Alerts.Pushover[id].Priority < -2 || c.Alerts.Pushover[id].Priority > 2 {
		pushoverErrors = append(pushoverErrors, fmt.Sprintf("Pushover priority must be between -2 and 2! Profile ID %v", id))
	}
	// Priority 2 is emergency, needs a retry interval & expiration set
	if c.Alerts.Pushover[id].Priority == 2 {
		if c.Alerts.Pushover[id].Retry == 0 || c.Alerts.Pushover[id].Expire == 0 {
			pushoverErrors = append(pushoverErrors, fmt.Sprintf("Pushover retry interval & expiration must be set with priority 2! Profile ID %v", id))
		}
		if c.Alerts.Pushover[id].Retry < 30 {
			pushoverErrors = append(pushoverErrors, fmt.Sprintf("Pushover retry cannot be less than 30 seconds! Profile ID %v", id))
		}
	}
	if c.Alerts.Pushover[id].TTL < 0 {
		pushoverErrors = append(pushoverErrors, fmt.Sprintf("Pushover TTL cannot be negative! Profile ID %v", id))
	}

	// Check template syntax
	if msg := validateTemplate("Pushover", c.Alerts.Pushover[id].Template); msg != "" {
		pushoverErrors = append(pushoverErrors, msg+fmt.Sprintf("Profile ID %v", id))
	}
	return pushoverErrors
}

func (c *Config) validateSignal(id int) []string {
	var signalErrors []string
	log.Debug().Msgf("Alerting enabled for Signal profile ID %v", id)
	if c.Alerts.Signal[id].Server == "" {
		signalErrors = append(signalErrors, fmt.Sprintf("No Signal server specified! Profile ID %v", id))
	}
	if c.Alerts.Signal[id].Account == "" {
		signalErrors = append(signalErrors, fmt.Sprintf("No Signal account specified! Profile ID %v", id))
	}
	// Check if Signal server URL contains protocol, assume HTTP if not specified
	if !strings.Contains(c.Alerts.Signal[id].Server, "http://") && !strings.Contains(c.Alerts.Signal[id].Server, "https://") {
		log.Debug().Msgf("No protocol specified on Signal Server. Assuming http://. If this is incorrect, please adjust the config file. Profile ID %v", id)
		c.Alerts.Signal[id].Server = fmt.Sprintf("http://%s", c.Alerts.Signal[id].Server)
	}
	// Check recipients list
	if len(c.Alerts.Signal[id].Recipients) == 0 {
		log.Debug().Msgf("No message recipients configured for Signal. Profile ID %v", id)
	}
	// Check template syntax
	if msg := validateTemplate("Signal", c.Alerts.Signal[id].Template); msg != "" {
		signalErrors = append(signalErrors, msg+fmt.Sprintf(" Profile ID %v", id))
	}
	return signalErrors
}

func (c *Config) validateSMTP(id int) []string {
	var smtpErrors []string
	authTypes := []string{"plain", "plain-noenc", "login", "login-noenc", "noauth", "cram-md5", "xoauth2", "scram-sha-1", "scram-sha-1-plus", "scram-sha-256", "scram-sha-256-plus", "autodiscover"}
	validThreading := []string{"day", "camera", "zone"}
	log.Debug().Msgf("Alerting enabled for SMTP profile ID %v", id)
	if c.Alerts.SMTP[id].Server == "" {
		smtpErrors = append(smtpErrors, fmt.Sprintf("No SMTP server specified! Profile ID %v", id))
	}
	if c.Alerts.SMTP[id].Recipient == "" {
		smtpErrors = append(smtpErrors, fmt.Sprintf("No SMTP recipients specified! Profile ID %v", id))
	}
	if c.Alerts.SMTP[id].AuthType == "" {
		c.Alerts.SMTP[id].AuthType = "plain"
	}
	if !slices.Contains(authTypes, strings.ToLower(c.Alerts.SMTP[id].AuthType)) {
		smtpErrors = append(smtpErrors, fmt.Sprintf("Invalid SMTP Authentication type. Profile ID %v", id))
	}
	if c.Alerts.SMTP[id].User != "" && c.Alerts.SMTP[id].Password == "" {
		smtpErrors = append(smtpErrors, fmt.Sprintf("SMTP username in config, but no password provided! Profile ID %v", id))
	}
	if c.Alerts.SMTP[id].Port == 0 {
		c.Alerts.SMTP[id].Port = 25
	}
	if c.Alerts.SMTP[id].Thread == "" {
		c.Alerts.SMTP[id].Thread = "day"
	}
	if !slices.Contains(validThreading, c.Alerts.SMTP[id].Thread) {
		smtpErrors = append(smtpErrors, fmt.Sprintf("SMTP threading must be `day` or `camera`. Profile ID %v", id))
	}
	// Copy `user` to `from` if `from` not explicitly configured
	if c.Alerts.SMTP[id].From == "" && c.Alerts.SMTP[id].User != "" {
		c.Alerts.SMTP[id].From = c.Alerts.SMTP[id].User
	}
	// Check template syntax
	if msg := validateTemplate("SMTP", c.Alerts.SMTP[id].Template); msg != "" {
		smtpErrors = append(smtpErrors, msg+fmt.Sprintf(" Profile ID %v", id))
	}

	return smtpErrors
}

func (c *Config) validateTelegram(id int) []string {
	var telegramErrors []string
	log.Debug().Msgf("Alerting enabled for Telegram profile ID %v", id)
	if c.Alerts.Telegram[id].ChatID == 0 {
		telegramErrors = append(telegramErrors, fmt.Sprintf("No Telegram Chat ID specified! Profile ID %v", id))
	}
	if c.Alerts.Telegram[id].Token == "" {
		telegramErrors = append(telegramErrors, fmt.Sprintf("No Telegram bot token specified! Profile ID %v", id))
	}
	// Check template syntax
	if msg := validateTemplate("Telegram", c.Alerts.Telegram[id].Template); msg != "" {
		telegramErrors = append(telegramErrors, msg+fmt.Sprintf(" Profile ID %v", id))
	}
	return telegramErrors
}

func (c *Config) validateWebhook(id int) []string {
	var webhookErrors []string
	log.Debug().Msgf("Alerting enabled for Webhook profile ID %v", id)
	if c.Alerts.Webhook[id].Server == "" {
		webhookErrors = append(webhookErrors, fmt.Sprintf("No Webhook server specified! Profile ID %v", id))
	}
	// Check HTTP header template syntax
	if msg := validateTemplate("Webhook HTTP Headers", c.Alerts.General.Title); msg != "" {
		webhookErrors = append(webhookErrors, msg+fmt.Sprintf("Profile ID %v", id))
	}

	return webhookErrors
}

func (c *Config) validateAlertingEnabled() string {
	// Check to ensure at least one alert provider is configured
	for _, profile := range c.Alerts.AppriseAPI {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Discord {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Feishu {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Gotify {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Matrix {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Mattermost {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Ntfy {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Pushover {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Signal {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.SMTP {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Telegram {
		if profile.Enabled {
			return ""
		}
	}
	for _, profile := range c.Alerts.Webhook {
		if profile.Enabled {
			return ""
		}
	}

	return "No alerting methods have been configured. Please check config file syntax!"
}

func (c *Config) validateAppMonitoring() []string {
	var monitoringErrors []string
	log.Debug().Msg("App monitoring enabled.")
	if c.Monitor.Interval == 0 {
		c.Monitor.Interval = 60
	}
	if c.Monitor.URL == "" {
		monitoringErrors = append(monitoringErrors, "App monitor enabled but no URL specified!")
	}
	return monitoringErrors
}

func validateTemplate(provider, customTemplate string) string {
	var templateError string
	_, err := template.New("").Parse(customTemplate)
	if err != nil {
		templateError = fmt.Sprintf("Failed to parse %s template: %s", provider, err.Error())
	}
	return templateError
}
