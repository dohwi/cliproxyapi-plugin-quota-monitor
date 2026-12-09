package plugin

import (
	"quota-monitor/internal/availability"
	quotamonitor "quota-monitor/internal/quota"
)

// distinctPools counts the provider/model-pool units the dashboard groups cards into.
func distinctPools(accounts []quotamonitor.AccountQuota) int {
	seen := map[string]bool{}
	for _, unit := range availability.AccountPoolKeys(accounts) {
		seen[unit] = true
	}
	return len(seen)
}

// windowRemaining returns the remaining percent of the first account-wide
// (non-scoped) window with the given duration.
func windowRemaining(windows []quotamonitor.QuotaWindow, minutes int) (float64, bool) {
	for _, w := range windows {
		if w.WindowMinutes == nil || *w.WindowMinutes != minutes || w.RemainingPercent == nil {
			continue
		}
		if w.Name != "primary" && w.Name != "secondary" && w.Name != "five_hour" && w.Name != "seven_day" && w.Name != "weekly" {
			continue
		}
		return *w.RemainingPercent, true
	}
	return 0, false
}
