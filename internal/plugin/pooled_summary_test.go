package plugin

import (
	"strings"
	"testing"

	"quota-monitor/internal/dashboard"
	quotamonitor "quota-monitor/internal/quota"
)

// Remaining quota is reported per account only: no pooled fleet average or
// per-provider overview is computed or sent.
func TestResourceSnapshotHasNoPooledSummaries(t *testing.T) {
	body := resourceSnapshot()
	for _, key := range []string{"availability", "overview"} {
		if _, ok := body[key]; ok {
			t.Errorf("resource snapshot must not carry pooled %q", key)
		}
	}
}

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

func TestDataAccountsHasNoPooledSummaries(t *testing.T) {
	reset(t)
	used := 25.0
	state.mu.Lock()
	state.configured = true
	state.snapshotComplete = true
	state.cachedAt = now()
	state.last = []quotamonitor.AccountQuota{{AccountKey: "k1", Provider: "codex", Windows: []quotamonitor.QuotaWindow{{Name: "primary", UsedPercent: &used}}}, {Provider: "codex"}}
	state.mu.Unlock()
	code, body := decodeMgmt(t, handleManagementHandle(request(mgmtBase+"/data/accounts")))
	if code != 200 {
		t.Fatal(code)
	}
	if accounts, ok := body["accounts"].([]any); !ok || len(accounts) != 2 {
		t.Fatalf("accounts = %#v, want 2 per-account entries", body["accounts"])
	}
	for _, key := range []string{"availability", "overview"} {
		if _, ok := body[key]; ok {
			t.Errorf("data/accounts must not carry pooled %q", key)
		}
	}
}
