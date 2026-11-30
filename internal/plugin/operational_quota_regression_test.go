package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"quota-monitor/internal/availability"
	quotamonitor "quota-monitor/internal/quota"
)

func TestAntigravitySubPercentResidual429StaysUnavailableAndCountsInAvailability(t *testing.T) {
	reset(t)
	origNow := now
	fixedNow := time.Date(2026, 11, 30, 3, 41, 31, 0, time.UTC)
	now = func() time.Time { return fixedNow }
	t.Cleanup(func() { now = origNow })

	weeklyReset := time.Date(2026, 12, 3, 7, 4, 47, 0, time.UTC)
	shortReset := time.Date(2026, 11, 30, 7, 0, 28, 0, time.UTC)
	claudeReset := time.Date(2026, 12, 7, 3, 41, 30, 0, time.UTC)
	statusMsg := `{"error":{"code":429,"message":"Individual quota reached.","status":"RESOURCE_EXHAUSTED","details":[{"reason":"QUOTA_EXHAUSTED","metadata":{"model":"gemini-4-hydrogen-xhigh","quotaResetTimeStamp":"2026-12-03T07:04:47Z"}}]}}`

	body := map[string]any{
		"groups": []map[string]any{
			{
				"displayName": "Gemini Models",
				"buckets": []map[string]any{
					{"displayName": "Weekly Limit Remaining", "remainingFraction": 0.005375, "resetTime": weeklyReset.Format(time.RFC3339)},
					{"displayName": "Five Hour Limit Remaining", "remainingFraction": 0.978072, "resetTime": shortReset.Format(time.RFC3339)},
				},
			},
			{
				"displayName": "Claude and GPT models",
				"buckets": []map[string]any{
					{"displayName": "Weekly Limit Remaining", "remainingFraction": 1.0, "resetTime": claudeReset.Format(time.RFC3339)},
					{"displayName": "Five Hour Limit Remaining", "remainingFraction": 1.0, "resetTime": shortReset.Format(time.RFC3339)},
				},
			},
		},
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(quotamonitor.APICallResponse{StatusCode: 200, Body: string(rawBody)})
	}))
	defer srv.Close()

	yes := true
	accounts := []quotamonitor.AccountQuota{{
		AccountKey: "ag-dust",
		AuthIndex:  "1",
		Provider:   "antigravity",
		PlanType:   "pro",
		ModelTier:  "lite",
		Operational: &quotamonitor.OperationalStatus{
			Status:         "error",
			StatusMessage:  statusMsg,
			Unavailable:    &yes,
			NextRetryAfter: &weeklyReset,
		},
	}}

	out, _, _ := probeAccounts(context.Background(), quotamonitor.NewClient(srv.URL, "k"), accounts, nil, nil, true)
	if len(out) != 1 || out[0].Operational == nil || out[0].Operational.Unavailable == nil || !*out[0].Operational.Unavailable {
		t.Fatalf("active future 429 on sub-percent Gemini weekly must not falsely clear Operational.Unavailable: %+v", out)
	}
	if out[0].Operational.Status != "error" || out[0].Operational.NextRetryAfter == nil {
		t.Fatalf("expected Operational.Status=error and NextRetryAfter retained, got %+v", out[0].Operational)
	}

	entries := availability.Compute(out)
	var gem, claude *availability.Entry
	for i := range entries {
		switch entries[i].Key {
		case "antigravity_gemini":
			gem = &entries[i]
		case "antigravity_claude":
			claude = &entries[i]
		}
	}
	if gem == nil || gem.Accounts != 1 || gem.RemainingPercent != 0 || gem.ShortRemainingPercent == nil || *gem.ShortRemainingPercent != 0 {
		t.Fatalf("expected antigravity_gemini counted at 0%% (5h+weekly), got %+v", entries)
	}
	if claude == nil || claude.Accounts != 1 || claude.RemainingPercent != 100 {
		t.Fatalf("expected antigravity_claude counted at 100%%, got %+v", entries)
	}
}

func TestAntigravityPostResetRecoveryPersistsAcrossPassiveRefresh(t *testing.T) {
	reset(t)
	origNow := now
	afterReset := time.Date(2026, 12, 3, 7, 10, 0, 0, time.UTC)
	now = func() time.Time { return afterReset }
	t.Cleanup(func() { now = origNow })

	oldReset := time.Date(2026, 12, 3, 7, 4, 47, 0, time.UTC)
	newWeeklyReset := time.Date(2026, 12, 10, 7, 4, 47, 0, time.UTC)
	oldRefresh := time.Date(2026, 11, 30, 3, 23, 38, 0, time.UTC)
	statusMsg := `{"error":{"code":429,"message":"Individual quota reached.","status":"RESOURCE_EXHAUSTED","details":[{"reason":"QUOTA_EXHAUSTED","metadata":{"model":"gemini-4-hydrogen-xhigh","quotaResetTimeStamp":"2026-12-03T07:04:47Z"}}]}}`

	body := map[string]any{
		"groups": []map[string]any{
			{
				"displayName": "Gemini Models",
				"buckets": []map[string]any{
					{"displayName": "Weekly Limit Remaining", "remainingFraction": 1.0, "resetTime": newWeeklyReset.Format(time.RFC3339)},
					{"displayName": "Five Hour Limit Remaining", "remainingFraction": 1.0, "resetTime": afterReset.Add(5 * time.Hour).Format(time.RFC3339)},
				},
			},
		},
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(quotamonitor.APICallResponse{StatusCode: 200, Body: string(rawBody)})
	}))
	defer srv.Close()

	yes := true
	staleAuthEntry := quotamonitor.AccountQuota{
		AccountKey: "ag-recover",
		AuthIndex:  "1",
		Provider:   "antigravity",
		Operational: &quotamonitor.OperationalStatus{
			Status:         "error",
			StatusMessage:  statusMsg,
			Unavailable:    &yes,
			LastRefresh:    &oldRefresh,
			NextRetryAfter: &oldReset,
		},
	}

	probed, _, _ := probeAccounts(context.Background(), quotamonitor.NewClient(srv.URL, "k"), []quotamonitor.AccountQuota{staleAuthEntry}, nil, nil, true)
	if len(probed) != 1 || probed[0].Operational.Unavailable == nil || *probed[0].Operational.Unavailable || probed[0].Operational.Status != "active" {
		t.Fatalf("post-reset probe must clear stale 429 Operational.Unavailable: %+v", probed)
	}

	// Next passive collection still sees CLIProxyAPI's stale 429 status="error".
	merged := applyLastGoodWindows([]quotamonitor.AccountQuota{staleAuthEntry}, probed)
	if len(merged) != 1 || merged[0].Operational.Unavailable == nil || *merged[0].Operational.Unavailable || merged[0].Operational.Status != "active" {
		t.Fatalf("passive refresh must preserve post-reset recovery over stale 429 error: %+v", merged)
	}

	// A new 429 with a future reset deadline must NOT be hidden even when
	// CLIProxyAPI's OAuth LastRefresh timestamp has not advanced.
	futureReset := afterReset.Add(72 * time.Hour)
	new429Entry := staleAuthEntry
	new429Entry.Operational = &quotamonitor.OperationalStatus{
		Status:         "error",
		StatusMessage:  `{"error":{"code":429,"message":"Individual quota reached.","status":"RESOURCE_EXHAUSTED","details":[{"reason":"QUOTA_EXHAUSTED","metadata":{"model":"gemini-4-hydrogen-xhigh","quotaResetTimeStamp":"` + futureReset.Format(time.RFC3339) + `"}}]}}`,
		Unavailable:    &yes,
		LastRefresh:    &oldRefresh,
		NextRetryAfter: &futureReset,
	}
	mergedNew429 := applyLastGoodWindows([]quotamonitor.AccountQuota{new429Entry}, probed)
	if len(mergedNew429) != 1 || mergedNew429[0].Operational.Unavailable == nil || !*mergedNew429[0].Operational.Unavailable || mergedNew429[0].Operational.Status != "error" {
		t.Fatalf("passive refresh must not hide a new 429 with a future reset deadline: %+v", mergedNew429)
	}

	// A genuine non-quota auth error from CLIProxyAPI must NOT be overridden.
	authErrEntry := staleAuthEntry
	authErrEntry.Operational = &quotamonitor.OperationalStatus{
		Status:        "error",
		StatusMessage: `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"invalid credentials"}}`,
		Unavailable:   &yes,
		LastRefresh:   &oldRefresh,
	}
	mergedAuthErr := applyLastGoodWindows([]quotamonitor.AccountQuota{authErrEntry}, probed)
	if len(mergedAuthErr) != 1 || mergedAuthErr[0].Operational.Unavailable == nil || !*mergedAuthErr[0].Operational.Unavailable || mergedAuthErr[0].Operational.Status != "error" {
		t.Fatalf("passive refresh must not override non-quota auth error: %+v", mergedAuthErr)
	}
}

func TestAntigravityClaudeSubPercent429StillClampsAfterHealthyGeminiProbe(t *testing.T) {
	reset(t)
	origNow := now
	fixedNow := time.Date(2026, 11, 30, 3, 41, 31, 0, time.UTC)
	now = func() time.Time { return fixedNow }
	t.Cleanup(func() { now = origNow })

	gemReset := time.Date(2026, 12, 3, 7, 4, 47, 0, time.UTC)
	shortReset := time.Date(2026, 11, 30, 7, 0, 28, 0, time.UTC)
	claudeReset := time.Date(2026, 12, 7, 3, 41, 30, 0, time.UTC)
	claude429 := `{"error":{"code":429,"message":"Individual quota reached.","status":"RESOURCE_EXHAUSTED","details":[{"reason":"QUOTA_EXHAUSTED","metadata":{"model":"gemini-claude-opus-4.6","quotaResetTimeStamp":"2026-12-07T03:41:30Z"}}]}}`

	body := map[string]any{
		"groups": []map[string]any{
			{
				"displayName": "Gemini Models",
				"buckets": []map[string]any{
					{"displayName": "Weekly Limit Remaining", "remainingFraction": 0.80, "resetTime": gemReset.Format(time.RFC3339)},
					{"displayName": "Five Hour Limit Remaining", "remainingFraction": 0.90, "resetTime": shortReset.Format(time.RFC3339)},
				},
			},
			{
				"displayName": "Claude and GPT models",
				"buckets": []map[string]any{
					{"displayName": "Weekly Limit Remaining", "remainingFraction": 0.005, "resetTime": claudeReset.Format(time.RFC3339)},
					{"displayName": "Five Hour Limit Remaining", "remainingFraction": 0.95, "resetTime": shortReset.Format(time.RFC3339)},
				},
			},
		},
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(quotamonitor.APICallResponse{StatusCode: 200, Body: string(rawBody)})
	}))
	defer srv.Close()

	yes := true
	accounts := []quotamonitor.AccountQuota{{
		AccountKey: "ag-claude-dust",
		AuthIndex:  "1",
		Provider:   "antigravity",
		Operational: &quotamonitor.OperationalStatus{
			Status:         "error",
			StatusMessage:  claude429,
			Unavailable:    &yes,
			NextRetryAfter: &claudeReset,
		},
	}}

	out, _, _ := probeAccounts(context.Background(), quotamonitor.NewClient(srv.URL, "k"), accounts, nil, nil, true)
	if len(out) != 1 || out[0].Operational.Unavailable == nil || *out[0].Operational.Unavailable {
		t.Fatalf("healthy Gemini must still clear account-level Operational.Unavailable despite Claude 429: %+v", out)
	}
	entries := availability.Compute(out)
	var gem, claude *availability.Entry
	for i := range entries {
		switch entries[i].Key {
		case "antigravity_gemini":
			gem = &entries[i]
		case "antigravity_claude":
			claude = &entries[i]
		}
	}
	if gem == nil || gem.Accounts != 1 || gem.RemainingPercent != 80 {
		t.Fatalf("expected antigravity_gemini at 80%%, got %+v", entries)
	}
	if claude == nil || claude.Accounts != 1 || claude.RemainingPercent != 0 || claude.ShortRemainingPercent == nil || *claude.ShortRemainingPercent != 0 {
		t.Fatalf("expected antigravity_claude clamped to 0%% despite cleared account Unavailable, got %+v", entries)
	}
}
