package config

import "fmt"

func (c *Config) validateHealthAlerts() []string {
	h := &c.Alerts.Health
	if !h.Enabled {
		return nil
	}
	var errs []string
	if err := h.Normalize(); err != nil {
		errs = append(errs, err.Error())
	}
	if !c.App.API.Enabled {
		errs = append(errs, "Health alerts require app.api.enabled")
	}
	if len(h.FeishuProfiles) == 0 {
		errs = append(errs, "Health alerts require at least one feishu_profiles index")
	}
	seen := make(map[int]bool)
	for _, id := range h.FeishuProfiles {
		if id < 0 || id >= len(c.Alerts.Feishu) || !c.Alerts.Feishu[id].Enabled {
			errs = append(errs, fmt.Sprintf("Health alerts require an enabled Feishu profile at index %d", id))
		}
		if seen[id] {
			errs = append(errs, "Health alerts feishu_profiles must not contain duplicates")
		}
		seen[id] = true
	}
	return errs
}
