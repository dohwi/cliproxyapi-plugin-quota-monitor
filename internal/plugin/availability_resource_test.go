package plugin

import (
	"strings"
	"testing"

	"quota-monitor/internal/dashboard"
)

func TestResourceSnapshotExposesAvailability(t *testing.T) {
	body := resourceSnapshot()
	if _, ok := body["availability"]; !ok {
		t.Fatal("resource snapshot must carry availability so the dashboard and tab bar share one number")
	}
}

// The pooled availability strip was removed from the dashboard (remaining quota
// is shown per account card only). The server still exposes `availability` for
// other consumers (host tab bar, pipaya), covered above.
func TestDashboardHasNoFleetAvailabilityStrip(t *testing.T) {
	for _, token := range []string{
		"fleetAvailability", "renderFleetAvailability", "fleetExtraRows", "fleetLabel",
		".fleet-chip", "'fleet.",
	} {
		if strings.Contains(dashboard.HTML, token) {
			t.Errorf("dashboard still contains removed fleet summary token %q", token)
		}
	}
}
