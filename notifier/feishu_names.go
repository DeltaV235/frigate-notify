package notifier

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/0x2142/frigate-notify/config"
	"github.com/0x2142/frigate-notify/models"
	"github.com/0x2142/frigate-notify/util"
)

const feishuNameCacheTTL = 10 * time.Minute

var (
	feishuNameMu      sync.Mutex
	feishuZoneNames   map[string]string
	feishuNamesLoaded time.Time
)

// feishuEnrichEvent fills the display-friendly label & zone names the Feishu
// templates render, so notifications read as "检测到 人，区域：车库道路"
// instead of "person / zone_a0874d40".
func feishuEnrichEvent(event models.Event, profile models.Feishu) models.Event {
	event = feishuEnrichLabels(event, profile)
	zoneNames := feishuFriendlyZoneNames(event.Camera, event.Zones)
	event.Extra.FriendlyZoneList = strings.Join(dedupeStrings(zoneNames), "、")
	return event
}

// feishuEnrichReviewEvent fills the same display names for a review end notification,
// which may cover several reviews. Zone names are resolved per camera - a zone ID only
// means something alongside the camera it belongs to, so a merged set of reviews cannot
// be looked up as one.
func feishuEnrichReviewEvent(event models.Event, profile models.Feishu, reviews []models.Review) models.Event {
	event = feishuEnrichLabels(event, profile)
	var zoneNames []string
	for _, review := range reviews {
		zoneNames = append(zoneNames, feishuFriendlyZoneNames(review.Camera, review.Data.Zones)...)
	}
	event.Extra.FriendlyZoneList = strings.Join(dedupeStrings(zoneNames), "、")
	return event
}

// feishuEnrichLabels fills the display-friendly label names
func feishuEnrichLabels(event models.Event, profile models.Feishu) models.Event {
	var labels []string
	for _, label := range splitList(event.Extra.LabelList) {
		labels = append(labels, feishuLabelName(label, profile))
	}
	for _, sublabel := range splitList(event.Extra.SubLabelList) {
		// Sublabels are more specific than labels, so prefer them
		if sublabel != "" && sublabel != event.Label {
			labels = append(labels, feishuLabelName(sublabel, profile))
		}
	}
	// Audio-only reviews carry no labels at all
	if len(labels) == 0 {
		for _, audio := range splitList(event.Extra.Audio) {
			labels = append(labels, feishuLabelName(audio, profile))
		}
	}
	event.Extra.FriendlyLabelList = strings.Join(dedupeStrings(labels), "、")
	return event
}

// feishuLabelName resolves a label's display name, falling back to the raw label
func feishuLabelName(label string, profile models.Feishu) string {
	if name, ok := profile.LabelNames[label]; ok && name != "" {
		return name
	}
	return label
}

// feishuFriendlyZoneNames maps zone IDs to their configured friendly names,
// falling back to the raw ID for zones without one
func feishuFriendlyZoneNames(camera string, zoneIDs []string) []string {
	if len(zoneIDs) == 0 {
		return nil
	}
	names := loadFrigateZoneNames()
	output := make([]string, 0, len(zoneIDs))
	for _, zoneID := range zoneIDs {
		if name := names[camera+"|"+zoneID]; name != "" {
			output = append(output, name)
		} else {
			output = append(output, zoneID)
		}
	}
	return output
}

// feishuZoneKeys returns every name a set of zones could be recognised by on another
// camera: the configured friendly name and the raw zone ID. Cameras covering one area
// rarely use the same zone IDs, and a zone may be named on only one of them, so matching
// on either form is what lets two cameras be recognised as watching the same place.
//
// Note that this can query Frigate when the name cache has expired, so it must never be
// called while holding a merge lock.
func feishuZoneKeys(camera string, zoneIDs []string) []string {
	if len(zoneIDs) == 0 {
		return nil
	}
	loadFrigateZoneNames()
	return feishuZoneKeysCached(camera, zoneIDs)
}

// feishuZoneKeysCached resolves zone keys from the already loaded names only, so it can
// be used while holding a merge lock. Callers which may be first must use feishuZoneKeys.
func feishuZoneKeysCached(camera string, zoneIDs []string) []string {
	if len(zoneIDs) == 0 {
		return nil
	}
	names := feishuCachedZoneNames()
	keys := make([]string, 0, len(zoneIDs)*2)
	for _, zoneID := range zoneIDs {
		keys = append(keys, zoneID)
		if friendly := names[camera+"|"+zoneID]; friendly != "" {
			keys = append(keys, friendly)
		}
	}
	return dedupeStrings(keys)
}

// feishuCachedZoneNames returns the zone names already loaded. The map is replaced
// wholesale rather than edited, so handing out the current one is safe.
func feishuCachedZoneNames() map[string]string {
	feishuNameMu.Lock()
	defer feishuNameMu.Unlock()
	return feishuZoneNames
}

// loadFrigateZoneNames reads zone friendly names out of the Frigate config,
// caching them so every notification does not trigger another request
func loadFrigateZoneNames() map[string]string {
	feishuNameMu.Lock()
	defer feishuNameMu.Unlock()
	if feishuZoneNames != nil && time.Since(feishuNamesLoaded) < feishuNameCacheTTL {
		return feishuZoneNames
	}

	url := config.ConfigData.Frigate.Server + "/api/config"
	response, err := util.HTTPGet(url, config.ConfigData.Frigate.Insecure, "", config.ConfigData.Frigate.Headers...)
	if err != nil {
		log.Warn().
			Err(err).
			Msg("Unable to read zone names from Frigate, using zone IDs")
		return keepZoneNames()
	}

	var frigateConfig struct {
		Cameras map[string]struct {
			Zones map[string]struct {
				FriendlyName string `json:"friendly_name"`
			} `json:"zones"`
		} `json:"cameras"`
	}
	if err := json.Unmarshal(response, &frigateConfig); err != nil {
		log.Warn().
			Err(err).
			Msg("Unable to parse zone names from Frigate, using zone IDs")
		return keepZoneNames()
	}

	names := make(map[string]string)
	for camera, cameraConfig := range frigateConfig.Cameras {
		for zoneID, zone := range cameraConfig.Zones {
			if friendly := strings.TrimSpace(zone.FriendlyName); friendly != "" {
				names[camera+"|"+zoneID] = friendly
			}
		}
	}
	feishuZoneNames = names
	feishuNamesLoaded = time.Now()
	log.Debug().
		Int("zones", len(names)).
		Msg("Loaded zone friendly names from Frigate")
	return names
}

// keepZoneNames returns the cached names, so a transient Frigate error does not
// wipe out names we already resolved
func keepZoneNames() map[string]string {
	if feishuZoneNames != nil {
		return feishuZoneNames
	}
	return map[string]string{}
}

// splitList splits a comma separated list built by setExtras
func splitList(list string) []string {
	var output []string
	for _, item := range strings.Split(list, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			output = append(output, trimmed)
		}
	}
	return output
}

func dedupeStrings(items []string) []string {
	var output []string
	for _, item := range items {
		if item == "" {
			continue
		}
		duplicate := false
		for _, existing := range output {
			if existing == item {
				duplicate = true
				break
			}
		}
		if !duplicate {
			output = append(output, item)
		}
	}
	return output
}
