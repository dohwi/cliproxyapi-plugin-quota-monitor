package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"quota-monitor/internal/availability"
	"quota-monitor/internal/overview"
	quotamonitor "quota-monitor/internal/quota"
)

func TestCodexGPTImagePassiveHeadersPreserveAccountQuotaAcrossPipeline(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)
	min300, min10080 := 300, 10080
	rem80, rem60 := 80.0, 60.0
	used20, used40 := 20.0, 40.0
	unavail := true

	adapter := quotamonitor.NewAdapter()
	adapter.Clock = func() time.Time { return t1 }

	// Step 1: Parse fresh passive GPT Image headers returned after a /v1/images/generations 429.
	authJSON := fmt.Sprintf(`{
		"files": [{
			"auth_index": "1",
			"provider": "codex",
			"email": "user@example.com",
			"unavailable": true,
			"quota": {
				"observed_at": %q,
				"signals": {
					"retry-after": "300",
					"x-codex-active-limit": "imagegen_premium",
					"x-codex-primary-window-minutes": "1440",
					"x-codex-primary-used-percent": "100",
					"x-codex-primary-reset-after-seconds": "43200",
					"x-codex-allowed": "false",
					"x-codex-limit-reached": "true"
				}
			}
		}]
	}`, t1.Format(time.RFC3339))
	fresh, err := adapter.ParseAuthFilesJSON([]byte(authJSON))
	if err != nil || len(fresh) != 1 {
		t.Fatalf("ParseAuthFilesJSON failed: err=%v len=%d", err, len(fresh))
	}
	if fresh[0].Operational == nil {
		fresh[0].Operational = &quotamonitor.OperationalStatus{Unavailable: &unavail}
	}

	// Previous confirmed active WHAM snapshot for the same account.
	prev := []quotamonitor.AccountQuota{{
		AccountKey:    fresh[0].AccountKey,
		AuthIndex:     "1",
		Provider:      "codex",
		Account:       "user@example.com",
		PlanType:      "plus",
		Status:        quotamonitor.StatusKnown,
		Source:        "active",
		LastSuccessAt: &t0,
		ObservedAt:    &t0,
		FetchedAt:     t0,
		Windows: []quotamonitor.QuotaWindow{
			{Name: "primary", WindowMinutes: &min300, UsedPercent: &used20, RemainingPercent: &rem80},
			{Name: "secondary", WindowMinutes: &min10080, UsedPercent: &used40, RemainingPercent: &rem60},
		},
	}}

	merged := applyLastGoodWindows(fresh, prev)
	if len(merged) != 1 {
		t.Fatalf("merged len = %d", len(merged))
	}
	acc := merged[0]

	// 1. Account-wide 5h and 7d windows must remain intact alongside imagegen-primary.
	byName := make(map[string]quotamonitor.QuotaWindow, len(acc.Windows))
	for _, w := range acc.Windows {
		byName[w.Name] = w
	}
	if w, ok := byName["primary"]; !ok || w.WindowMinutes == nil || *w.WindowMinutes != 300 || w.RemainingPercent == nil || *w.RemainingPercent != 80 {
		t.Fatalf("5h primary window corrupted/lost: %+v", acc.Windows)
	}
	if w, ok := byName["secondary"]; !ok || w.WindowMinutes == nil || *w.WindowMinutes != 10080 || w.RemainingPercent == nil || *w.RemainingPercent != 60 {
		t.Fatalf("weekly secondary window corrupted/lost: %+v", acc.Windows)
	}
	if w, ok := byName["imagegen-primary"]; !ok || w.WindowMinutes == nil || *w.WindowMinutes != 1440 || w.RemainingPercent == nil || *w.RemainingPercent != 0 {
		t.Fatalf("imagegen-primary missing: %+v", acc.Windows)
	}
	if acc.ObservedAt == nil || !acc.ObservedAt.Equal(t0) {
		t.Fatalf("ObservedAt = %v, want preserved active observation time %v", acc.ObservedAt, t0)
	}

	// 2. Fleet availability must retain 80%/60% even when imagegen 429 tripped host unavailable=true.
	avail := availability.Compute(merged)
	if len(avail) != 1 || avail[0].Key != "codex" {
		t.Fatalf("availability = %+v, want single codex entry", avail)
	}
	if avail[0].RemainingPercent != 60 || avail[0].ShortRemainingPercent == nil || *avail[0].ShortRemainingPercent != 80 || avail[0].WeeklyRemainingPercent == nil || *avail[0].WeeklyRemainingPercent != 60 {
		t.Fatalf("availability percentages corrupted: %+v", avail[0])
	}

	// 3. Overview must not be polluted by exhausted 1440m imagegen window.
	ov := overview.Build(merged, false)[1]
	if ov.RemainingPercent == nil || *ov.RemainingPercent != 60 || len(ov.Limits) != 2 {
		t.Fatalf("overview corrupted by imagegen window: %+v", ov)
	}

	// 4. Probe tier must stay healthy even when imagegen 429 set host unavailable=true.
	if tier := classifyAccountTier(acc, false); tier != tierHealthy {
		t.Fatalf("classifyAccountTier = %v, want tierHealthy", tier)
	}

	// 5. Label-only x-codex-imagegen-limit-name AND zero-minute disabled scoped secondary
	//    with bare 1440m OR durationless partial must preserve existing 5h=80% / 7d=60%
	//    AND retain imagegen-primary=0%.
	for _, tc := range []struct {
		name  string
		extra string
		dur   string
	}{
		{"label-only-1440m", `"x-codex-imagegen-limit-name":"GPT Image",`, `"x-codex-primary-window-minutes":"1440",`},
		{"label-only-durationless", `"x-codex-imagegen-limit-name":"GPT Image",`, ""},
		{"zero-min-scoped-1440m", `"x-codex-imagegen-secondary-window-minutes":"0","x-codex-imagegen-secondary-used-percent":"0",`, `"x-codex-primary-window-minutes":"1440",`},
		{"zero-min-scoped-durationless", `"x-codex-imagegen-secondary-window-minutes":"0","x-codex-imagegen-secondary-used-percent":"0",`, ""},
	} {
		lblJSON := fmt.Sprintf(`{"files":[{"auth_index":"1","provider":"codex","email":"user@example.com","quota":{"observed_at":%q,"signals":{"x-codex-active-limit":"imagegen_premium",%s%s"x-codex-primary-used-percent":"100"}}}]}`, t1.Format(time.RFC3339), tc.extra, tc.dur)
		lblFresh, err := adapter.ParseAuthFilesJSON([]byte(lblJSON))
		if err != nil || len(lblFresh) != 1 {
			t.Fatalf("%s parse failed: err=%v", tc.name, err)
		}
		lblMerged := applyLastGoodWindows(lblFresh, prev)
		lblByName := make(map[string]quotamonitor.QuotaWindow, len(lblMerged[0].Windows))
		for _, w := range lblMerged[0].Windows {
			lblByName[w.Name] = w
		}
		if w, ok := lblByName["primary"]; !ok || *w.RemainingPercent != 80 {
			t.Fatalf("%s overwrote existing 5h primary: %+v", tc.name, lblMerged[0].Windows)
		}
		if w, ok := lblByName["imagegen-primary"]; !ok || *w.RemainingPercent != 0 {
			t.Fatalf("%s dropped imagegen-primary: %+v", tc.name, lblMerged[0].Windows)
		}
	}
}

func TestPrepareCodexMergePassiveNonStandardDurationChainAndOverview(t *testing.T) {
	min300, min1440, min10080 := 300, 1440, 10080
	rem80, rem60, rem0, rem50 := 80.0, 60.0, 0.0, 50.0

	// Step 1: 300m + 10080m receives bare passive primary(1440m, 0%) without x-codex-active-limit.
	prev := []quotamonitor.QuotaWindow{
		{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem80},
		{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
	}
	passive1440 := []quotamonitor.QuotaWindow{
		{Name: "primary", WindowMinutes: &min1440, RemainingPercent: &rem0},
	}
	merged1 := mergeCodexWindowFields(prev, passive1440, false)
	for _, w := range merged1 {
		if w.WindowMinutes != nil && *w.WindowMinutes == 1440 {
			t.Fatalf("bare passive 1440m must be dropped instead of kept in account set: %+v", merged1)
		}
	}
	ov1 := overview.Build([]quotamonitor.AccountQuota{{Provider: "codex", Status: quotamonitor.StatusKnown, Windows: merged1}}, false)[1]
	if ov1.RemainingPercent == nil || *ov1.RemainingPercent != 60 || len(ov1.Limits) != 2 {
		t.Fatalf("overview polluted after bare 1440m passive: %+v", ov1)
	}

	// Step 2: Follow-up durationless passive primary(50%) must update 300m (not get hijacked by 1440m).
	passiveNoDur := []quotamonitor.QuotaWindow{
		{Name: "primary", RemainingPercent: &rem50},
	}
	merged2 := mergeCodexWindowFields(merged1, passiveNoDur, false)
	avail2 := availability.Compute([]quotamonitor.AccountQuota{{Provider: "codex", Status: quotamonitor.StatusKnown, Windows: merged2}})
	if len(avail2) != 1 || avail2[0].ShortRemainingPercent == nil || *avail2[0].ShortRemainingPercent != 50 || avail2[0].WeeklyRemainingPercent == nil || *avail2[0].WeeklyRemainingPercent != 60 {
		t.Fatalf("durationless primary follow-up failed to update 5h window: merged=%+v avail=%+v", merged2, avail2)
	}
	ov2 := overview.Build([]quotamonitor.AccountQuota{{Provider: "codex", Status: quotamonitor.StatusKnown, Windows: merged2}}, false)[1]
	if ov2.RemainingPercent == nil || *ov2.RemainingPercent != 50 || len(ov2.Limits) != 2 {
		t.Fatalf("overview after durationless follow-up = %+v, want 50%% with 2 limits", ov2)
	}

	// Case B: Weekly-only account (10080m in primary slot) receives bare passive primary(1440m).
	prevWeeklyOnly := []quotamonitor.QuotaWindow{{Name: "primary", WindowMinutes: &min10080, RemainingPercent: &rem60}}
	mergedWeekly := mergeCodexWindowFields(prevWeeklyOnly, passive1440, false)
	availWeekly := availability.Compute([]quotamonitor.AccountQuota{{Provider: "codex", Status: quotamonitor.StatusKnown, Windows: mergedWeekly}})
	if len(availWeekly) != 1 || availWeekly[0].WeeklyRemainingPercent == nil || *availWeekly[0].WeeklyRemainingPercent != 60 {
		t.Fatalf("passive 1440m evicted weekly-in-primary window: merged=%+v avail=%+v", mergedWeekly, availWeekly)
	}
}

func TestCodexScopedMergeDeduplicationEvictionAndNoProbeStorm(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	min300, min1440, min10080 := 300, 1440, 10080
	rem80, rem60, rem0, rem40 := 80.0, 60.0, 0.0, 40.0
	pastReset := t0.Add(-5 * time.Minute)
	reached := true

	// 1. Passive durationless imagegen-primary merges with active WHAM imagegen-primary(1440m) into ONE row,
	//    and passive bengalfox-primary merges with WHAM codex_bengalfox into ONE row.
	passive := []quotamonitor.QuotaWindow{
		{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem80},
		{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
		{Name: "imagegen-primary", LimitName: "imagegen_premium", RemainingPercent: &rem0, LimitReached: &reached, ResetAt: &pastReset},
		{Name: "bengalfox-primary", WindowMinutes: &min300, RemainingPercent: &rem40},
	}
	activeWithScoped := []quotamonitor.QuotaWindow{
		{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem80},
		{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
		{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem40},
		{Name: "bengalfox-primary", LimitName: "GPT-5.3-Codex-Spark", WindowMinutes: &min300, RemainingPercent: &rem80},
	}
	mergedScoped := mergeCodexWindows(passive, activeWithScoped)
	if len(mergedScoped) != 4 {
		t.Fatalf("expected 4 deduplicated windows (primary, secondary, imagegen-primary, bengalfox-primary), got %d: %+v", len(mergedScoped), mergedScoped)
	}

	// 2. Expired exhausted scoped imagegen window must NOT trigger 60s probe storm in nextAccountProbeDue.
	accWithExpiredImg := quotamonitor.AccountQuota{
		AccountKey:    "acc-storm",
		Provider:      "codex",
		Status:        quotamonitor.StatusKnown,
		Source:        "active",
		LastSuccessAt: &t0,
		ObservedAt:    &t0,
		FetchedAt:     t0,
		Windows:       passive,
	}
	due := nextAccountProbeDue(accWithExpiredImg, false, t0)
	if due.Sub(t0) != probeIntervalHealthyKnown {
		t.Fatalf("nextAccountProbeDue = %v, want %v (must ignore expired scoped imagegen window)", due.Sub(t0), probeIntervalHealthyKnown)
	}

	// 3. Confirmed active WHAM omitting unused imagegen evicts old 0% imagegen-primary completely.
	activeNoScoped := []quotamonitor.QuotaWindow{
		{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem80},
		{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
	}
	afterReset := mergeCodexWindows(passive, activeNoScoped)
	if len(afterReset) != 2 {
		t.Fatalf("confirmed active WHAM failed to evict absent scoped rows: %+v", afterReset)
	}

	// 4. applyLastGoodWindows with retainActive=true must not re-inject stale passive imagegen from auth-files.
	tOld := t0.Add(-10 * time.Minute)
	staleAuthFile := []quotamonitor.AccountQuota{{
		AccountKey: "acc-evict",
		Provider:   "codex",
		Status:     quotamonitor.StatusKnown,
		ObservedAt: &tOld,
		Windows:    passive,
	}}
	confirmedActivePrev := []quotamonitor.AccountQuota{{
		AccountKey:    "acc-evict",
		Provider:      "codex",
		Status:        quotamonitor.StatusKnown,
		Source:        "active",
		LastSuccessAt: &t0,
		ObservedAt:    &t0,
		FetchedAt:     t0,
		Windows:       activeNoScoped,
	}}
	retained := applyLastGoodWindows(staleAuthFile, confirmedActivePrev)
	if len(retained[0].Windows) != 2 {
		t.Fatalf("retainActive re-injected stale passive scoped windows: %+v", retained[0].Windows)
	}

	// 5. Passive scoped window cap enforces <= maxCodexScopedWindows.
	manyPrev := make([]quotamonitor.QuotaWindow, 0, 40)
	for i := 0; i < 40; i++ {
		manyPrev = append(manyPrev, quotamonitor.QuotaWindow{Name: fmt.Sprintf("feat-%02d-primary", i), RemainingPercent: &rem80})
	}
	capped := mergeCodexWindowFields(manyPrev, []quotamonitor.QuotaWindow{{Name: "imagegen-primary", RemainingPercent: &rem40}}, false)
	if len(capped) > maxCodexScopedWindows {
		t.Fatalf("scoped window cap exceeded: got %d > %d", len(capped), maxCodexScopedWindows)
	}
}

func TestActiveProbeFeatureOnlyWHAMDoesNotFalsifyAccountSuccess(t *testing.T) {
	origNow := now
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Minute)
	now = func() time.Time { return t1 }
	defer func() { now = origNow }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status_code": 200,
			"body": "{\"rate_limit\":null,\"additional_rate_limits\":[{\"limit_name\":\"imagegen_premium\",\"metered_feature\":\"image_gen\",\"rate_limit\":{\"primary_window\":{\"used_percent\":35,\"limit_window_seconds\":86400}}}]}"
		}`))
	}))
	defer srv.Close()

	client := quotamonitor.NewClient(srv.URL, "secret-key")
	min300, min10080 := 300, 10080
	rem70, rem50 := 70.0, 50.0
	unavail := true
	prev := []quotamonitor.AccountQuota{{
		AccountKey:    "acc-null-main",
		AuthIndex:     "1",
		Provider:      "codex",
		Status:        quotamonitor.StatusKnown,
		Source:        "active",
		LastSuccessAt: &t0,
		ObservedAt:    &t0,
		FetchedAt:     t0,
		Operational:   &quotamonitor.OperationalStatus{Status: "unavailable", Unavailable: &unavail},
		Windows: []quotamonitor.QuotaWindow{
			{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem70},
			{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem50},
		},
	}}
	accounts := cloneAccounts(prev)

	probed := probeActivePerAccount(client, accounts, prev, nil, true)
	got := probed[0]
	if got.Status != quotamonitor.StatusStale || !got.Stale {
		t.Fatalf("rate_limit:null with only additional_rate_limits must mark account stale, got status=%q stale=%v", got.Status, got.Stale)
	}
	if got.LastSuccessAt == nil || !got.LastSuccessAt.Equal(t0) {
		t.Fatalf("LastSuccessAt must NOT advance on feature-only WHAM: got=%v want=%v", got.LastSuccessAt, t0)
	}
	if got.Operational == nil || got.Operational.Unavailable == nil || !*got.Operational.Unavailable {
		t.Fatalf("Operational.Unavailable must NOT be cleared on feature-only WHAM: %+v", got.Operational)
	}
	// Scoped imagegen window should still be refreshed alongside retained 5h/7d windows.
	foundImg := false
	for _, w := range got.Windows {
		if w.Name == "imagegen-primary" && w.RemainingPercent != nil && *w.RemainingPercent == 65 {
			foundImg = true
		}
	}
	if !foundImg {
		t.Fatalf("expected refreshed imagegen-primary (65%%) in windows: %+v", got.Windows)
	}

	// Re-applying an older passive auth-files snapshot (t1Old < t1, imagegen=0%)
	// must NOT roll the newer T2 WHAM imagegen=65% back to 0%, even though
	// account LastSuccessAt remained at t0 (< t1Old).
	t1Old := t0.Add(2 * time.Minute)
	rem0 := 0.0
	min1440 := 1440
	stalePassiveReapply := []quotamonitor.AccountQuota{{
		AccountKey:  "acc-null-main",
		AuthIndex:   "1",
		Provider:    "codex",
		Status:      quotamonitor.StatusKnown,
		ActiveLimit: "imagegen_premium",
		ObservedAt:  &t1Old,
		Windows:     []quotamonitor.QuotaWindow{{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0}},
	}}
	afterReapply := applyLastGoodWindows(stalePassiveReapply, probed)
	for _, w := range afterReapply[0].Windows {
		if w.Name == "imagegen-primary" && (w.RemainingPercent == nil || *w.RemainingPercent != 65) {
			t.Fatalf("older T1 passive imagegen=0 rolled back newer T2 WHAM imagegen=65: %+v", afterReapply[0].Windows)
		}
	}

	// Uncached Codex account receiving HTTP 200 WHAM rate_limit:null + imagegen=65%
	// must stay StatusUnknown (NOT StatusError) so it does not penalize fleet availability to 0%.
	uncached := []quotamonitor.AccountQuota{{
		AccountKey: "acc-uncached-null-main",
		AuthIndex:  "2",
		Provider:   "codex",
		Status:     quotamonitor.StatusUnknown,
	}}
	probedUncached := probeActivePerAccount(client, uncached, nil, nil, true)
	if probedUncached[0].Status != quotamonitor.StatusUnknown {
		t.Fatalf("uncached feature-only HTTP 200 WHAM set status=%q, want StatusUnknown", probedUncached[0].Status)
	}
	if probedUncached[0].LastSuccessAt != nil {
		t.Fatalf("uncached feature-only WHAM must leave LastSuccessAt nil, got %v", probedUncached[0].LastSuccessAt)
	}
	if len(probedUncached[0].Windows) != 1 || probedUncached[0].Windows[0].Name != "imagegen-primary" || *probedUncached[0].Windows[0].RemainingPercent != 65 {
		t.Fatalf("uncached feature-only WHAM failed to store imagegen=65%%: %+v", probedUncached[0].Windows)
	}
	rem80 := 80.0
	healthySibling := quotamonitor.AccountQuota{
		AccountKey: "acc-healthy-sibling",
		Provider:   "codex",
		Status:     quotamonitor.StatusKnown,
		Windows: []quotamonitor.QuotaWindow{
			{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem80},
			{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem80},
		},
	}
	availMix := availability.Compute([]quotamonitor.AccountQuota{probedUncached[0], healthySibling})
	if len(availMix) != 1 || availMix[0].RemainingPercent != 80 {
		t.Fatalf("uncached feature-only HTTP 200 WHAM dragged fleet average down from 80%%: %+v", availMix)
	}

	// Uncached Codex account whose first observation is a real GPT Image 429
	// (ActiveLimit=imagegen_premium, imagegen=0%, host unavailable=true with matching reset)
	// plus HTTP 200 WHAM rate_limit:null must NOT be promoted to routable-healthy AND
	// must be excluded from fleet availability (not counted as 0% dragging healthy 80% to 40%).
	imgReset := t1.Add(12 * time.Hour)
	reached := true
	uncachedImg429 := []quotamonitor.AccountQuota{{
		AccountKey:  "acc-uncached-img429",
		AuthIndex:   "3",
		Provider:    "codex",
		Status:      quotamonitor.StatusUnknown,
		ActiveLimit: "imagegen_premium",
		ObservedAt:  &t1,
		Operational: &quotamonitor.OperationalStatus{
			Status:         "unavailable",
			Unavailable:    &unavail,
			StatusMessage:  `{"error":{"type":"usage_limit_reached"}}`,
			NextRetryAfter: &imgReset,
		},
		Windows: []quotamonitor.QuotaWindow{{
			Name:             "imagegen-primary",
			LimitName:        "GPT Image",
			WindowMinutes:    &min1440,
			RemainingPercent: &rem0,
			LimitReached:     &reached,
			ResetAt:          &imgReset,
		}},
	}}
	if isAccountRoutableHealthy(uncachedImg429[0]) {
		t.Fatalf("unmeasured Codex account with scoped 429 must NOT be promoted to routable-healthy")
	}
	availUncached429 := availability.Compute([]quotamonitor.AccountQuota{uncachedImg429[0], healthySibling})
	if len(availUncached429) != 1 || availUncached429[0].RemainingPercent != 80 {
		t.Fatalf("unmeasured Codex account with scoped image 429 dragged sibling 80%% down: %+v", availUncached429)
	}

	// Non-standard top-level WHAM rate_limit (e.g. 60m / 3600s) still counts as active probe success.
	srv60 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status_code": 200,
			"body": "{\"rate_limit\":{\"primary_window\":{\"used_percent\":30,\"limit_window_seconds\":3600}}}"
		}`))
	}))
	defer srv60.Close()
	client60 := quotamonitor.NewClient(srv60.URL, "secret-key")
	probed60 := probeActivePerAccount(client60, []quotamonitor.AccountQuota{{
		AccountKey: "acc-60m-wham",
		AuthIndex:  "4",
		Provider:   "codex",
		Status:     quotamonitor.StatusUnknown,
	}}, nil, nil, true)
	if probed60[0].Status != quotamonitor.StatusKnown || probed60[0].LastSuccessAt == nil {
		t.Fatalf("top-level 60m WHAM rate_limit failed to count as active probe success: %+v", probed60[0])
	}
	if tier := classifyAccountTier(probed60[0], false); tier != tierHealthy {
		t.Fatalf("top-level 60m WHAM account tier = %v, want tierHealthy", tier)
	}
	ov60 := overview.Build(probed60, false)[1]
	if ov60.RemainingPercent == nil || *ov60.RemainingPercent != 70 || len(ov60.Limits) != 1 || ov60.Limits[0].Name != "window-60m" {
		t.Fatalf("top-level 60m WHAM overview = %+v, want window-60m 70%%", ov60)
	}
}

func TestCodexScopedBlockRoutingDustClampAndAuthFailurePriority(t *testing.T) {
	origNow := now
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	now = func() time.Time { return t0 }
	defer func() { now = origNow }()

	min300, min1440, min10080 := 300, 1440, 10080
	rem4, rem60, rem0 := 4.0, 60.0, 0.0
	unavail := true
	reached := true
	imgReset := t0.Add(12 * time.Hour)
	fiveReset := t0.Add(3 * time.Hour)
	usedAt := t0.Add(-1 * time.Minute)

	// 1. Healthy Codex account (4% 5h dust, 60% 7d) + GPT Image 429 (unavailable=true, quota_exceeded):
	//    - must NOT dust-clamp 5h to 0% in availability, overview, OR sanitized DTO
	//    - must stay routable-healthy and keep currentAccountSelection + 2m cadence
	img429Acc := quotamonitor.AccountQuota{
		AccountKey:    "acc-img-429",
		AuthIndex:     "1",
		Provider:      "codex",
		Account:       "user@example.com",
		Status:        quotamonitor.StatusKnown,
		Source:        "active",
		ActiveLimit:   "imagegen_premium",
		LastSuccessAt: &t0,
		ObservedAt:    &t0,
		LastUsedAt:    &usedAt,
		Operational: &quotamonitor.OperationalStatus{
			Status:        "unavailable",
			Unavailable:   &unavail,
			StatusMessage: `{"error":{"type":"usage_limit_reached","message":"rate limit reached"}}`,
		},
		Windows: []quotamonitor.QuotaWindow{
			{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem4, ResetAt: &fiveReset},
			{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
			{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0, LimitReached: &reached, ResetAt: &imgReset},
		},
	}

	if !isAccountRoutableHealthy(img429Acc) {
		t.Fatalf("healthy Codex account with GPT Image 429 must remain routable-healthy")
	}
	sel := currentAccountSelection([]quotamonitor.AccountQuota{img429Acc})
	if sel["codex"].accountKey != "acc-img-429" {
		t.Fatalf("currentAccountSelection dropped Codex account on GPT Image 429: %+v", sel)
	}
	avail := availability.Compute([]quotamonitor.AccountQuota{img429Acc})
	if len(avail) != 1 || avail[0].ShortRemainingPercent == nil || *avail[0].ShortRemainingPercent != 4 || avail[0].RemainingPercent != 4 {
		t.Fatalf("GPT Image 429 dust-clamped healthy 4%% 5h window in availability: %+v", avail)
	}
	ov := overview.Build([]quotamonitor.AccountQuota{img429Acc}, false)[1]
	if ov.RemainingPercent == nil || *ov.RemainingPercent != 4 {
		t.Fatalf("GPT Image 429 dust-clamped healthy 4%% 5h window in overview: %+v", ov)
	}
	dto := sanitizeAccountsWithSelection([]quotamonitor.AccountQuota{img429Acc}, sel)
	for _, w := range dto[0].Windows {
		if w.Name == "primary" && w.LimitReached != nil && *w.LimitReached {
			t.Fatalf("GPT Image 429 set LimitReached=true on healthy 4%% 5h window in DTO: %+v", w)
		}
	}

	// 2. Real 401/403 invalid_grant on an account that also happens to have a past exhausted
	//    imagegen-primary MUST be treated as unusable (0%), never masked by imagegen.
	authFailAcc := img429Acc
	authFailAcc.AccountKey = "acc-auth-fail"
	authFailAcc.ActiveLimit = ""
	authFailAcc.Operational = &quotamonitor.OperationalStatus{
		Status:        "unavailable",
		Unavailable:   &unavail,
		StatusMessage: `{"error":"invalid_grant","status":401}`,
	}
	availAuth := availability.Compute([]quotamonitor.AccountQuota{authFailAcc})
	if len(availAuth) != 1 || availAuth[0].RemainingPercent != 0 {
		t.Fatalf("401 invalid_grant was masked by past exhausted imagegen window: %+v", availAuth)
	}
	if isAccountRoutableHealthy(authFailAcc) {
		t.Fatalf("401 invalid_grant account must not be routable-healthy")
	}

	// 3. Real account-wide 5h 429 (ActiveLimit="codex", 4% dust, unrelated imagegen 0% with different reset)
	//    MUST still dust-clamp 5h to 0%.
	real5h429 := img429Acc
	real5h429.AccountKey = "acc-real-5h"
	real5h429.ActiveLimit = "codex"
	real5h429.Operational = &quotamonitor.OperationalStatus{
		Status:         "unavailable",
		Unavailable:    &unavail,
		StatusMessage:  `{"error":{"type":"usage_limit_reached"}}`,
		NextRetryAfter: &fiveReset,
	}
	availReal := availability.Compute([]quotamonitor.AccountQuota{real5h429})
	if len(availReal) != 1 || availReal[0].ShortRemainingPercent == nil || *availReal[0].ShortRemainingPercent != 0 {
		t.Fatalf("real 5h account 429 failed to dust-clamp 4%% window: %+v", availReal)
	}

	// 4. Host status="error" with verified 429 quota_exhausted + imagegen_premium 0%
	//    must still be recognized as scoped-only (keeping 4% 5h and currentAccountSelection),
	//    while non-quota status="error" ("500 internal server error") stays unusable 0%.
	img429ErrStatus := img429Acc
	img429ErrStatus.AccountKey = "acc-img-err-status"
	img429ErrStatus.Operational = &quotamonitor.OperationalStatus{
		Status:        "error",
		Unavailable:   &unavail,
		StatusMessage: `{"error":{"code":429,"type":"usage_limit_reached"}}`,
	}
	if !isAccountRoutableHealthy(img429ErrStatus) {
		t.Fatalf("status=error with verified 429 imagegen_premium must remain routable-healthy")
	}
	if got := availability.Compute([]quotamonitor.AccountQuota{img429ErrStatus}); len(got) != 1 || got[0].RemainingPercent != 4 {
		t.Fatalf("status=error verified 429 imagegen_premium clamped 4%% 5h: %+v", got)
	}
	nonQuota500 := img429Acc
	nonQuota500.AccountKey = "acc-500"
	nonQuota500.Operational = &quotamonitor.OperationalStatus{
		Status:        "error",
		Unavailable:   &unavail,
		StatusMessage: "500 internal server error",
	}
	if isAccountRoutableHealthy(nonQuota500) {
		t.Fatalf("non-quota 500 error must not be routable-healthy")
	}
	if got := availability.Compute([]quotamonitor.AccountQuota{nonQuota500}); len(got) != 1 || got[0].RemainingPercent != 0 {
		t.Fatalf("non-quota 500 error must report 0%% unusable: %+v", got)
	}

	// 5. Scope mismatch (ActiveLimit=imagegen_premium with healthy imagegen + past exhausted code-review)
	//    and reset mismatch (imagegen ResetAt=+20h vs host NextRetryAfter=+3h) must NOT qualify as scoped-only.
	rem80 := 80.0
	scopeMismatch := img429Acc
	scopeMismatch.Windows = []quotamonitor.QuotaWindow{
		{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem80},
		{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
		{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem80},
		{Name: "code-review-primary", LimitName: "Code Review", WindowMinutes: &min10080, RemainingPercent: &rem0, LimitReached: &reached},
	}
	if quotamonitor.IsCodexScopedOperationalBlock(scopeMismatch) {
		t.Fatalf("healthy imagegen + unrelated exhausted code-review must not match imagegen_premium scope")
	}
	farImgReset := t0.Add(20 * time.Hour)
	longHostRetry := t0.Add(3 * time.Hour)
	resetMismatch := img429Acc
	resetMismatch.Operational = &quotamonitor.OperationalStatus{
		Status:         "unavailable",
		Unavailable:    &unavail,
		NextRetryAfter: &longHostRetry,
	}
	resetMismatch.Windows = []quotamonitor.QuotaWindow{
		{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem80},
		{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
		{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0, LimitReached: &reached, ResetAt: &farImgReset},
	}
	if quotamonitor.IsCodexScopedOperationalBlock(resetMismatch) {
		t.Fatalf("host NextRetryAfter=+3h disagreeing with imagegen ResetAt=+20h must not be treated as scoped-only")
	}

	// 6. Long host retry (+3h) with missing scoped ResetAt must NOT be exempted blindly.
	missingResetLong := resetMismatch
	missingResetLong.Windows = []quotamonitor.QuotaWindow{
		{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem80},
		{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
		{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0, LimitReached: &reached},
	}
	if quotamonitor.IsCodexScopedOperationalBlock(missingResetLong) {
		t.Fatalf("long operational block (+3h) with nil scoped ResetAt must not be treated as scoped-only")
	}

	// 7. Delayed passive image 429 (10:00 WHAM 4%/60%, 10:45 passive image=0% with ScopedObservedAt=10:45,
	//    host NextRetryAfter=10:55) uses ScopedObservedAt for short-backoff (10m <= 30m) and stays healthy 4%.
	tScoped := t0.Add(45 * time.Minute)
	retry1055 := t0.Add(55 * time.Minute)
	delayedImg429 := img429Acc
	delayedImg429.ScopedObservedAt = &tScoped
	delayedImg429.Operational = &quotamonitor.OperationalStatus{
		Status:         "unavailable",
		Unavailable:    &unavail,
		StatusMessage:  `{"error":{"type":"usage_limit_reached"}}`,
		NextRetryAfter: &retry1055,
	}
	if !quotamonitor.IsCodexScopedOperationalBlock(delayedImg429) {
		t.Fatalf("10m short backoff anchored at ScopedObservedAt=10:45 must qualify as scoped-only")
	}
	if got := availability.Compute([]quotamonitor.AccountQuota{delayedImg429}); len(got) != 1 || got[0].RemainingPercent != 4 {
		t.Fatalf("delayed passive image 429 collapsed 4%% 5h window: %+v", got)
	}
}

func TestActiveProbeAndFollowupAuthFilesPreserveCodexScoped429Isolation(t *testing.T) {
	origNow := now
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	tProbe := t0.Add(2 * time.Minute)
	now = func() time.Time { return tProbe }
	defer func() { now = origNow }()

	// Path A: 4% 5h dust + 60% 7d + imagegen 0% (no operational reset).
	// Path B: 80% 5h + 60% 7d + imagegen 0% + short host backoff NextRetryAfter = t0 + 10m.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status_code": 200,
			"body": "{\"rate_limit\":{\"primary_window\":{\"used_percent\":96,\"limit_window_seconds\":18000},\"secondary_window\":{\"used_percent\":40,\"limit_window_seconds\":604800}},\"additional_rate_limits\":[{\"limit_name\":\"imagegen_premium\",\"metered_feature\":\"image_gen\",\"rate_limit\":{\"allowed\":false,\"limit_reached\":true,\"primary_window\":{\"used_percent\":100,\"limit_window_seconds\":86400,\"reset_after_seconds\":43200}}}]}"
		}`))
	}))
	defer srv.Close()

	client := quotamonitor.NewClient(srv.URL, "secret-key")
	min300, min1440, min10080 := 300, 1440, 10080
	rem4, rem60, rem0 := 4.0, 60.0, 0.0
	unavail, reached := true, true
	shortBackoff := t0.Add(10 * time.Minute)
	imgReset := t0.Add(12 * time.Hour)

	initial := []quotamonitor.AccountQuota{{
		AccountKey:  "acc-probe-img429",
		AuthIndex:   "1",
		Provider:    "codex",
		Account:     "user@example.com",
		Status:      quotamonitor.StatusKnown,
		ActiveLimit: "imagegen_premium",
		ObservedAt:  &t0,
		Operational: &quotamonitor.OperationalStatus{
			Status:         "unavailable",
			Unavailable:    &unavail,
			StatusMessage:  `{"error":{"type":"usage_limit_reached"}}`,
			NextRetryAfter: &shortBackoff,
		},
		Windows: []quotamonitor.QuotaWindow{
			{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem4},
			{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
			{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0, LimitReached: &reached, ResetAt: &imgReset},
		},
	}}

	probed := probeActivePerAccount(client, cloneAccounts(initial), initial, nil, true)
	if probed[0].ActiveLimit != "imagegen_premium" {
		t.Fatalf("active probe cleared ActiveLimit while imagegen-primary remained exhausted: %q", probed[0].ActiveLimit)
	}
	if avail := availability.Compute(probed); len(avail) != 1 || avail[0].RemainingPercent != 4 {
		t.Fatalf("after active probe, 4%% 5h window collapsed: %+v", avail)
	}

	// Next snapshot read (10s later) re-reads auth-files with ObservedAt=t0 <= LastSuccessAt
	// and future NextRetryAfter=t0+10m (Path B: retainActive=true, host still unavailable=true).
	now = func() time.Time { return tProbe.Add(10 * time.Second) }
	nextAuth := cloneAccounts(initial)
	merged := applyLastGoodWindows(nextAuth, probed)
	if merged[0].ActiveLimit != "imagegen_premium" {
		t.Fatalf("retainActive lost scoped ActiveLimit: %q", merged[0].ActiveLimit)
	}
	if avail := availability.Compute(merged); len(avail) != 1 || avail[0].RemainingPercent != 4 {
		t.Fatalf("after follow-up auth-files poll, 4%% 5h collapsed to 0%%: %+v", avail)
	}
	if !isAccountRoutableHealthy(merged[0]) {
		t.Fatalf("after follow-up auth-files poll, healthy Codex account lost routability")
	}
}

func TestFirstObservationPassiveCodexInitializesScopedTimestampEvictsExpiredAndCaps(t *testing.T) {
	origNow := now
	t2 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	t1 := t2.Add(-5 * time.Minute)
	now = func() time.Time { return t2 }
	defer func() { now = origNow }()

	min1440 := 1440
	rem65, rem0 := 65.0, 0.0
	futureReset := t2.Add(12 * time.Hour)
	pastReset := t2.Add(-2 * time.Hour)

	// 1. Initial passive-only T2 observation (image=65%) + expired scoped row + >32 scoped rows.
	firstWins := []quotamonitor.QuotaWindow{
		{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem65, ResetAt: &futureReset},
		{Name: "code-review-primary", LimitName: "Code Review", WindowMinutes: &min1440, RemainingPercent: &rem0, ResetAt: &pastReset},
	}
	for i := 0; i < 40; i++ {
		firstWins = append(firstWins, quotamonitor.QuotaWindow{
			Name:             fmt.Sprintf("feat-%02d-primary", i),
			RemainingPercent: &rem65,
		})
	}
	first := applyLastGoodWindows([]quotamonitor.AccountQuota{{
		AccountKey:  "acc-first-passive",
		Provider:    "codex",
		Status:      quotamonitor.StatusKnown,
		ActiveLimit: "imagegen_premium",
		ObservedAt:  &t2,
		Windows:     firstWins,
	}}, nil)

	if len(first[0].Windows) > maxCodexScopedWindows {
		t.Fatalf("first observation bypassed scoped cap: got %d > %d", len(first[0].Windows), maxCodexScopedWindows)
	}
	for _, w := range first[0].Windows {
		if w.Name == "code-review-primary" {
			t.Fatalf("first observation failed to evict already-expired scoped row: %+v", first[0].Windows)
		}
	}
	if first[0].ScopedObservedAt == nil || !first[0].ScopedObservedAt.Equal(t2) {
		t.Fatalf("first observation did not initialize ScopedObservedAt to t2: %v", first[0].ScopedObservedAt)
	}

	// 2. Subsequent older T1 passive observation (image=0%) must NOT roll T2's 65% back to 0%.
	olderT1 := []quotamonitor.AccountQuota{{
		AccountKey:  "acc-first-passive",
		Provider:    "codex",
		Status:      quotamonitor.StatusKnown,
		ActiveLimit: "imagegen_premium",
		ObservedAt:  &t1,
		Windows:     []quotamonitor.QuotaWindow{{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0, ResetAt: &futureReset}},
	}}
	afterOlder := applyLastGoodWindows(olderT1, first)
	for _, w := range afterOlder[0].Windows {
		if w.Name == "imagegen-primary" && (w.RemainingPercent == nil || *w.RemainingPercent != 65) {
			t.Fatalf("older T1 passive rolled back initial T2 passive imagegen=65: %+v", afterOlder[0].Windows)
		}
	}
}

func TestBarePassiveNonStandard60mUpdatesAndFirstObs1440mDropped(t *testing.T) {
	origNow := now
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Minute)
	now = func() time.Time { return t1 }
	defer func() { now = origNow }()

	min60, min1440 := 60, 1440
	rem50, rem10, rem90 := 50.0, 10.0, 90.0

	// 1. Two passive observations of a 60m-only account must update 50% -> 10%.
	obs1 := []quotamonitor.AccountQuota{{
		AccountKey: "acc-60m",
		Provider:   "codex",
		Status:     quotamonitor.StatusKnown,
		ObservedAt: &t0,
		Windows:    []quotamonitor.QuotaWindow{{Name: "primary", WindowMinutes: &min60, RemainingPercent: &rem50}},
	}}
	obs2 := []quotamonitor.AccountQuota{{
		AccountKey: "acc-60m",
		Provider:   "codex",
		Status:     quotamonitor.StatusKnown,
		ObservedAt: &t1,
		Windows:    []quotamonitor.QuotaWindow{{Name: "primary", WindowMinutes: &min60, RemainingPercent: &rem10}},
	}}
	merged60 := applyLastGoodWindows(obs2, obs1)
	if len(merged60[0].Windows) != 1 || merged60[0].Windows[0].RemainingPercent == nil || *merged60[0].Windows[0].RemainingPercent != 10 {
		t.Fatalf("60m-only account froze instead of updating 50%% -> 10%%: %+v", merged60[0].Windows)
	}

	// 2. First observation of bare primary(1440m) with no previous must be stripped cleanly.
	first1440 := []quotamonitor.AccountQuota{{
		AccountKey: "acc-new-1440",
		Provider:   "codex",
		Status:     quotamonitor.StatusKnown,
		ObservedAt: &t1,
		Windows:    []quotamonitor.QuotaWindow{{Name: "primary", WindowMinutes: &min1440, RemainingPercent: &rem90}},
	}}
	afterFirst := applyLastGoodWindows(first1440, nil)
	if len(afterFirst[0].Windows) != 0 || afterFirst[0].Status != quotamonitor.StatusUnknown {
		t.Fatalf("first observation bare 1440m was not stripped: %+v", afterFirst[0])
	}

	// 3. Expired passive imagegen (observed 26h ago, reset 2h before now(), no new observation)
	//    must be evicted using now() even when probes keep failing.
	obsOld := t1.Add(-26 * time.Hour)
	resetOld := t1.Add(-2 * time.Hour)
	rem0 := 0.0
	min300 := 300
	prevExpired := []quotamonitor.AccountQuota{{
		AccountKey: "acc-exp",
		Provider:   "codex",
		Status:     quotamonitor.StatusStale,
		Stale:      true,
		ObservedAt: &obsOld,
		Windows: []quotamonitor.QuotaWindow{
			{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem50},
			{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0, ResetAt: &resetOld},
		},
	}}
	nextEmpty := []quotamonitor.AccountQuota{{
		AccountKey: "acc-exp",
		Provider:   "codex",
		Status:     quotamonitor.StatusUnknown,
	}}
	afterExp := applyLastGoodWindows(nextEmpty, prevExpired)
	for _, w := range afterExp[0].Windows {
		if w.Name == "imagegen-primary" {
			t.Fatalf("expired passive imagegen row was not evicted by now(): %+v", afterExp[0].Windows)
		}
	}

	// 4. Long colliding WHAM additional_rate_limits slugs both survive mergeCodexWindows.
	longFeat := strings.Repeat("a", 40)
	body := fmt.Sprintf(`{
		"rate_limit": { "primary_window": { "used_percent": 10, "limit_window_seconds": 18000 } },
		"additional_rate_limits": [
			{ "limit_name": "Long A1", "metered_feature": %q, "rate_limit": { "primary_window": { "used_percent": 20, "limit_window_seconds": 86400 } } },
			{ "limit_name": "Long A2", "metered_feature": %q, "rate_limit": { "primary_window": { "used_percent": 30, "limit_window_seconds": 86400 } } }
		]
	}`, longFeat, longFeat)
	parsedLong, err := quotamonitor.ParseCodexQuota([]byte(body))
	if err != nil {
		t.Fatalf("ParseCodexQuota failed: %v", err)
	}
	mergedLong := mergeCodexWindows(nil, parsedLong)
	if len(mergedLong) != 3 {
		t.Fatalf("long colliding WHAM slugs collapsed during mergeCodexWindows: got %d windows: %+v", len(mergedLong), mergedLong)
	}
}

func TestMetadataOnlyCodexSlotDoesNotMaskPriorErrorOrClassifyHealthy(t *testing.T) {
	t1 := time.Date(2026, 12, 2, 10, 5, 0, 0, time.UTC)
	min10080, min1440 := 10080, 1440
	rem90 := 90.0

	metaOnly := quotamonitor.AccountQuota{
		AccountKey: "acc-meta",
		Provider:   "codex",
		Status:     quotamonitor.StatusKnown,
		ObservedAt: &t1,
		Windows: []quotamonitor.QuotaWindow{
			{Name: "secondary", WindowMinutes: &min10080}, // no UsedPercent / RemainingPercent
			{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem90},
		},
	}
	if tier := classifyAccountTier(metaOnly, false); tier != tierUnknown {
		t.Fatalf("metadata-only secondary + imagegen classified as %v, want tierUnknown", tier)
	}
	prevErr := []quotamonitor.AccountQuota{{
		AccountKey: "acc-meta",
		Provider:   "codex",
		Status:     quotamonitor.StatusError,
		Error:      "quota lookup failed",
		ErrorKind:  "active",
		Source:     "active",
	}}
	merged := applyLastGoodWindows([]quotamonitor.AccountQuota{metaOnly}, prevErr)
	if merged[0].Status != quotamonitor.StatusError || merged[0].ErrorKind != "active" {
		t.Fatalf("metadata-only secondary cleared prior active error: %+v", merged[0])
	}
}

func TestCodexFeatureOnlyPassiveDoesNotMaskErrorOrClassifyHealthy(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	min1440 := 1440
	rem90 := 90.0

	featureOnly := quotamonitor.AccountQuota{
		AccountKey: "acc-1",
		Provider:   "codex",
		Status:     quotamonitor.StatusKnown,
		ObservedAt: &t1,
		Windows:    []quotamonitor.QuotaWindow{{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem90}},
	}
	if tier := classifyAccountTier(featureOnly, false); tier != tierUnknown {
		t.Fatalf("feature-only Codex account tier = %v, want tierUnknown", tier)
	}

	prevErr := []quotamonitor.AccountQuota{{
		AccountKey: "acc-1",
		Provider:   "codex",
		Status:     quotamonitor.StatusError,
		Error:      "quota lookup failed",
		ErrorKind:  "active",
		Source:     "active",
	}}
	merged := applyLastGoodWindows([]quotamonitor.AccountQuota{featureOnly}, prevErr)
	if merged[0].Status != quotamonitor.StatusError || merged[0].ErrorKind != "active" {
		t.Fatalf("feature-only passive header masked prior Codex error: %+v", merged[0])
	}
}

func TestDashboardCodexGPTImageScopedWindowNodeContract(t *testing.T) {
	nodeScript := `
const vm = require('vm');
const html = process.argv[1];
const script = html.match(/<script>([\s\S]*?)<\/script>/)[1];
const ctx = {
  console, Math, Number, Array, Object, String, isNaN, isFinite, Date,
  document: {
    addEventListener() {},
    getElementById() { return { value: '0' }; },
    createElement() { return { set textContent(v){this.v=String(v).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;');}, get innerHTML(){return this.v||'';} }; }
  },
  localStorage: { getItem() { return '0'; }, setItem() {} },
  setInterval() { return 0; }, clearInterval() {}
};
vm.createContext(ctx);
vm.runInContext(script, ctx);
function assert(ok, msg) { if (!ok) throw new Error('FAIL: ' + msg); }

const acc = {
  provider: 'codex',
  status: 'known',
  operational: { status: 'active' },
  windows: [
    { name: 'imagegen-primary', limit_name: 'GPT Image', window_minutes: 1440, remaining_percent: 0, limit_reached: true, reset_after_seconds: 3600 },
    { name: 'imagegen-2-primary', limit_name: 'GPT Image', window_minutes: 1440, remaining_percent: 90, reset_after_seconds: 3600 },
    { name: 'bengalfox-primary', limit_name: 'GPT-5.3-Codex-Spark', window_minutes: 300, remaining_percent: 95, reset_after_seconds: 7200 },
    { name: 'code-review-primary', limit_name: 'Code Review', window_minutes: 10080, remaining_percent: 100, reset_after_seconds: 86400 },
    { name: 'primary', window_minutes: 300, remaining_percent: 80, reset_after_seconds: 7200 },
    { name: 'secondary', window_minutes: 10080, remaining_percent: 60, reset_after_seconds: 86400 }
  ]
};

// 1. Both availability AND canonical status stay active when only GPT Image is exhausted.
assert(ctx.getAvailabilityState(acc).key === 'active', 'exhausted imagegen must keep codex availability active');
assert(ctx.getCanonicalStatus(acc).key === 'active', 'exhausted imagegen must keep codex canonical status active, got ' + ctx.getCanonicalStatus(acc).key);
assert(ctx.renderQuotaLock(acc, ctx.getAvailabilityState(acc)) === '', 'no lock screen when only imagegen is exhausted');

// 2. All scoped limits (2x imagegen, Spark, Code Review) render cleanly in limits with ZERO grp.unknown.
const groups = ctx.groupQuotaWindows(acc.windows, 'codex');
assert(groups.length === 1 && groups[0].key === 'limits', 'all windows belong in limits group: ' + JSON.stringify(groups));
const htmlOut = ctx.renderQuotaGroups(acc.windows, 'codex', { key: 'active' }, acc);
assert(htmlOut.includes('GPT Image · 일간 제한'), 'Korean GPT Image daily label missing');
assert(htmlOut.includes('GPT-5.3-Codex-Spark · 5시간 제한'), 'Spark label missing: ' + htmlOut);
assert(htmlOut.includes('Code Review · 주간 제한'), 'Code Review label missing: ' + htmlOut);
assert(!htmlOut.includes('미확인'), 'must not render unknown group: ' + htmlOut);

// 3. Unprobed feature-only account with operational error keeps canonical status = error.
const featureErr = {
  provider: 'codex',
  status: 'known',
  operational: { status: 'error' },
  windows: [{ name: 'imagegen-primary', limit_name: 'GPT Image', window_minutes: 1440, remaining_percent: 80 }]
};
assert(ctx.getCanonicalStatus(featureErr).key === 'error', 'feature-only account must not mask operational error, got ' + ctx.getCanonicalStatus(featureErr).key);

// 4. Legacy unnamed weekly exhausted window preserves unavailable + lock + limits grouping.
const unnamedWeekly = {
  provider: 'codex',
  status: 'known',
  operational: { status: 'active' },
  windows: [{ name: '', window_minutes: 10080, remaining_percent: 0, reset_after_seconds: 3600 }]
};
const unnamedAvail = ctx.getAvailabilityState(unnamedWeekly);
assert(unnamedAvail.key === 'unavailable', 'unnamed 10080m 0% must be unavailable, got ' + unnamedAvail.key);
assert(ctx.renderQuotaLock(unnamedWeekly, unnamedAvail) !== '', 'unnamed 10080m 0% must render lock');
const unnamedGroups = ctx.groupQuotaWindows(unnamedWeekly.windows, 'codex');
assert(unnamedGroups.length === 1 && unnamedGroups[0].key === 'limits' && unnamedGroups[0].windows[0].kind === 'secondary', 'unnamed 10080m must group into limits/secondary');

// 5. Scoped imagegen label XSS escaping check.
const xssAcc = {
  provider: 'codex',
  status: 'known',
  windows: [{ name: 'custom-primary', limit_name: '<img src=x onerror=alert(1)>', window_minutes: 1440, remaining_percent: 50 }]
};
const xssHtml = ctx.renderQuotaGroups(xssAcc.windows, 'codex', { key: 'active' }, xssAcc);
assert(!xssHtml.includes('<img src=x'), 'raw HTML leaked into label: ' + xssHtml);
assert(xssHtml.includes('&lt;img src=x'), 'escaped label missing');

// 6. Locked Codex account keeps scoped GPT Image row renderable below lock panel.
const lockedCodex = {
  provider: 'codex',
  status: 'known',
  operational: { status: 'active' },
  windows: [
    { name: 'primary', window_minutes: 300, remaining_percent: 0, limit_reached: true, reset_after_seconds: 1800 },
    { name: 'secondary', window_minutes: 10080, remaining_percent: 50, reset_after_seconds: 86400 },
    { name: 'imagegen-primary', limit_name: 'GPT Image', window_minutes: 1440, remaining_percent: 80, reset_after_seconds: 43200 }
  ]
};
const lockedAvail = ctx.getAvailabilityState(lockedCodex);
assert(lockedAvail.key === 'limited', 'locked 5h must be limited');
assert(ctx.renderQuotaLock(lockedCodex, lockedAvail) !== '', 'locked 5h must render lock panel');
const scopedBelowLock = lockedCodex.windows.filter(w => !ctx.isCodexAccountWindow(w));
assert(scopedBelowLock.length === 1 && scopedBelowLock[0].name === 'imagegen-primary', 'scoped GPT Image window retained under lock');
const lockedScopedHtml = ctx.renderQuotaGroups(scopedBelowLock, 'codex', ctx.getCanonicalStatus(lockedCodex));
assert(lockedScopedHtml.includes('GPT Image · 일간 제한') && lockedScopedHtml.includes('80%'), 'GPT Image row missing under lock: ' + lockedScopedHtml);

// 7. Snapshot reset-acceleration loop ignores exhausted GPT Image reset.
const pollWithImgReset = ctx.computeAdaptivePollMs(null, [{
  provider: 'codex',
  status: 'known',
  operational: { status: 'active' },
  windows: [
    { name: 'primary', window_minutes: 300, remaining_percent: 80 },
    { name: 'imagegen-primary', limit_name: 'GPT Image', window_minutes: 1440, remaining_percent: 0, limit_reached: true, reset_at: new Date(Date.now() + 10000).toISOString() }
  ]
}]);
assert(pollWithImgReset >= 60000, 'exhausted GPT Image reset must not accelerate polling, got ' + pollWithImgReset);

// 8. Top-level active 60m Codex account stays canonical=active and availability=active (matching main).
const acc60m = {
  provider: 'codex',
  source: 'active',
  status: 'known',
  operational: { status: 'active' },
  windows: [{ name: 'primary', window_minutes: 60, remaining_percent: 80 }]
};
assert(ctx.getCanonicalStatus(acc60m).key === 'active', '60m top-level Codex canonical status must be active, got ' + ctx.getCanonicalStatus(acc60m).key);
assert(ctx.getAvailabilityState(acc60m).key === 'active', '60m top-level Codex availability must be active, got ' + ctx.getAvailabilityState(acc60m).key);

console.log('OK_CODEX_GPT_IMAGE_DASHBOARD');
`
	cmd := nodeDashboardCmd(t, "node", nodeScript)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "OK_CODEX_GPT_IMAGE_DASHBOARD") {
		t.Fatalf("codex GPT Image dashboard contract failed: %v\n%s", err, out)
	}
}

func TestSanitizedDTOCodexScoped429ToDashboardJSContract(t *testing.T) {
	origNow := now
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	now = func() time.Time { return t0 }
	defer func() { now = origNow }()

	min300, min1440, min10080 := 300, 1440, 10080
	rem80, rem60, rem4, rem0 := 80.0, 60.0, 4.0, 0.0
	unavail, reached := true, true
	imgReset := t0.Add(12 * time.Hour)
	fiveReset := t0.Add(3 * time.Hour)

	// 1. Stale Codex account (WHAM rate_limit:null preserved 80%/60% stale) + GPT Image 429 host unavailable=true.
	staleScoped := quotamonitor.AccountQuota{
		AccountKey:    "acc-stale-img429",
		Provider:      "codex",
		Status:        quotamonitor.StatusStale,
		Stale:         true,
		ActiveLimit:   "imagegen_premium",
		LastSuccessAt: &t0,
		ObservedAt:    &t0,
		Operational: &quotamonitor.OperationalStatus{
			Status:         "unavailable",
			Unavailable:    &unavail,
			StatusMessage:  `{"error":{"type":"usage_limit_reached"}}`,
			NextRetryAfter: &imgReset,
		},
		Windows: []quotamonitor.QuotaWindow{
			{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem80, ResetAt: &fiveReset},
			{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
			{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0, LimitReached: &reached, ResetAt: &imgReset},
		},
	}

	// 2. Uncached Codex account whose first observation is GPT Image 429 (no 5h/7d windows yet).
	uncachedScoped := quotamonitor.AccountQuota{
		AccountKey:  "acc-uncached-img429",
		Provider:    "codex",
		Status:      quotamonitor.StatusKnown,
		ActiveLimit: "imagegen_premium",
		ObservedAt:  &t0,
		Operational: &quotamonitor.OperationalStatus{
			Status:         "unavailable",
			Unavailable:    &unavail,
			StatusMessage:  `{"error":{"type":"usage_limit_reached"}}`,
			NextRetryAfter: &imgReset,
		},
		Windows: []quotamonitor.QuotaWindow{
			{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0, LimitReached: &reached, ResetAt: &imgReset},
		},
	}

	// 3. Genuine account-wide 429 (ActiveLimit="codex", 4% 5h dust, host unavailable=true).
	genuineAccount429 := quotamonitor.AccountQuota{
		AccountKey:    "acc-real-429",
		Provider:      "codex",
		Status:        quotamonitor.StatusKnown,
		ActiveLimit:   "codex",
		LastSuccessAt: &t0,
		ObservedAt:    &t0,
		Operational: &quotamonitor.OperationalStatus{
			Status:         "unavailable",
			Unavailable:    &unavail,
			StatusMessage:  `{"error":{"type":"usage_limit_reached"}}`,
			NextRetryAfter: &fiveReset,
		},
		Windows: []quotamonitor.QuotaWindow{
			{Name: "primary", WindowMinutes: &min300, RemainingPercent: &rem4, ResetAt: &fiveReset},
			{Name: "secondary", WindowMinutes: &min10080, RemainingPercent: &rem60},
		},
	}

	// 4. Genuine 401 auth error alongside past exhausted imagegen-primary must keep unavailable=true/error.
	genuineAuthErr := quotamonitor.AccountQuota{
		AccountKey:  "acc-auth-err",
		Provider:    "codex",
		Status:      quotamonitor.StatusUnknown,
		ActiveLimit: "imagegen_premium",
		ObservedAt:  &t0,
		Operational: &quotamonitor.OperationalStatus{
			Status:        "error",
			Unavailable:   &unavail,
			StatusMessage: `{"error":"invalid_grant","status":401}`,
		},
		Windows: []quotamonitor.QuotaWindow{
			{Name: "imagegen-primary", LimitName: "GPT Image", WindowMinutes: &min1440, RemainingPercent: &rem0, LimitReached: &reached, ResetAt: &imgReset},
		},
	}

	dtos := sanitizeAccounts([]quotamonitor.AccountQuota{staleScoped, uncachedScoped, genuineAccount429, genuineAuthErr})
	dtoJSON, err := json.Marshal(dtos)
	if err != nil {
		t.Fatalf("marshal sanitized DTOs: %v", err)
	}

	nodeScript := fmt.Sprintf(`
const vm = require('vm');
const html = process.argv[1];
const script = html.match(/<script>([\s\S]*?)<\/script>/)[1];
const ctx = {
  console, Math, Number, Array, Object, String, isNaN, isFinite, Date,
  document: {
    addEventListener() {},
    getElementById() { return { value: '0' }; },
    createElement() { return { set textContent(v){this.v=String(v)}, get innerHTML(){return this.v||''} }; }
  },
  localStorage: { getItem() { return '0'; }, setItem() {} },
  setInterval() { return 0; }, clearInterval() {}
};
vm.createContext(ctx);
vm.runInContext(script, ctx);
function assert(ok, msg) { if (!ok) throw new Error('FAIL: ' + msg); }

const dtos = %s;
const [staleScoped, uncachedScoped, genuine429, genuineAuth] = dtos;

// 1. Stale feature-only WHAM + image 429 -> canonical=stale, availability=stale (not limited/active).
assert(ctx.getCanonicalStatus(staleScoped).key === 'stale', 'staleScoped canonical = ' + ctx.getCanonicalStatus(staleScoped).key);
assert(ctx.getAvailabilityState(staleScoped).key === 'stale', 'staleScoped availability = ' + ctx.getAvailabilityState(staleScoped).key);

// 2. Uncached image 429 -> canonical=pending, availability=pending (not limited/unavailable).
assert(ctx.getCanonicalStatus(uncachedScoped).key === 'pending', 'uncachedScoped canonical = ' + ctx.getCanonicalStatus(uncachedScoped).key);
assert(ctx.getAvailabilityState(uncachedScoped).key === 'pending', 'uncachedScoped availability = ' + ctx.getAvailabilityState(uncachedScoped).key);

// 3. Genuine account-wide 429 remains limited/limited with LimitReached=true.
assert(genuine429.windows[0].limit_reached === true, 'genuine429 primary must stay dust-clamped');
assert(ctx.getCanonicalStatus(genuine429).key === 'limited', 'genuine429 canonical = ' + ctx.getCanonicalStatus(genuine429).key);
assert(ctx.getAvailabilityState(genuine429).key === 'limited', 'genuine429 availability = ' + ctx.getAvailabilityState(genuine429).key);

// 4. Genuine 401 auth error keeps unavailable=true / status=error -> error/unavailable.
assert(genuineAuth.operational.unavailable === true && genuineAuth.operational.status === 'error', 'genuineAuth operational modified: ' + JSON.stringify(genuineAuth.operational));
assert(ctx.getCanonicalStatus(genuineAuth).key === 'error', 'genuineAuth canonical = ' + ctx.getCanonicalStatus(genuineAuth).key);
assert(ctx.getAvailabilityState(genuineAuth).key === 'unavailable', 'genuineAuth availability = ' + ctx.getAvailabilityState(genuineAuth).key);

console.log('OK_DTO_SCOPED_429_JS');
`, string(dtoJSON))
	cmd := nodeDashboardCmd(t, "node", nodeScript)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "OK_DTO_SCOPED_429_JS") {
		t.Fatalf("sanitized DTO -> JS contract failed: %v\n%s", err, out)
	}
}
