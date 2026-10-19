package models

type App struct {
	Mode     string   `koanf:"mode" json:"mode" enum:"events,reviews" doc:"Type of polling method used when connecting to Frigate" default:"reviews"`
	API      API      `koanf:"api" json:"api" doc:"Frigate-Notify API settings"`
	Internal Internal `koanf:"internal" json:"internal,omitempty" hidden:"true" doc:"Internal settings that alter the behavior of Frigate-Notify"`
}

type API struct {
	Enabled bool `koanf:"enabled" json:"enabled" doc:"Enable Frigate-Notify API server" enum:"true,false" default:"false"`
	Port    int  `koanf:"port" json:"port,omitempty" doc:"API server port" minimum:"1" maximum:"65535" default:"8000"`
}

type Internal struct {
	HTTP HTTP `koanf:"http" json:"http,omitempty" doc:"Frigate-Notify outbound HTTP settings"`
}

type HTTP struct {
	Timeout  int `koanf:"timeout" json:"timeout,omitempty" doc:"Outbound HTTP timeout" default:"10"`
	Attempts int `koanf:"attempts" json:"attempts,omitempty" doc:"Max attempts trying to connect to HTTP endpoint" default:"6"`
}

type Frigate struct {
	Server       string              `koanf:"server" json:"server" validate:"required" example:"http://192.0.2.10:5000" doc:"Server hostname, IP address, or URL for Frigate"`
	Insecure     bool                `koanf:"ignoressl" json:"ignoressl,omitempty" enum:"true,false" doc:"Ignore TLS/SSL errors" default:"false"`
	PublicURL    string              `koanf:"public_url" json:"public_url,omitempty" example:"https://frigate.test" doc:"Public/External-reachable URL for Frigate" default:""`
	Username     string              `koanf:"username" json:"username,omitempty" doc:"Frigate username" default:""`
	Password     string              `koanf:"password" json:"password,omitempty" doc:"Frigate password" default:""`
	Headers      []map[string]string `koanf:"headers" json:"headers,omitempty" doc:"HTTP headers to include with requests to Frigate"`
	StartupCheck StartupCheck        `koanf:"startup_check" json:"startup_check,omitempty" doc:"Check connectivity to Frigate at app startup"`
	WebAPI       WebAPI              `koanf:"webapi" json:"webapi,omitempty" doc:"Event collection via Frigate API"`
	MQTT         MQTT                `koanf:"mqtt" json:"mqtt,omitempty" doc:"Event collection via MQTT"`
	Cameras      Cameras             `koanf:"cameras" json:"cameras,omitempty" doc:"Camera settings"`
}

type StartupCheck struct {
	Attempts int `koanf:"attempts" json:"attempts,omitempty" doc:"Maximum attempts for connecting to Frigate" minimum:"1" maximum:"10000000" default:"5"`
	Interval int `koanf:"interval" json:"interval,omitempty" doc:"Interval for connection attempts" minimum:"1" maximum:"10000000" default:"30"`
}

type WebAPI struct {
	Enabled  bool `koanf:"enabled" json:"enabled" enum:"true,false" doc:"Enable event collection via Frigate API" default:"false"`
	Interval int  `koanf:"interval" json:"interval,omitempty" doc:"Interval of API event collection from Frigate" minimum:"1" maximum:"65535" default:"30"`
	TestMode bool `koanf:"testmode" json:"testmode,omitempty" enum:"true,false" doc:"Used for testing only" hidden:"true" default:"false"`
}

type MQTT struct {
	Enabled     bool   `koanf:"enabled" json:"enabled" enum:"true,false" doc:"Enable event collection via MQTT" default:"false"`
	Server      string `koanf:"server" json:"server,omitempty" doc:"MQTT server address" default:""`
	Port        int    `koanf:"port" json:"port,omitempty" doc:"MQTT port" minimum:"1" maximum:"65535" default:"1883"`
	ClientID    string `koanf:"clientid" json:"clientid,omitempty" doc:"MQTT client ID" default:"frigate-notify"`
	Username    string `koanf:"username" json:"username,omitempty" doc:"MQTT username" default:""`
	Password    string `koanf:"password" json:"password,omitempty" doc:"MQTT password" default:""`
	TopicPrefix string `koanf:"topic_prefix" json:"topic_prefix,omitempty" doc:"MQTT topic prefix" default:"frigate"`
}

type Cameras struct {
	Exclude []string `koanf:"exclude" json:"exclude" uniqueItems:"true" doc:"Exclude cameras from alerting"`
}

type Alerts struct {
	Health       HealthAlerts `koanf:"health" json:"health,omitempty" doc:"Camera health alerts received from Alertmanager"`
	General      General      `koanf:"general" json:"general,omitempty" doc:"Common alert settings"`
	Quiet        Quiet        `koanf:"quiet" json:"quiet,omitempty" doc:"Alert quiet periods"`
	Zones        Zones        `koanf:"zones" json:"zones,omitempty" doc:"Allow/Block zones from alerting"`
	Labels       Labels       `koanf:"labels" json:"labels,omitempty" doc:"Allow/Block labels from alerting"`
	SubLabels    Labels       `koanf:"sublabels" json:"sublabels,omitempty" doc:"Allow/Block sublabels from alerting"`
	LicensePlate LicensePlate `koanf:"license_plate" json:"license_plate,omitempty" doc:"License plate recognition settings"`
	AppriseAPI   []AppriseAPI `koanf:"apprise_api" json:"apprise_api,omitempty" doc:"Apprise API notification settings"`
	Discord      []Discord    `koanf:"discord" json:"discord,omitempty" doc:"Discord notification settings"`
	Feishu       []Feishu     `koanf:"feishu" json:"feishu,omitempty" doc:"Feishu / Lark notification settings"`
	Gotify       []Gotify     `koanf:"gotify" json:"gotify,omitempty" doc:"Gotify notification settings"`
	Matrix       []Matrix     `koanf:"matrix" json:"matrix,omitempty" doc:"Matrix notification settings"`
	Mattermost   []Mattermost `koanf:"mattermost" json:"mattermost,omitempty" doc:"Mattermost notification settings"`
	Ntfy         []Ntfy       `koanf:"ntfy" json:"ntfy,omitempty" doc:"Ntfy notification settings"`
	Pushover     []Pushover   `koanf:"pushover" json:"pushover,omitempty" doc:"Pushover notification settings"`
	Signal       []Signal     `koanf:"signal" json:"signal,omitempty" doc:"Signal notification settings"`
	SMTP         []SMTP       `koanf:"smtp" json:"smtp,omitempty" doc:"SMTP notification settings"`
	Telegram     []Telegram   `koanf:"telegram" json:"telegram,omitempty" doc:"Telegram notification settings"`
	Webhook      []Webhook    `koanf:"webhook" json:"webhook,omitempty" doc:"Webhook notification settings"`
}

type General struct {
	Title            string `koanf:"title" json:"title,omitempty" doc:"Notification title" default:"Frigate Alert"`
	TimeFormat       string `koanf:"timeformat" json:"timeformat,omitempty" doc:"Time format used in notifications" default:""`
	NoSnap           string `koanf:"nosnap,omitempty" json:"nosnap" enum:"allow,drop" doc:"Allow/Drop events if they do not have a snapshot" default:"allow"`
	SnapBbox         bool   `koanf:"snap_bbox,omitempty" json:"snap_bbox" enum:"true,false" doc:"Include bounding box on snapshots" default:"false"`
	SnapTimestamp    bool   `koanf:"snap_timestamp,omitempty" json:"snap_timestamp" enum:"true,false" doc:"Include timestamp on snapshots" default:"false"`
	SnapCrop         bool   `koanf:"snap_crop,omitempty"  json:"snap_crop" enum:"true,false" doc:"Crop snapshots" default:"false"`
	SnapHiRes        bool   `koanf:"snap_hires" json:"snap_hires,omitempty" enum:"true,false" doc:"Collect snapshot from camera recording stream" default:"false"`
	MaxSnapRetry     int    `koanf:"max_snap_retry,omitempty" json:"max_snap_retry" doc:"Maximum number of retry attempts when snapshot is not ready yet" default:"10"`
	NotifyOnce       bool   `koanf:"notify_once,omitempty"  json:"notify_once" enum:"true,false" doc:"Only notify once per event (For app mode: events)" default:"false"`
	NotifyDetections bool   `koanf:"notify_detections,omitempty" json:"notify_detections" enum:"true,false" doc:"Enable notifications on detection (For app mode: reviews)" default:"false"`
	RecheckDelay     int    `koanf:"recheck_delay" json:"recheck_delay,omitempty" default:"0" doc:"Delay before re-checking event details from Frigate"`
	AudioOnly        string `koanf:"audio_only" json:"audio_only,omitempty" enum:"allow,drop" doc:"Allow/Drop events that only contain audio detections" default:"allow"`
}

type LicensePlate struct {
	Enabled bool     `koanf:"enabled" json:"enabled,omitempty" enum:"true,false" doc:"Enable waiting for license plate recognition when car & license plate are detected" default:"false"`
	Allow   []string `koanf:"allow" json:"allow,omitempty" doc:"List of license plates to allow alerts from"`
	Block   []string `koanf:"block" json:"block,omitempty" doc:"List of license plates to always block"`
}

type Quiet struct {
	Start string `koanf:"start" json:"start,omitempty" example:"02:30" pattern:"(\d)?\d:\d\d" doc:"Start time for quiet hours" default:""`
	End   string `koanf:"end" json:"end,omitempty" example:"05:45" pattern:"(\d)?\d:\d\d" doc:"End time for quiet hours" default:""`
}

type Zones struct {
	Unzoned string   `koanf:"unzoned" json:"unzoned,omitempty" enum:"allow,drop" doc:"Allow/Drop events when object is outside a zone" default:"allow"`
	Allow   []string `koanf:"allow" json:"allow,omitempty" doc:"List of zones to allow alerts from"`
	Block   []string `koanf:"block" json:"block,omitempty" doc:"List of zones to always block"`
}

type Labels struct {
	MinScore float64  `koanf:"min_score" json:"min_score" minimum:"0" maximum:"100" doc:"Set minimum score before events will notify" default:"0"`
	Allow    []string `koanf:"allow" json:"allow,omitempty" doc:"List of labels to allow alerts from" `
	Block    []string `koanf:"block" json:"block,omitempty" doc:"List of labels to always block"`
}

type AlertFilter struct {
	Cameras   []string `koanf:"cameras" json:"cameras,omitempty" doc:"List of cameras that will use this alert provider"`
	Zones     []string `koanf:"zones" json:"zones,omitempty" doc:"List of zones that will use this alert provider"`
	Quiet     Quiet    `koanf:"quiet" json:"quiet,omitempty" doc:"Quiet period for this alert provider"`
	Labels    []string `koanf:"labels" json:"labels,omitempty" doc:"List of labels that will use this alert provider"`
	Sublabels []string `koanf:"sublabels" json:"sublabels,omitempty" doc:"List of sublabels that will use this alert provider"`

	// Exclusions, applied before the allow lists above
	BlockCameras   []string `koanf:"block_cameras" json:"block_cameras,omitempty" doc:"List of cameras that will never use this alert provider"`
	BlockZones     []string `koanf:"block_zones" json:"block_zones,omitempty" doc:"List of zones that will never use this alert provider"`
	BlockLabels    []string `koanf:"block_labels" json:"block_labels,omitempty" doc:"List of labels that will never use this alert provider"`
	BlockSublabels []string `koanf:"block_sublabels" json:"block_sublabels,omitempty" doc:"List of sublabels that will never use this alert provider"`
}

type AlertCommon struct {
	Enabled  bool        `koanf:"enabled" json:"enabled" enum:"true,false" doc:"Enable notifications via this provider" default:"false"`
	Title    string      `koanf:"title" json:"title,omitempty" doc:"Title for alerts from this provider"`
	Template string      `koanf:"template" json:"template,omitempty" doc:"Custom message template" default:""`
	Filters  AlertFilter `koanf:"filters" json:"filters,omitempty" doc:"Filter notifications sent via this provider"`
}

type AppriseAPI struct {
	AlertCommon `koanf:",squash"`
	Server      string   `koanf:"server" json:"server,omitempty" doc:"Apprise API URL to send alerts" default:""`
	Token       string   `koanf:"token" json:"token,omitempty" doc:"Apprise API config token"`
	Tags        []string `koanf:"tags" json:"tags,omitempty" doc:"Notification group tags to receive alert"`
	URLs        []string `koanf:"urls" json:"urls,omitempty" doc:"Apprise notification URLs to send alerts to"`
	Insecure    bool     `koanf:"ignoressl" json:"ignoressl,omitempty" doc:"Ignore TLS/SSL errors" default:"false"`
}

type Discord struct {
	AlertCommon  `koanf:",squash"`
	Webhook      string `koanf:"webhook" json:"webhook,omitempty" doc:"Discord webhook URL to send alerts" default:""`
	DisableEmbed bool   `koanf:"disable_embed" json:"disable_embed,omitempty" doc:"Disable sending notification as Discord embedded message"`
}

type Gotify struct {
	AlertCommon `koanf:",squash"`
	Server      string `koanf:"server" json:"server,omitempty" doc:"Gotify server URL" default:""`
	Token       string `koanf:"token" json:"token,omitempty" doc:"Gotify app token" default:""`
	Insecure    bool   `koanf:"ignoressl" json:"ignoressl,omitempty" doc:"Ignore TLS/SSL errors" default:"false"`
	Priority    int    `koanf:"priority" json:"priority,omitempty" minimum:"0" maximum:"10" doc:"Gotify message priority" default:"0"`
}

type Feishu struct {
	AlertCommon  `koanf:",squash"`
	Server       string `koanf:"server" json:"server,omitempty" doc:"Feishu / Lark API server URL" default:"https://open.feishu.cn"`
	AppID        string `koanf:"app_id" json:"app_id,omitempty" doc:"Feishu / Lark app ID"`
	AppSecret    string `koanf:"app_secret" json:"app_secret,omitempty" doc:"Feishu / Lark app secret"`
	ChatID       string `koanf:"chat_id" json:"chat_id,omitempty" doc:"Feishu / Lark chat ID to send notifications to"`
	SendText     bool   `koanf:"send_text" json:"send_text,omitempty" enum:"true,false" doc:"Include event details text in notifications" default:"false"`
	SendSnapshot bool   `koanf:"send_snapshot" json:"send_snapshot,omitempty" enum:"true,false" doc:"Attach event snapshot image to notifications" default:"false"`
	SendPreview  bool   `koanf:"send_preview" json:"send_preview,omitempty" enum:"true,false" doc:"Send review preview GIF once a review ends (requires MQTT event collection)" default:"false"`
	SendClip     bool   `koanf:"send_clip" json:"send_clip,omitempty" enum:"true,false" doc:"Send video clip once a review ends (requires MQTT event collection)" default:"false"`
	ClipSource   string `koanf:"clip_source" json:"clip_source,omitempty" enum:"event,review" doc:"Source of the video clip sent when a review ends" default:"review"`
	GenAITimeout int    `koanf:"genai_timeout" json:"genai_timeout,omitempty" doc:"Seconds to wait for a GenAI review description before sending without one (Set to a negative value to disable waiting)" default:"20"`
	// Display names for object labels, so notifications can read "person" as "人".
	// Zone names are read from Frigate automatically, this is only for labels.
	LabelNames map[string]string `koanf:"label_names" json:"label_names,omitempty" doc:"Optional display names for object labels, keyed by Frigate label"`
	// Some clients play an animated image only once regardless of the loop count
	// recorded in the GIF, so the frame sequence can be repeated inside the file.
	// Feishu currently does this, so repeating only costs upload size.
	GIFRepeats int `koanf:"gif_repeats" json:"gif_repeats,omitempty" minimum:"1" doc:"Times to repeat the review preview frames within the uploaded GIF" default:"1"`
	// A GIF is shown inside the message as an image, which a client may play once or
	// not at all, while an MP4 is sent as a short video alongside the message, which
	// every client offers to play.
	PreviewFormat string `koanf:"preview_format" json:"preview_format,omitempty" enum:"gif,mp4" doc:"Format of the review preview: gif (animated image in the message) or mp4 (short video sent alongside)" default:"gif"`
	// Cameras covering the same area alert separately. When their reviews overlap, waiting
	// briefly lets their media be sent as a single notification instead of one per camera.
	// Review end is only reported over MQTT, so this has no effect on Web API polling.
	MergeWindow int `koanf:"merge_window" json:"merge_window,omitempty" doc:"Seconds to wait for overlapping reviews from other cameras to end, so they can be merged into one notification (Set to a negative value to disable merging)" default:"15"`
	// Cameras listed here are not required to alert on their own - their recording of the
	// same period is attached to the review, giving other angles of the same event.
	// Keyed by the camera which alerted, so an alert only carries the angles belonging to
	// it, rather than every extra camera on every alert.
	ExtraCameras map[string][]string `koanf:"extra_cameras" json:"extra_cameras,omitempty" doc:"Cameras whose recording is attached to a review, keyed by the camera which alerted"`
	// A long recording is split to fit Feishu's file limit, and several cameras multiply
	// the parts, so the total sent for one review is capped.
	MaxClips   int         `koanf:"max_clips" json:"max_clips,omitempty" minimum:"1" doc:"Maximum number of video segments sent for one review" default:"15"`
	Insecure   bool        `koanf:"ignoressl" json:"ignoressl,omitempty" enum:"true,false" doc:"Ignore TLS/SSL errors" default:"false"`
	Latitude   *float64    `koanf:"latitude" json:"latitude,omitempty" minimum:"-90" maximum:"90" doc:"Latitude used to calculate sunrise and sunset for timelapse tasks"`
	Longitude  *float64    `koanf:"longitude" json:"longitude,omitempty" minimum:"-180" maximum:"180" doc:"Longitude used to calculate sunrise and sunset for timelapse tasks"`
	Timelapses []Timelapse `koanf:"timelapses" json:"timelapses,omitempty" doc:"Daily timelapse videos sent to this Feishu chat"`
}

// Timelapse describes one daily Frigate recording export sent to Feishu.
type Timelapse struct {
	Camera          string  `koanf:"camera" json:"camera" doc:"Frigate camera name"`
	Trigger         string  `koanf:"trigger" json:"trigger" example:"sunset" doc:"Daily trigger: sunrise, sunset, or a local time in HH:MM format"`
	Period          string  `koanf:"period" json:"period" enum:"sunrise_sunset,sunset_sunrise,custom" doc:"Recording window to export"`
	Start           string  `koanf:"start" json:"start,omitempty" example:"08:00" doc:"Custom period start time in local HH:MM format"`
	End             string  `koanf:"end" json:"end,omitempty" example:"17:00" doc:"Custom period end time in local HH:MM format; not later than start means next day"`
	Title           string  `koanf:"title" json:"title,omitempty" doc:"Optional rich-post title template; supports CameraName, Camera, and Date"`
	Collection      string  `koanf:"collection" json:"collection,omitempty" doc:"Frigate export case name; empty leaves the export uncategorized"`
	DeletePolicy    string  `koanf:"delete_policy" json:"delete_policy,omitempty" enum:"after_send,never,rolling" doc:"When to delete the Frigate export" default:"after_send"`
	RetentionDays   float64 `koanf:"retention_days" json:"retention_days,omitempty" doc:"Days to keep this task's exports when delete_policy is rolling"`
	FPS             int     `koanf:"fps" json:"fps,omitempty" minimum:"1" maximum:"60" doc:"Output video frames per second" default:"15"`
	Height          int     `koanf:"height" json:"height,omitempty" minimum:"0" maximum:"2160" doc:"Optional output height; zero preserves the camera recording's native resolution" default:"0"`
	Encoder         string  `koanf:"encoder" json:"encoder,omitempty" enum:"auto,gpu,cpu" doc:"auto tries GPU then CPU; gpu and cpu never switch encoders" default:"auto"`
	FrameSampling   string  `koanf:"frame_sampling" json:"frame_sampling,omitempty" enum:"auto,keyframes,full" doc:"auto uses keyframe-only decoding for long timelapses; full decodes every frame" default:"auto"`
	DurationSeconds int     `koanf:"duration_seconds" json:"duration_seconds,omitempty" minimum:"1" maximum:"600" doc:"Target output video length in seconds; does not extend a shorter recording" default:"60"`
}

type Matrix struct {
	AlertCommon `koanf:",squash"`
	Server      string `koanf:"server" json:"server,omitempty" doc:"Matrix Homeserver address" default:""`
	Username    string `koanf:"username" json:"username,omitempty" doc:"Matrix username" default:""`
	Password    string `koanf:"password" json:"password,omitempty" doc:"Matrix password" default:""`
	RoomID      string `koanf:"roomid" json:"roomid,omitempty" doc:"Room ID to send notifications to" default:""`
	Insecure    bool   `koanf:"ignoressl" json:"ignoressl,omitempty" doc:"Ignore TLS/SSL errors" default:"false"`
}

type Mattermost struct {
	AlertCommon `koanf:",squash"`
	Webhook     string              `koanf:"webhook" json:"webhook,omitempty" doc:"Mattermost webhook URL" default:""`
	Channel     string              `koanf:"channel" json:"channel,omitempty" doc:"Mattermost channel" default:""`
	Priority    string              `koanf:"priority" json:"priority,omitempty" enum:"standard,important,urgent" doc:"Mattermost message priority" default:"standard"`
	Username    string              `koanf:"username" json:"username,omitempty" doc:"Override Mattermost username for messages"`
	Insecure    bool                `koanf:"ignoressl" json:"ignoressl,omitempty" doc:"Ignore TLS/SSL errors" default:"false"`
	Headers     []map[string]string `koanf:"headers" json:"headers,omitempty" doc:"HTTP headers to include with Mattermost notifications" `
}

type Ntfy struct {
	AlertCommon `koanf:",squash"`
	Server      string              `koanf:"server" json:"server,omitempty" doc:"Ntfy Server address" default:""`
	Topic       string              `koanf:"topic" json:"topic,omitempty" doc:"Ntfy topic" default:""`
	Insecure    bool                `koanf:"ignoressl" json:"ignoressl,omitempty" doc:"Ignore TLS/SSL errors" default:"false"`
	Headers     []map[string]string `koanf:"headers" json:"headers,omitempty" doc:"HTTP headers to include with Ntfy notifications"`
}

type Pushover struct {
	AlertCommon `koanf:",squash"`
	Token       string `koanf:"token" json:"token,omitempty" doc:"Pushover app token" default:""`
	Userkey     string `koanf:"userkey" json:"userkey,omitempty" doc:"Pushover user key" default:""`
	Devices     string `koanf:"devices" json:"devices,omitempty" doc:"Pushover devices to target for notification" default:""`
	Sound       string `koanf:"sound" json:"sound,omitempty" doc:"Pushover notification sound" default:"pushover"`
	Priority    int    `koanf:"priority" json:"priority,omitempty" minimum:"-2" maximum:"2" doc:"Pushover message priority" default:"0"`
	Retry       int    `koanf:"retry" json:"retry,omitempty" doc:"Retry interval for emergency notifications (Priority 2)" default:"0"`
	Expire      int    `koanf:"expire" json:"expire,omitempty" doc:"Expiration timer for emergency notifications (Priority 2)" default:"0"`
	TTL         int    `koanf:"ttl" json:"ttl,omitempty" doc:"Time to Live for notification messages" default:"0"`
}

type Signal struct {
	AlertCommon `koanf:",squash"`
	Server      string   `koanf:"server" json:"server,omitempty" doc:"Signal REST API server hostname or IP address" default:""`
	Account     string   `koanf:"account" json:"account,omitempty" doc:"Number of account used to send messages" default:""`
	Recipients  []string `koanf:"recipients" json:"recipients,omitempty" doc:"List of recipients to receive messages"`
	Insecure    bool     `koanf:"ignoressl" enum:"true,false" json:"ignoressl,omitempty" default:"false"`
}

type SMTP struct {
	AlertCommon `koanf:",squash"`
	Server      string `koanf:"server" json:"server,omitempty" doc:"SMTP server hostname or IP address" default:""`
	Port        int    `koanf:"port" json:"port,omitempty" minimum:"1" maximum:"65535" doc:"SMTP server port" default:"25"`
	TLS         bool   `koanf:"tls" json:"tls,omitempty" enum:"true,false" doc:"Enable/Disable TLS connection" default:"false"`
	AuthType    string `koanf:"authtype" json:"authtype,omitempty" enum:"plain,plain-noenc,login,login-noenc,noauth,cram-md5,xoauth2,scram-sha-1,scram-sha-1-plus,scram-sha-256,scram-sha-256-plus,autodiscover" doc:"SMTP Authentication type" default:"plain"`
	User        string `koanf:"user" json:"user,omitempty" doc:"SMTP user for authentication" default:""`
	Password    string `koanf:"password" json:"password,omitempty" doc:"SMTP password for authentication" default:""`
	From        string `koanf:"from" json:"from,omitempty" format:"email" doc:"SMTP sender" default:""`
	Recipient   string `koanf:"recipient" json:"recipient,omitempty" format:"email" doc:"SMTP recipient" default:""`
	Thread      string `koanf:"thread" json:"thread" enum:"day,camera" doc:"Specify method of email threading" default:"day"`
	Insecure    bool   `koanf:"ignoressl" enum:"true,false" json:"ignoressl,omitempty" default:"false"`
	MsgUUID     bool   `koanf:"msguuid" json:"msguuid,omitempty" enum:"true,false" doc:"Generate message-id from uuid" default:"false"`
}

type Telegram struct {
	AlertCommon     `koanf:",squash"`
	ChatID          int64  `koanf:"chatid" json:"chatid,omitempty" doc:"Telegram chat ID" default:"0"`
	MessageThreadID int    `koanf:"message_thread_id" json:"message_thread_id,omitempty" doc:"Send message to thread by ID" default:"0"`
	Token           string `koanf:"token" json:"token,omitempty" doc:"Telegram bot token" default:""`
	SendClip        bool   `koanf:"send_clip" json:"send_clip,omitempty" doc:"Send event video clip instead of snapshot image" default:"false"`
}

type Webhook struct {
	AlertCommon `koanf:",squash"`
	Server      string              `koanf:"server" json:"server,omitempty" doc:"Webhook address" default:""`
	Insecure    bool                `koanf:"ignoressl" json:"insecure,omitempty" doc:"Ignore TLS/SSL errors" default:"false"`
	Method      string              `koanf:"method" json:"method,omitempty" enum:"GET,POST" doc:"HTTP method for webhook notifications" default:"POST"`
	Params      []map[string]string `fix:"params" json:"params,omitempty" doc:"URL parameters for webhook notifications"`
	Headers     []map[string]string `koanf:"headers" json:"headers,omitempty" doc:"HTTP headers for webhook notifications"`
	Template    interface{}         `koanf:"template" json:"template,omitempty" doc:"Custom message template"`
}

type Monitor struct {
	Enabled  bool   `koanf:"enabled" json:"enabled" enum:"true,false" doc:"Enable monitoring via external uptime application" default:"false"`
	URL      string `koanf:"url" json:"url,omitempty" doc:"Address of monitoring server" default:""`
	Interval int    `koanf:"interval" json:"interval,omitempty" minimum:"1" maximum:"10000000" doc:"Interval between check-in messages" default:"60"`
	Insecure bool   `koanf:"ignoressl" json:"ignoressl,omitempty" enum:"true,false" doc:"Ignore TLS/SSL errors" default:"false"`
}
