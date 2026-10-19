package apiv1

import (
	"context"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
	"github.com/0x2142/frigate-notify/notifier"
	"github.com/danielgtaylor/huma/v2"
	"github.com/rs/zerolog/log"
)

type AlertmanagerInput struct{ Body models.AlertmanagerWebhook }
type AlertmanagerOutput struct{ Body notifier.HealthAlertResult }

func PostAlertmanager(ctx context.Context, input *AlertmanagerInput) (*AlertmanagerOutput, error) {
	h := config.ConfigData.Alerts.Health
	if !h.Enabled {
		return nil, huma.Error404NotFound("health alert receiver is disabled")
	}
	if err := notifier.ValidateHealthWebhook(h, input.Body); err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}
	if !config.Internal.Status.Notifications.Enabled {
		return &AlertmanagerOutput{Body: notifier.HealthAlertResult{Skipped: len(input.Body.Alerts)}}, nil
	}
	result, err := notifier.ReceiveHealthAlerts(ctx, input.Body)
	if err != nil {
		log.Error().Err(err).Msg("Health alert delivery or checkpoint failed")
		return nil, huma.Error503ServiceUnavailable("health alert delivery incomplete; retry this webhook")
	}
	return &AlertmanagerOutput{Body: result}, nil
}
