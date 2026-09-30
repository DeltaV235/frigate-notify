package notifier

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/0x2142/frigate-notify/models"
)

var errFrigateTimelapseExportFailed = errors.New("Frigate export failed or disappeared")

// Pending metadata survives restart; video bytes remain in memory and can be
// downloaded again from the same completed Frigate export when necessary.
type feishuTimelapseProgress struct {
	Day           string        `json:"day"`
	Settings      string        `json:"settings"`
	CoverKey      string        `json:"cover_key,omitempty"`
	ExportID      string        `json:"export_id,omitempty"`
	VideoPath     string        `json:"video_path,omitempty"`
	Duration      time.Duration `json:"duration,omitempty"`
	StartedAt     time.Time     `json:"started_at,omitempty"`
	EncodeAttempt int           `json:"encode_attempt,omitempty"`
	UseCPU        bool          `json:"use_cpu,omitempty"`
	VideoReady    bool          `json:"video_ready,omitempty"`
	Archived      bool          `json:"archived,omitempty"`
	FileKey       string        `json:"file_key,omitempty"`
	Sent          bool          `json:"sent,omitempty"`
	clip          []byte
}

type feishuTimelapseStageError struct {
	stage string
	err   error
}

func (err *feishuTimelapseStageError) Error() string { return err.stage + ": " + err.err.Error() }
func (err *feishuTimelapseStageError) Unwrap() error { return err.err }

type feishuTimelapseOps struct {
	cover    func() (string, error)
	start    func(inputArgs, outputArgs string, cpuFallback bool) (string, error)
	wait     func(string) (string, error)
	download func(string) ([]byte, error)
	archive  func(string) error
	upload   func([]byte, time.Duration) (string, error)
	send     func(coverKey, fileKey string) error
	cleanup  func(string)
	persist  func() error
}

func feishuTimelapseSettingsKey(task models.Timelapse, window feishuTimelapseWindow) string {
	data, _ := json.Marshal(struct {
		Task       models.Timelapse
		Start, End time.Time
	}{task, window.start.UTC(), window.end.UTC()})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func feishuSendTimelapse(profile models.Feishu, task models.Timelapse, window feishuTimelapseWindow, state *feishuTimelapseState) error {
	if state.Pending == nil {
		state.Pending = make(map[string]*feishuTimelapseProgress)
	}
	key := feishuTimelapseStateKey(profile, task)
	day, settings := window.day.Format("2006-01-02"), feishuTimelapseSettingsKey(task, window)
	progress := state.Pending[key]
	if progress == nil || progress.Day != day || progress.Settings != settings {
		// Apply the task's retention policy to abandoned pending exports too.
		if progress != nil && progress.ExportID != "" && (task.DeletePolicy == "" || task.DeletePolicy == "after_send") {
			cleanupFrigateTimelapseExport(progress.ExportID)
		}
		progress = &feishuTimelapseProgress{Day: day, Settings: settings}
		state.Pending[key] = progress
	}
	name := frigateTimelapseExportName(key, task, window)
	fileName := fmt.Sprintf("timelapse-%s-%s.mp4", task.Camera, day)
	ops := feishuTimelapseOps{
		cover: func() (string, error) { return feishuTimelapseCoverKey(profile, task, window) },
		start: func(inputArgs, outputArgs string, cpuFallback bool) (string, error) {
			return startFrigateTimelapse(task.Camera, window.start, window.end, name, inputArgs, outputArgs, cpuFallback)
		},
		wait:     waitForFrigateExport,
		download: downloadFrigateTimelapse,
		archive:  func(id string) error { return assignFrigateTimelapseCollection(id, task.Collection) },
		upload: func(clip []byte, duration time.Duration) (string, error) {
			return feishuUploadFile(profile, fileName, clip, int(duration.Milliseconds()))
		},
		send: func(coverKey, fileKey string) error {
			paragraphs := [][]feishuPostNode{feishuBlankParagraph(), {{Tag: "media", FileKey: fileKey, ImageKey: coverKey}}}
			feishuMessageMu.Lock()
			defer feishuMessageMu.Unlock()
			return feishuSendPost(profile, feishuTimelapseTitle(task, window), paragraphs)
		},
		cleanup: cleanupFrigateTimelapseExport,
		persist: func() error { return saveFeishuTimelapseState(*state) },
	}
	return resumeFeishuTimelapse(task, window, progress, ops)
}

func resumeFeishuTimelapse(task models.Timelapse, window feishuTimelapseWindow, progress *feishuTimelapseProgress, ops feishuTimelapseOps) error {
	failure := func(stage string, err error) error { return &feishuTimelapseStageError{stage: stage, err: err} }
	checkpoint := func() error {
		if err := ops.persist(); err != nil {
			return failure("checkpoint", err)
		}
		return nil
	}
	resetExport := func() error {
		id := progress.ExportID
		progress.ExportID, progress.VideoPath = "", ""
		progress.VideoReady, progress.Archived = false, false
		progress.StartedAt = time.Time{}
		progress.clip = nil
		if err := checkpoint(); err != nil {
			return err
		}
		if id != "" {
			ops.cleanup(id)
		}
		return nil
	}
	// Retry any previously failed checkpoint before making another external call.
	if progress.EncodeAttempt >= feishuTimelapseMaxTries {
		progress.EncodeAttempt = 0
	}
	if err := checkpoint(); err != nil {
		return err
	}
	if !progress.Sent {
		if progress.CoverKey == "" {
			key, err := ops.cover()
			if err != nil {
				return failure("cover", err)
			}
			progress.CoverKey = key
			if err := checkpoint(); err != nil {
				return err
			}
		}
		for !progress.VideoReady {
			if progress.ExportID == "" {
				cpu := task.Encoder == "cpu" || (task.Encoder != "gpu" && progress.UseCPU)
				inputArgs := "-an -hwaccel cuda -hwaccel_output_format cuda"
				outputArgs, duration := timelapseGPUFFmpegArgsForTask(window.end.Sub(window.start), progress.EncodeAttempt, task)
				if cpu {
					inputArgs = "-an -hwaccel none -hwaccel_output_format yuv420p"
					outputArgs, duration = timelapseFFmpegArgsForTask(window.end.Sub(window.start), progress.EncodeAttempt, task)
				}
				if timelapseFrameSampling(task, window.end.Sub(window.start), duration) == "keyframes" {
					inputArgs += " -skip_frame nokey"
				}
				startedAt := time.Now()
				id, err := ops.start(inputArgs, outputArgs, cpu)
				if err != nil {
					if errors.Is(err, errFrigateTimelapseExportFailed) && task.Encoder != "gpu" && task.Encoder != "cpu" && !progress.UseCPU {
						progress.UseCPU = true
						if err := checkpoint(); err != nil {
							return err
						}
						continue
					}
					return failure("export", err)
				}
				progress.ExportID, progress.Duration = id, duration
				progress.StartedAt = startedAt
				if err := checkpoint(); err != nil {
					return err
				}
			}
			if progress.VideoPath == "" {
				path, err := ops.wait(progress.ExportID)
				if err != nil {
					if errors.Is(err, errFrigateTimelapseExportFailed) {
						if resetErr := resetExport(); resetErr != nil {
							return resetErr
						}
						// GPU-only tasks never enable either form of CPU fallback.
						if task.Encoder != "gpu" && task.Encoder != "cpu" && !progress.UseCPU {
							progress.UseCPU = true
							if err := checkpoint(); err != nil {
								return err
							}
							log.Warn().Err(err).Str("camera", task.Camera).Msg("GPU timelapse export failed; retrying with CPU")
							continue
						}
					}
					return failure("export", err)
				}
				progress.VideoPath = path
				if err := checkpoint(); err != nil {
					return err
				}
			}
			clip, err := ops.download(progress.VideoPath)
			oversized := errors.Is(err, errFrigateTimelapseTooLarge) || len(clip) > feishuTimelapseTargetBytes
			if oversized || errors.Is(err, errFrigateTimelapseExportFailed) || (err == nil && len(clip) == 0) {
				if oversized {
					progress.EncodeAttempt++
				}
				if resetErr := resetExport(); resetErr != nil {
					return resetErr
				}
				if oversized && progress.EncodeAttempt < feishuTimelapseMaxTries {
					continue
				}
				progress.EncodeAttempt = 0
				if saveErr := checkpoint(); saveErr != nil {
					return saveErr
				}
				if err == nil {
					err = errors.New("Frigate timelapse export was empty or exceeded the size budget")
				}
				return failure("export", err)
			}
			if err != nil {
				return failure("download", err)
			}
			progress.clip, progress.VideoReady = clip, true
			if err := checkpoint(); err != nil {
				return err
			}
			encoder := "h264_nvenc"
			if task.Encoder == "cpu" || (task.Encoder != "gpu" && progress.UseCPU) {
				encoder = "libx264"
			}
			log.Info().Str("camera", task.Camera).Str("export_id", progress.ExportID).Str("encoder", encoder).
				Str("frame_sampling", timelapseFrameSampling(task, window.end.Sub(window.start), progress.Duration)).Dur("export_elapsed", time.Since(progress.StartedAt)).
				Int("video_bytes", len(clip)).Dur("video_duration", progress.Duration).Msg("Frigate timelapse export downloaded")
		}
		if task.Collection != "" && !progress.Archived {
			if err := ops.archive(progress.ExportID); err != nil {
				if errors.Is(err, errFrigateTimelapseExportFailed) {
					if resetErr := resetExport(); resetErr != nil {
						return resetErr
					}
				}
				return failure("archive", err)
			}
			progress.Archived = true
			if err := checkpoint(); err != nil {
				return err
			}
		}
		if progress.FileKey == "" {
			if progress.clip == nil {
				// Only bytes were lost on restart. Reuse the completed export.
				clip, err := ops.download(progress.VideoPath)
				if errors.Is(err, errFrigateTimelapseExportFailed) {
					if resetErr := resetExport(); resetErr != nil {
						return resetErr
					}
				}
				if err != nil {
					return failure("download", err)
				}
				if len(clip) == 0 || len(clip) > feishuTimelapseTargetBytes {
					if resetErr := resetExport(); resetErr != nil {
						return resetErr
					}
					return failure("download", errors.New("cached export was empty or exceeded the size budget"))
				}
				progress.clip = clip
			}
			key, err := ops.upload(progress.clip, progress.Duration)
			if err != nil {
				return failure("upload", err)
			}
			progress.FileKey = key
			progress.clip = nil
			if err := checkpoint(); err != nil {
				return err
			}
		}
		if err := ops.send(progress.CoverKey, progress.FileKey); err != nil {
			return failure("send", err)
		}
		progress.Sent = true
		if err := checkpoint(); err != nil {
			return err
		}
	}
	if task.DeletePolicy == "" || task.DeletePolicy == "after_send" {
		ops.cleanup(progress.ExportID)
	}
	return nil
}
