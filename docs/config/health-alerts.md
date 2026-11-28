# Camera health alerts from Alertmanager

Frigate-Notify can receive camera availability alerts and send them through
selected existing Feishu profiles. This receiver is disabled by default.
Object/review filters, snapshots, clips, and timelapses are independent of these
health notifications. No service restart or agent action is performed.

Health messages are sent as Feishu interactive cards (Card JSON 2.0), so firing
and recovery are visually distinct: firing uses a red header, recovery a green
one. Card titles and fields use the camera's Frigate `friendly_name`, with the
existing display-name fallback when no friendly name is configured. They show the
camera, status, incident times, and the recovery duration. Alertmanager
annotations and internal alert names are not included in Feishu health messages.
The card contains only its title and fields; no footer is added.

## Frigate-Notify configuration

Merge this example into the application configuration; the camera IDs are
examples, not cameras that are automatically exempted:

```yaml
app:
  api:
    enabled: true
    port: 8000

alerts:
  health:
    enabled: true
    camera_label: camera_name
    alert_names: [FrigateCameraUnavailable]
    feishu_profiles: [0] # Zero-based indexes in alerts.feishu
    exempt_cameras:
      - cam_example_disabled
      - cam_example_maintenance
    state_file: /app/log/health-alert-state.json
    reminder:
      strategy: exponential
      initial_interval: 15m
      multiplier: 2
      max_interval: 4h
```

The selected Feishu profiles must exist and be enabled. The receiver uses their
app/chat settings to send interactive cards, independently of their event
`send_text` setting. Card JSON 2.0 requires Feishu client 7.20 or later; older
clients show the card title and an upgrade prompt instead of the fields.
`exempt_cameras` matches exact, case-sensitive Frigate camera IDs, not
display names, regular expressions, or prefixes. Exemptions suppress initial,
repeat, and recovery health messages, without suppressing object/review alerts.
When an exempt camera appears in a webhook, its existing reminder state is
discarded. Removing the exemption makes its next firing webhook start a new
notification sequence.

The application-wide `/api/v1/notif_state` switch also mutes health delivery.
Webhooks received while muted are acknowledged and skipped; a recovery that
occurs entirely while muted is not replayed automatically later.

Mount the state file's **directory** persistently. State is written atomically
and includes the latest incident start time, last successful delivery, and next
reminder interval for each label set and Feishu destination. Only successful
deliveries advance backoff. A new incident starts again at the initial interval;
delayed messages from older incidents are ignored. Resolved incident tombstones
are retained for 30 days. Use one receiver process per state file.

After the first notification, intervals are 15 minutes, 30 minutes, 1 hour,
2 hours, and then 4 hours repeatedly. A resolved event bypasses backoff. Before
claiming recovery, the sender requires the camera to have positive `camera_fps`
in `/api/stats` with a `service.last_updated` no older than 120 seconds. This
confirms frame input for the detection stream, not every recording/audio role.
Missing, stale, or zero-FPS stats cause HTTP 503 so Alertmanager can retry the
resolved webhook, rather than reporting an unverified recovery.

## Prometheus and Alertmanager

Create a Prometheus alert using the existing availability expression, retaining
the `camera_name` label and using `for: 5m`. Do not put changing FPS values or
timestamps into labels; use annotations instead, to keep alert identity stable.
Disabled/maintenance cameras and missing telemetry need deliberate rules:
an expression disappearing is not proof that a camera recovered.

Add a child route and receiver to the existing Alertmanager configuration:

```yaml
route:
  # Preserve your existing default receiver and other routes.
  routes:
    - receiver: frigate-notify-health
      matchers:
        - alertname="FrigateCameraUnavailable"
      group_by: [alertname, instance, camera_name]
      group_wait: 10s
      group_interval: 1m
      repeat_interval: 1m

receivers:
  - name: frigate-notify-health
    webhook_configs:
      - url: http://frigate-notify:8000/api/v1/alertmanager
        send_resolved: true
        max_alerts: 0
```

The hostname/port above are examples. Alertmanager sends frequent heartbeats;
Frigate-Notify gates Feishu delivery according to backoff. There is no autonomous
reminder timer: Alertmanager silences/inhibitions stop incoming reminders.
Delivery timing is quantized by the webhook interval. Prometheus's `for` controls
the initial failure confirmation; Frigate-Notify does not repeat that delay.

## Receiver behavior

`POST /api/v1/alertmanager` accepts the standard Alertmanager v4 payload, with at
most 100 alerts per request and a 256 KiB body limit. The receiver is intended
for internal network access; the existing API has no built-in authentication.

- HTTP 200: delivered or intentionally skipped; `sent` and `skipped` count
  destination deliveries (unmatched alert names count once).
- HTTP 400/422: invalid payload; no alerts in the batch have been delivered.
- HTTP 404: health receiver disabled.
- HTTP 503: incomplete delivery, recovery verification, or state checkpoint;
  retry the batch. Successful destinations are checkpointed independently.

Messages are delivered at least once. A crash after Feishu accepts a message but
before its state checkpoint, or an ambiguous HTTP timeout, can still produce a
duplicate. State corruption fails closed instead of resetting all reminders.
