package notifier

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
	"github.com/0x2142/frigate-notify/util"
)

const (
	feishuTimelapseTargetBytes     = 24 * 1024 * 1024
	feishuTimelapseDefaultDuration = 60 * time.Second
	feishuTimelapseFPS             = 15
	feishuTimelapseMaxTries        = 5
)

var errFrigateTimelapseTooLarge = errors.New("Frigate timelapse exceeds the download size guard")

type feishuTimelapseState struct {
	LastSent map[string]string `json:"last_sent"`
}

type feishuTimelapseRetry struct {
	day   string
	after time.Time
}

var feishuTimelapseStateMu sync.Mutex

// RunFeishuTimelapseOnce sends a single completed recording day using the first
// enabled Feishu timelapse task's settings, with only its camera overridden.
func RunFeishuTimelapseOnce(camera, localDate string) error {
	if camera == "" || localDate == "" {
		return errors.New("both timelapse-once-camera and timelapse-once-date are required")
	}
	day, err := time.ParseInLocation("2006-01-02", localDate, time.Local)
	if err != nil || day.Format("2006-01-02") != localDate {
		return fmt.Errorf("invalid timelapse date %q: use YYYY-MM-DD", localDate)
	}
	for _, profile := range config.ConfigData.Alerts.Feishu {
		if !profile.Enabled || len(profile.Timelapses) == 0 {
			continue
		}
		task := profile.Timelapses[0]
		task.Camera = camera
		window, err := calculateFeishuTimelapseWindow(profile, task, day)
		if err != nil {
			return err
		}
		if window.end.After(time.Now()) {
			return fmt.Errorf("recording window has not ended: %s", window.end.Format(time.RFC3339))
		}
		state, err := loadFeishuTimelapseState()
		if err != nil {
			return err
		}
		stateKey := feishuTimelapseStateKey(profile, task)
		if state.LastSent[stateKey] >= localDate {
			return fmt.Errorf("timelapse for %s on %s was already sent", camera, localDate)
		}
		log.Info().Str("camera", camera).Time("window_start", window.start).Time("window_end", window.end).Msg("Starting one-time Feishu timelapse")
		if err := feishuSendTimelapse(profile, task, window); err != nil {
			return err
		}
		state.LastSent[stateKey] = localDate
		if err := saveFeishuTimelapseState(state); err != nil {
			return fmt.Errorf("timelapse sent but completion state could not be saved: %w", err)
		}
		log.Info().Str("camera", camera).Time("window_start", window.start).Time("window_end", window.end).Msg("One-time Feishu timelapse sent")
		return nil
	}
	return errors.New("no enabled Feishu timelapse task is configured")
}

// StartFeishuTimelapseScheduler starts the daily scheduler when at least one
// enabled Feishu profile has timelapse tasks configured.
func StartFeishuTimelapseScheduler() {
	for _, profile := range config.ConfigData.Alerts.Feishu {
		if profile.Enabled && len(profile.Timelapses) > 0 {
			go feishuTimelapseScheduleLoop()
			log.Info().Msg("Feishu timelapse scheduler started")
			return
		}
	}
}

func feishuTimelapseScheduleLoop() {
	state, err := loadFeishuTimelapseState()
	if err != nil {
		log.Warn().Err(err).Msg("Unable to load Feishu timelapse state; starting with an empty send history")
		state = feishuTimelapseState{LastSent: make(map[string]string)}
	}
	if state.LastSent == nil {
		state.LastSent = make(map[string]string)
	}

	retryAfter := make(map[string]feishuTimelapseRetry)
	lastPrune := make(map[string]time.Time)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now()
		profiles := append([]models.Feishu(nil), config.ConfigData.Alerts.Feishu...)
		for profileID, profile := range profiles {
			if !profile.Enabled || len(profile.Timelapses) == 0 {
				continue
			}
			for taskID, task := range profile.Timelapses {
				stateKey := feishuTimelapseStateKey(profile, task)
				if task.DeletePolicy == "rolling" && now.Sub(lastPrune[stateKey]) >= time.Hour {
					if err := pruneFrigateTimelapseExports(stateKey, task.RetentionDays, now); err != nil {
						log.Warn().Err(err).Str("camera", task.Camera).Msg("Unable to prune old Frigate timelapse exports")
					}
					lastPrune[stateKey] = now
				}
				candidate, ok, calcErr := latestDueTimelapse(profile, task, now, state.LastSent[stateKey])
				if calcErr != nil {
					log.Warn().Err(calcErr).Int("profile", profileID).Int("task", taskID).Msg("Unable to calculate Feishu timelapse schedule")
					continue
				}
				if !ok {
					continue
				}
				candidateDay := candidate.day.Format("2006-01-02")
				// A failed catch-up for an older day must not delay a newly due day.
				if retry, exists := retryAfter[stateKey]; exists && retry.day == candidateDay && now.Before(retry.after) {
					continue
				}
				err := feishuSendTimelapse(profile, task, candidate)
				if err != nil {
					log.Error().Err(err).Str("camera", task.Camera).Time("window_start", candidate.start).Time("window_end", candidate.end).Msg("Feishu timelapse task failed")
					retryAfter[stateKey] = feishuTimelapseRetry{day: candidateDay, after: time.Now().Add(time.Hour)}
					continue
				}
				state.LastSent[stateKey] = candidateDay
				if err := saveFeishuTimelapseState(state); err != nil {
					log.Error().Err(err).Str("camera", task.Camera).Msg("Timelapse was sent but its completion state could not be saved; it may be repeated after restart")
				} else {
					log.Info().Str("camera", task.Camera).Time("window_start", candidate.start).Time("window_end", candidate.end).Msg("Feishu timelapse sent")
				}
				delete(retryAfter, stateKey)
			}
		}
	}
}

type feishuTimelapseWindow struct {
	day   time.Time
	start time.Time
	end   time.Time
	due   time.Time
}

func latestDueTimelapse(profile models.Feishu, task models.Timelapse, now time.Time, lastSent string) (feishuTimelapseWindow, bool, error) {
	today := time.Date(now.In(time.Local).Year(), now.In(time.Local).Month(), now.In(time.Local).Day(), 0, 0, 0, 0, time.Local)
	var latest feishuTimelapseWindow
	found := false
	// A due window can be anchored yesterday when its period crosses midnight.
	for daysAgo := 0; daysAgo <= 2; daysAgo++ {
		day := today.AddDate(0, 0, -daysAgo)
		window, err := calculateFeishuTimelapseWindow(profile, task, day)
		if err != nil {
			return feishuTimelapseWindow{}, false, err
		}
		if window.due.After(now) || (lastSent != "" && day.Format("2006-01-02") <= lastSent) {
			continue
		}
		if !found || window.day.After(latest.day) {
			latest = window
			found = true
		}
	}
	return latest, found, nil
}

func calculateFeishuTimelapseWindow(profile models.Feishu, task models.Timelapse, day time.Time) (feishuTimelapseWindow, error) {
	day = time.Date(day.In(time.Local).Year(), day.In(time.Local).Month(), day.In(time.Local).Day(), 0, 0, 0, 0, time.Local)
	window := feishuTimelapseWindow{day: day}
	switch task.Period {
	case "sunrise_sunset":
		window.start, _ = solarTime(day, *profile.Latitude, *profile.Longitude, true)
		window.end, _ = solarTime(day, *profile.Latitude, *profile.Longitude, false)
	case "sunset_sunrise":
		window.start, _ = solarTime(day, *profile.Latitude, *profile.Longitude, false)
		window.end, _ = solarTime(day.AddDate(0, 0, 1), *profile.Latitude, *profile.Longitude, true)
	case "custom":
		startClock, err := time.Parse("15:04", task.Start)
		if err != nil {
			return window, fmt.Errorf("invalid custom start: %w", err)
		}
		endClock, err := time.Parse("15:04", task.End)
		if err != nil {
			return window, fmt.Errorf("invalid custom end: %w", err)
		}
		window.start = time.Date(day.Year(), day.Month(), day.Day(), startClock.Hour(), startClock.Minute(), 0, 0, time.Local)
		endDay := day
		if endClock.Hour() < startClock.Hour() || (endClock.Hour() == startClock.Hour() && endClock.Minute() <= startClock.Minute()) {
			endDay = endDay.AddDate(0, 0, 1)
		}
		window.end = time.Date(endDay.Year(), endDay.Month(), endDay.Day(), endClock.Hour(), endClock.Minute(), 0, 0, time.Local)
	default:
		return window, fmt.Errorf("unknown period %q", task.Period)
	}
	if window.start.IsZero() || window.end.IsZero() || !window.end.After(window.start) {
		return window, fmt.Errorf("sunrise/sunset is not available for %s", day.Format("2006-01-02"))
	}

	if task.Trigger == "sunrise" || task.Trigger == "sunset" {
		trigger, ok := solarTime(day, *profile.Latitude, *profile.Longitude, task.Trigger == "sunrise")
		if !ok {
			return window, fmt.Errorf("%s is not available for %s", task.Trigger, day.Format("2006-01-02"))
		}
		window.due = trigger
	} else {
		triggerClock, err := time.Parse("15:04", task.Trigger)
		if err != nil {
			return window, fmt.Errorf("invalid trigger: %w", err)
		}
		window.due = time.Date(day.Year(), day.Month(), day.Day(), triggerClock.Hour(), triggerClock.Minute(), 0, 0, time.Local)
	}
	// No future footage is included: if the trigger precedes the selected range's
	// end, hold the notification until all requested recordings exist.
	if window.due.Before(window.end) {
		window.due = window.end
	}
	return window, nil
}

// solarTime returns the local apparent sunrise or sunset using the NOAA
// sunrise/sunset approximation and the official zenith (90.833 degrees).
func solarTime(day time.Time, latitude, longitude float64, sunrise bool) (time.Time, bool) {
	day = day.In(time.Local)
	n := float64(day.YearDay())
	lngHour := longitude / 15
	t := n + ((6 - lngHour) / 24)
	if !sunrise {
		t = n + ((18 - lngHour) / 24)
	}
	m := (0.9856 * t) - 3.289
	l := normalizeDegrees(m + (1.916 * math.Sin(degreesToRadians(m))) + (0.020 * math.Sin(2*degreesToRadians(m))) + 282.634)
	ra := normalizeDegrees(radiansToDegrees(math.Atan(0.91764 * math.Tan(degreesToRadians(l)))))
	lQuadrant := math.Floor(l/90) * 90
	raQuadrant := math.Floor(ra/90) * 90
	ra = (ra + lQuadrant - raQuadrant) / 15
	sinDec := 0.39782 * math.Sin(degreesToRadians(l))
	cosDec := math.Cos(math.Asin(sinDec))
	cosH := (math.Cos(degreesToRadians(90.833)) - sinDec*math.Sin(degreesToRadians(latitude))) / (cosDec * math.Cos(degreesToRadians(latitude)))
	if cosH > 1 || cosH < -1 {
		return time.Time{}, false
	}
	h := radiansToDegrees(math.Acos(cosH))
	if sunrise {
		h = 360 - h
	}
	h /= 15
	timeLocal := h + ra - (0.06571 * t) - 6.622
	utcHour := math.Mod(timeLocal-lngHour+24*4, 24)
	utc := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC).
		Add(time.Duration(utcHour * float64(time.Hour)))
	// The NOAA calculation gives a UTC clock hour, but its unnormalized
	// intermediate value does not reliably identify the UTC calendar day.
	// Pick the occurrence whose local calendar date matches the requested day.
	requestedDate := day.Format("2006-01-02")
	for offset := -2; offset <= 2; offset++ {
		candidate := utc.AddDate(0, 0, offset).In(time.Local)
		if candidate.Format("2006-01-02") == requestedDate {
			return candidate, true
		}
	}
	return time.Time{}, false
}

func degreesToRadians(degrees float64) float64 { return degrees * math.Pi / 180 }
func radiansToDegrees(radians float64) float64 { return radians * 180 / math.Pi }
func normalizeDegrees(degrees float64) float64 {
	degrees = math.Mod(degrees, 360)
	if degrees < 0 {
		degrees += 360
	}
	return degrees
}

func feishuTimelapseStateKey(profile models.Feishu, task models.Timelapse) string {
	value, _ := json.Marshal(struct {
		AppID, ChatID string
		Camera        string
		Trigger       string
		Period        string
		Start         string
		End           string
	}{profile.AppID, profile.ChatID, task.Camera, task.Trigger, task.Period, task.Start, task.End})
	digest := sha256.Sum256(value)
	return hex.EncodeToString(digest[:])
}

func feishuTimelapseStatePath() string {
	if path := strings.TrimSpace(os.Getenv("FN_TIMELAPSE_STATE_FILE")); path != "" {
		return path
	}
	return "/app/log/feishu-timelapse-state.json"
}

func loadFeishuTimelapseState() (feishuTimelapseState, error) {
	feishuTimelapseStateMu.Lock()
	defer feishuTimelapseStateMu.Unlock()
	state := feishuTimelapseState{LastSent: make(map[string]string)}
	data, err := os.ReadFile(feishuTimelapseStatePath())
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	err = json.Unmarshal(data, &state)
	if state.LastSent == nil {
		state.LastSent = make(map[string]string)
	}
	return state, err
}

func saveFeishuTimelapseState(state feishuTimelapseState) error {
	feishuTimelapseStateMu.Lock()
	defer feishuTimelapseStateMu.Unlock()
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	path := feishuTimelapseStatePath()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, data, 0644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func feishuSendTimelapse(profile models.Feishu, task models.Timelapse, window feishuTimelapseWindow) error {
	// Check and upload the cover before starting a potentially long export. The
	// cover is a single frame from the midpoint of the requested recording.
	coverKey, err := feishuTimelapseCoverKey(profile, task, window)
	if err != nil {
		return fmt.Errorf("unable to prepare timelapse cover: %w", err)
	}
	var clip []byte
	var exportID string
	var duration time.Duration
	lastSize := 0
	guardExceeded := false
	gpuAvailable := task.Encoder != "cpu"
	allowCPU := task.Encoder != "gpu"
	stateKey := feishuTimelapseStateKey(profile, task)
	exportName := frigateTimelapseExportName(stateKey, task, window)
	for attempt := 0; attempt < feishuTimelapseMaxTries; attempt++ {
		cpuArgs, videoDuration := timelapseFFmpegArgsForTask(window.end.Sub(window.start), attempt, task)
		frameSampling := timelapseFrameSampling(task, window.end.Sub(window.start), videoDuration)
		var oversized bool
		encoder := "h264_nvenc"
		started := time.Now()
		if gpuAvailable {
			gpuArgs, _ := timelapseGPUFFmpegArgsForTask(window.end.Sub(window.start), attempt, task)
			inputArgs := "-an -hwaccel cuda -hwaccel_output_format cuda"
			if frameSampling == "keyframes" {
				inputArgs += " -skip_frame nokey"
			}
			clip, exportID, oversized, err = createFrigateTimelapse(task.Camera, window.start, window.end, exportName, inputArgs, gpuArgs, false)
			if err != nil && !oversized && allowCPU {
				log.Warn().Err(err).Str("camera", task.Camera).Msg("GPU timelapse export failed; retrying with CPU")
				gpuAvailable = false
				cleanupFrigateTimelapseExport(exportID)
			}
		}
		if !gpuAvailable && allowCPU {
			encoder = "libx264"
			started = time.Now()
			inputArgs := "-an -hwaccel none -hwaccel_output_format yuv420p"
			if frameSampling == "keyframes" {
				inputArgs += " -skip_frame nokey"
			}
			clip, exportID, oversized, err = createFrigateTimelapse(task.Camera, window.start, window.end, exportName, inputArgs, cpuArgs, true)
		}
		if err != nil {
			if oversized {
				guardExceeded = true
				cleanupFrigateTimelapseExport(exportID)
				continue
			}
			if exportID != "" {
				cleanupFrigateTimelapseExport(exportID)
			}
			return err
		}
		duration = videoDuration
		log.Info().Str("camera", task.Camera).Str("export_id", exportID).Str("encoder", encoder).Str("frame_sampling", frameSampling).Dur("export_elapsed", time.Since(started)).Int("video_bytes", len(clip)).Dur("video_duration", duration).Msg("Frigate timelapse export downloaded")
		if len(clip) == 0 {
			cleanupFrigateTimelapseExport(exportID)
			return errors.New("Frigate timelapse export was empty")
		}
		if len(clip) <= feishuTimelapseTargetBytes {
			break
		}
		lastSize = len(clip)
		cleanupFrigateTimelapseExport(exportID)
		clip = nil
	}
	if len(clip) == 0 {
		if lastSize > 0 {
			return fmt.Errorf("timelapse remained %d bytes after %d encoding attempts; refusing to upload above the %d-byte budget", lastSize, feishuTimelapseMaxTries, feishuTimelapseTargetBytes)
		}
		if guardExceeded {
			return fmt.Errorf("timelapse exceeded Frigate's download guard after %d encoding attempts; refusing to upload", feishuTimelapseMaxTries)
		}
		return errors.New("Frigate timelapse export was empty")
	}
	if len(clip) > feishuTimelapseTargetBytes || len(clip) > feishuMaxFileBytes {
		return fmt.Errorf("timelapse is %d bytes after %d encoding attempts; refusing to upload above the size budget", len(clip), feishuTimelapseMaxTries)
	}
	if task.Collection != "" {
		if err := assignFrigateTimelapseCollection(exportID, task.Collection); err != nil {
			return fmt.Errorf("unable to archive timelapse in Frigate collection %q: %w", task.Collection, err)
		}
	}

	fileName := fmt.Sprintf("timelapse-%s-%s.mp4", task.Camera, window.day.Format("2006-01-02"))
	fileKey, err := feishuUploadFile(profile, fileName, clip, int(duration.Milliseconds()))
	if err != nil {
		return err
	}
	title := feishuTimelapseTitle(task, window)
	paragraphs := [][]feishuPostNode{
		feishuBlankParagraph(),
		{{Tag: "media", FileKey: fileKey, ImageKey: coverKey}},
	}
	feishuMessageMu.Lock()
	err = feishuSendPost(profile, title, paragraphs)
	feishuMessageMu.Unlock()
	if err != nil {
		return err
	}
	if task.DeletePolicy == "" || task.DeletePolicy == "after_send" {
		cleanupFrigateTimelapseExport(exportID)
	}
	return nil
}

func feishuTimelapseCoverKey(profile models.Feishu, task models.Timelapse, window feishuTimelapseWindow) (string, error) {
	midpoint := window.start.Add(window.end.Sub(window.start) / 2)
	server := strings.TrimSuffix(config.ConfigData.Frigate.Server, "/")
	imageURL := fmt.Sprintf("%s/api/%s/recordings/%.6f/snapshot.jpg?height=%d",
		server, url.PathEscape(task.Camera), float64(midpoint.UnixNano())/1e9, feishuCoverHeight)
	image, err := util.HTTPGetLimited(imageURL, config.ConfigData.Frigate.Insecure, "",
		feishuMaxImageBytes, config.ConfigData.Frigate.Headers...)
	if err != nil {
		return "", fmt.Errorf("Frigate recording snapshot at %s: %w", midpoint.Format(time.RFC3339), err)
	}
	if len(image) == 0 {
		return "", fmt.Errorf("Frigate returned an empty recording snapshot at %s", midpoint.Format(time.RFC3339))
	}
	fileName := fmt.Sprintf("timelapse-%s-%s-cover.jpg", task.Camera, window.day.Format("2006-01-02"))
	coverKey, err := feishuUploadImage(profile, fileName, image)
	if err != nil {
		return "", fmt.Errorf("upload midpoint snapshot to Feishu: %w", err)
	}
	log.Info().Str("camera", task.Camera).Time("cover_time", midpoint).Int("image_bytes", len(image)).Msg("Feishu timelapse cover uploaded")
	return coverKey, nil
}

func feishuTimelapseTitle(task models.Timelapse, window feishuTimelapseWindow) string {
	if strings.TrimSpace(task.Title) == "" {
		return fmt.Sprintf("%s %s 延时摄影", feishuCameraName(task.Camera), window.day.Format("2006-01-02"))
	}
	tmpl, err := template.New("timelapse-title").Parse(task.Title)
	if err != nil {
		return task.Title
	}
	var output strings.Builder
	data := struct {
		CameraName string
		Camera     string
		Date       string
	}{feishuCameraName(task.Camera), task.Camera, window.day.Format("2006-01-02")}
	if err := tmpl.Execute(&output, data); err != nil {
		return task.Title
	}
	return output.String()
}

func timelapseFFmpegArgs(sourceDuration time.Duration, attempt int) (string, time.Duration) {
	return timelapseFFmpegArgsForTask(sourceDuration, attempt, models.Timelapse{FPS: feishuTimelapseFPS, DurationSeconds: 60})
}

func timelapseFFmpegArgsForTask(sourceDuration time.Duration, attempt int, task models.Timelapse) (string, time.Duration) {
	setPTS, bitrate, videoDuration := timelapseEncodingBudget(sourceDuration, attempt, task.DurationSeconds)
	filter := fmt.Sprintf("setpts=%.9f*PTS", setPTS)
	if task.Height > 0 {
		filter += fmt.Sprintf(",scale=-2:%d", task.Height)
	}
	args := fmt.Sprintf("-vf %s -r %d -an -c:v libx264 -preset veryfast -crf 28 -maxrate %dk -bufsize %dk", filter, task.FPS, bitrate, bitrate*2)
	return args, videoDuration
}

func timelapseGPUFFmpegArgsForTask(sourceDuration time.Duration, attempt int, task models.Timelapse) (string, time.Duration) {
	setPTS, bitrate, videoDuration := timelapseEncodingBudget(sourceDuration, attempt, task.DurationSeconds)
	// CUDA frames stay on the GPU through any scaling and NVENC. Frigate's CPU
	// fallback cannot use scale_cuda, so the caller starts a separate software
	// export if this job fails.
	filter := fmt.Sprintf("setpts=%.9f*PTS", setPTS)
	if task.Height > 0 {
		filter += fmt.Sprintf(",scale_cuda=-2:%d", task.Height)
	}
	args := fmt.Sprintf("-vf %s -r %d -an -c:v h264_nvenc -preset p4 -rc vbr -cq 23 -b:v %dk -maxrate %dk -bufsize %dk", filter, task.FPS, bitrate, bitrate, bitrate*2)
	return args, videoDuration
}

func timelapseEncodingBudget(sourceDuration time.Duration, attempt, durationSeconds int) (float64, int, time.Duration) {
	if sourceDuration < time.Second {
		sourceDuration = time.Second
	}
	targetDuration := feishuTimelapseDefaultDuration
	if durationSeconds > 0 {
		targetDuration = time.Duration(durationSeconds) * time.Second
	}
	videoDuration := sourceDuration
	if videoDuration > targetDuration {
		videoDuration = targetDuration
	}
	if videoDuration < time.Second {
		videoDuration = time.Second
	}
	setPTS := float64(videoDuration) / float64(sourceDuration)
	budget := float64(feishuTimelapseTargetBytes) * 0.82
	bitrate := int(budget * 8 / videoDuration.Seconds() / 1000)
	bitrate = int(float64(bitrate) * math.Pow(0.68, float64(attempt)))
	if bitrate < 96 {
		bitrate = 96
	}
	return setPTS, bitrate, videoDuration
}

func timelapseFrameSampling(task models.Timelapse, sourceDuration, videoDuration time.Duration) string {
	if task.FrameSampling == "keyframes" || task.FrameSampling == "full" {
		return task.FrameSampling
	}
	if task.FPS <= 0 || videoDuration <= 0 {
		return "full"
	}
	// Keyframe-only decoding is worthwhile when each output frame represents a
	// wide interval of source footage. For shorter ranges, full decoding avoids
	// repeating too few keyframes to fill the requested output frame rate.
	secondsPerOutputFrame := sourceDuration.Seconds() / (videoDuration.Seconds() * float64(task.FPS))
	if secondsPerOutputFrame >= 20 {
		return "keyframes"
	}
	return "full"
}

func frigateTimelapseExportName(stateKey string, task models.Timelapse, window feishuTimelapseWindow) string {
	return fmt.Sprintf("Frigate-Notify timelapse [%s] %s %s", stateKey[:16], task.Camera, window.day.Format("2006-01-02"))
}

type frigateExportCreateResponse struct {
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	ExportID string `json:"export_id"`
}

type frigateExportResponse struct {
	ID         string `json:"id"`
	VideoPath  string `json:"video_path"`
	InProgress bool   `json:"in_progress"`
}

type frigateExportJobResponse struct {
	Status       string `json:"status"`
	ErrorMessage string `json:"error_message"`
}

func createFrigateTimelapse(camera string, start, end time.Time, name, inputArgs, outputArgs string, cpuFallback bool) ([]byte, string, bool, error) {
	server := strings.TrimSuffix(config.ConfigData.Frigate.Server, "/")
	path := fmt.Sprintf("/api/export/custom/%s/start/%.3f/end/%.3f", url.PathEscape(camera), float64(start.UnixNano())/1e9, float64(end.UnixNano())/1e9)
	requestBody, _ := json.Marshal(map[string]interface{}{
		"source":             "recordings",
		"name":               name,
		"ffmpeg_input_args":  inputArgs,
		"ffmpeg_output_args": outputArgs,
		"cpu_fallback":       cpuFallback,
	})
	headers := append([]map[string]string{{"Content-Type": "application/json"}}, config.ConfigData.Frigate.Headers...)
	response, err := util.HTTPPost(server+path, config.ConfigData.Frigate.Insecure, requestBody, "", headers...)
	if err != nil {
		return nil, "", false, fmt.Errorf("unable to start Frigate export: %w (%s)", err, strings.TrimSpace(string(response)))
	}
	var created frigateExportCreateResponse
	if err := json.Unmarshal(response, &created); err != nil {
		return nil, "", false, fmt.Errorf("unable to parse Frigate export response: %w", err)
	}
	if !created.Success || created.ExportID == "" {
		return nil, "", false, fmt.Errorf("Frigate did not start timelapse export: %s", created.Message)
	}
	videoPath, err := waitForFrigateExport(created.ExportID)
	if err != nil {
		return nil, created.ExportID, false, err
	}
	fileName := filepath.Base(videoPath)
	videoURL := server + "/exports/" + url.PathEscape(fileName)
	clip, err := util.HTTPGetLimited(videoURL, config.ConfigData.Frigate.Insecure, "", feishuMaxFileBytes+1, config.ConfigData.Frigate.Headers...)
	if err != nil {
		if errors.Is(err, util.ErrResponseTooLarge) {
			return nil, created.ExportID, true, errFrigateTimelapseTooLarge
		}
		return nil, created.ExportID, false, fmt.Errorf("unable to download Frigate timelapse export: %w", err)
	}
	return clip, created.ExportID, false, nil
}

func waitForFrigateExport(exportID string) (string, error) {
	server := strings.TrimSuffix(config.ConfigData.Frigate.Server, "/")
	deadline := time.Now().Add(45 * time.Minute)
	seenExport := false
	missingAfterSeen := 0
	for time.Now().Before(deadline) {
		exportURL := server + "/api/exports/" + url.PathEscape(exportID)
		response, err := util.HTTPGet(exportURL, config.ConfigData.Frigate.Insecure, "", config.ConfigData.Frigate.Headers...)
		if err == nil {
			seenExport = true
			missingAfterSeen = 0
			var status frigateExportResponse
			if err := json.Unmarshal(response, &status); err != nil {
				return "", fmt.Errorf("unable to parse Frigate export status: %w", err)
			}
			if !status.InProgress {
				if status.VideoPath == "" {
					return "", errors.New("Frigate export finished without a video path")
				}
				return status.VideoPath, nil
			}
		} else if seenExport && err.Error() == "404" {
			missingAfterSeen++
			if missingAfterSeen >= 3 {
				return "", fmt.Errorf("Frigate export %s disappeared before completion", exportID)
			}
		}
		jobURL := server + "/api/jobs/export/" + url.PathEscape(exportID)
		jobResponse, jobErr := util.HTTPGet(jobURL, config.ConfigData.Frigate.Insecure, "", config.ConfigData.Frigate.Headers...)
		if jobErr == nil {
			var job frigateExportJobResponse
			if json.Unmarshal(jobResponse, &job) == nil && (job.Status == "failed" || job.Status == "cancelled") {
				return "", fmt.Errorf("Frigate export %s %s: %s", exportID, job.Status, job.ErrorMessage)
			}
		}
		time.Sleep(5 * time.Second)
	}
	return "", fmt.Errorf("timed out waiting for Frigate export %s", exportID)
}

func deleteFrigateExport(exportID string) error {
	if exportID == "" {
		return nil
	}
	payload, _ := json.Marshal(map[string][]string{"ids": {exportID}})
	headers := append([]map[string]string{{"Content-Type": "application/json"}}, config.ConfigData.Frigate.Headers...)
	response, err := util.HTTPPost(strings.TrimSuffix(config.ConfigData.Frigate.Server, "/")+"/api/exports/delete", config.ConfigData.Frigate.Insecure, payload, "", headers...)
	if err != nil {
		return fmt.Errorf("delete Frigate export %s: %w (%s)", exportID, err, strings.TrimSpace(string(response)))
	}
	var result struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(response, &result); err != nil {
		return fmt.Errorf("parse Frigate export deletion: %w", err)
	}
	if !result.Success {
		return fmt.Errorf("Frigate did not delete export %s: %s", exportID, result.Message)
	}
	return nil
}

func cleanupFrigateTimelapseExport(exportID string) {
	if err := deleteFrigateExport(exportID); err != nil {
		log.Warn().Err(err).Str("export_id", exportID).Msg("Unable to remove temporary Frigate timelapse export")
	}
}

type frigateExportCase struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type frigateExportListItem struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Date       float64 `json:"date"`
	InProgress bool    `json:"in_progress"`
}

func assignFrigateTimelapseCollection(exportID, collection string) error {
	server := strings.TrimSuffix(config.ConfigData.Frigate.Server, "/")
	casesBody, err := util.HTTPGet(server+"/api/cases", config.ConfigData.Frigate.Insecure, "", config.ConfigData.Frigate.Headers...)
	if err != nil {
		return fmt.Errorf("list Frigate collections: %w", err)
	}
	var cases []frigateExportCase
	if err := json.Unmarshal(casesBody, &cases); err != nil {
		return fmt.Errorf("parse Frigate collections: %w", err)
	}
	caseID := ""
	for _, item := range cases {
		if item.Name == collection {
			caseID = item.ID
			break
		}
	}
	headers := append([]map[string]string{{"Content-Type": "application/json"}}, config.ConfigData.Frigate.Headers...)
	if caseID == "" {
		payload, _ := json.Marshal(map[string]string{"name": collection})
		body, err := util.HTTPPost(server+"/api/cases", config.ConfigData.Frigate.Insecure, payload, "", headers...)
		if err != nil {
			return fmt.Errorf("create Frigate collection: %w", err)
		}
		var created frigateExportCase
		if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
			return fmt.Errorf("parse created Frigate collection: %w", err)
		}
		caseID = created.ID
	}
	payload, _ := json.Marshal(map[string]interface{}{"ids": []string{exportID}, "export_case_id": caseID})
	body, err := util.HTTPPost(server+"/api/exports/reassign", config.ConfigData.Frigate.Insecure, payload, "", headers...)
	if err != nil {
		return fmt.Errorf("assign export to Frigate collection: %w", err)
	}
	var result struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("parse Frigate collection assignment: %w", err)
	}
	if !result.Success {
		return fmt.Errorf("Frigate did not assign export to collection: %s", result.Message)
	}
	return nil
}

func pruneFrigateTimelapseExports(stateKey string, retentionDays float64, now time.Time) error {
	server := strings.TrimSuffix(config.ConfigData.Frigate.Server, "/")
	body, err := util.HTTPGet(server+"/api/exports", config.ConfigData.Frigate.Insecure, "", config.ConfigData.Frigate.Headers...)
	if err != nil {
		return fmt.Errorf("list Frigate exports: %w", err)
	}
	var exports []frigateExportListItem
	if err := json.Unmarshal(body, &exports); err != nil {
		return fmt.Errorf("parse Frigate exports: %w", err)
	}
	cutoff := now.Add(-time.Duration(retentionDays * float64(24*time.Hour)))
	prefix := "Frigate-Notify timelapse [" + stateKey[:16] + "] "
	var oldIDs []string
	for _, item := range exports {
		if strings.HasPrefix(item.Name, prefix) && item.Date > 0 && !item.InProgress && time.Unix(int64(item.Date), 0).Before(cutoff) {
			oldIDs = append(oldIDs, item.ID)
		}
	}
	if len(oldIDs) == 0 {
		return nil
	}
	payload, _ := json.Marshal(map[string][]string{"ids": oldIDs})
	headers := append([]map[string]string{{"Content-Type": "application/json"}}, config.ConfigData.Frigate.Headers...)
	response, err := util.HTTPPost(server+"/api/exports/delete", config.ConfigData.Frigate.Insecure, payload, "", headers...)
	if err != nil {
		return fmt.Errorf("delete %d expired Frigate timelapse exports: %w (%s)", len(oldIDs), err, strings.TrimSpace(string(response)))
	}
	var result struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(response, &result); err != nil {
		return fmt.Errorf("parse Frigate expired export deletion: %w", err)
	}
	if !result.Success {
		return fmt.Errorf("Frigate did not delete expired timelapses: %s", result.Message)
	}
	log.Info().Int("count", len(oldIDs)).Msg("Deleted expired Frigate timelapse exports")
	return nil
}
