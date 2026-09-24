# Sample Config { data-search-exclude }

A full config file template has been provided below:

```yaml
app:
  mode:
  api:
    enabled:
    port:
    
frigate:
  server: 
  ignoressl:
  public_url:
  headers:
  startup_check:
    attempts:
    interval:

  webapi:
    enabled: 
    interval: 
    
  mqtt: 
    enabled: 
    server: 
    port:
    clientid:
    username: 
    password: 
    topic_prefix: 
  
  cameras:
    exclude:
      - test_cam_01

alerts:  
  general:
    title:
    timeformat:
    nosnap:
    snap_bbox:
    snap_timestamp:
    snap_crop:
    snap_hires:
    max_snap_retry:
    notify_once:
    notify_detections:
    recheck_delay:
    audio_only:

  quiet:
    start:
    end:

  zones:
    unzoned: allow
    allow:
     - test_zone_01
    block:
     - test_zone_02

  labels:
    min_score:
    allow:
     - person
     - dog
    block:
     - bird

  sublabels:
    allow:
     - ABCD
    block:
     - EFGH

  license_plate:
    enabled: false
    allow:
    block:

  apprise_api:
    enabled: false
    server:
    token:
    urls:
    tags:
    ignoressl:
    template:

  discord:
    enabled: false
    webhook:
    disable_embed:
    template:

  feishu:
    - enabled: false
      server:
      app_id:
      app_secret:
      chat_id:
      send_text:
      send_snapshot:
      send_preview:
      send_clip:
      clip_source:
      genai_timeout:
      label_names:
      gif_repeats:
      merge_window:
      extra_cameras: {}
      max_clips:
      ignoressl:
      latitude:
      longitude:
      timelapses:
        - camera: garden
          trigger: sunset
          period: sunrise_sunset
          title: "{{ .CameraName }} 每日延时摄影 {{ .Date }}"
          collection: 每日延时摄影
          delete_policy: rolling
          retention_days: 7
          duration_seconds: 60
          fps: 15
          encoder: auto
          frame_sampling: auto
          # height: 1080  # Omit to retain the recording stream's resolution
      template:

  gotify:
    enabled: false
    server:
    token:
    priority:
    ignoressl:
    template:
  
  matrix:
    enabled: false
    server:
    username:
    password:
    roomid:
    ignoressl:
    template:

  mattermost:
    enabled: false
    webhook:
    channel:
    username:
    priority:
    ignoressl:
    headers:
    template:

  ntfy:
    enabled: false
    server:
    topic:
    ignoressl:
    headers:
    template:

  pushover:
    enabled: false
    token:
    userkey:
    devices:
    sound:
    priority:
    retry:
    expire:
    ttl:
    template:

  signal:
    enabled: false
    server:
    account:
    recipients:
    ignoressl:
    template:

  smtp:
    enabled: false
    server:
    port:
    tls:
    authtype:
    user:
    password:
    recipient:
    msguuid:
    thread:
    template:

  telegram:
    enabled: false
    chatid:
    send_clip:
    message_thread_id:
    token:
    template:

  webhook:
    enabled: false
    server: 
    ignoressl:
    method:
    params:
    headers:
    template:


monitor:
  enabled: false
  url: 
  interval: 
  ignoressl: 
```
