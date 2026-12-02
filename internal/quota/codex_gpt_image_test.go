package quotamonitor

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseCodexSignalsScopesImageGenActiveLimit(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	adapter := NewAdapter()
	adapter.Clock = func() time.Time { return now }

	payload := fmt.Sprintf(`{
		"files": [{
			"auth_index": "1",
			"provider": "codex",
			"email": "img@example.com",
			"quota": {
				"observed_at": %q,
				"signals": {
					"retry-after": "120",
					"x-codex-active-limit": "imagegen_premium",
					"x-codex-primary-window-minutes": "1440",
					"x-codex-primary-used-percent": "25",
					"x-codex-primary-reset-after-seconds": "43200",
					"x-codex-secondary-window-minutes": "0",
					"x-codex-secondary-used-percent": "0",
					"x-codex-allowed": "false",
					"x-codex-limit-reached": "true"
				}
			}
		}]
	}`, now.Format(time.RFC3339))

	accounts, err := adapter.ParseAuthFilesJSON([]byte(payload))
	if err != nil {
		t.Fatalf("ParseAuthFilesJSON failed: %v", err)
	}
	if len(accounts) != 1 {
		t.Fatalf("expected 1 account, got %d", len(accounts))
	}
	acc := accounts[0]
	if acc.ActiveLimit != "imagegen_premium" {
		t.Fatalf("ActiveLimit = %q, want imagegen_premium", acc.ActiveLimit)
	}
	if acc.RetryAfter != nil {
		t.Fatalf("scoped imagegen retry-after must not set account-wide RetryAfter, got %v", *acc.RetryAfter)
	}
	if len(acc.Windows) != 1 {
		t.Fatalf("expected 1 scoped window (zero-minute secondary dropped), got %+v", acc.Windows)
	}
	w := acc.Windows[0]
	if w.Name != "imagegen-primary" {
		t.Fatalf("window name = %q, want imagegen-primary", w.Name)
	}
	if IsCodexAccountWindow(w) {
		t.Fatalf("imagegen-primary must NOT be treated as an account-wide Codex window")
	}
	if w.LimitName != "GPT Image" {
		t.Fatalf("LimitName = %q, want GPT Image", w.LimitName)
	}
	if w.WindowMinutes == nil || *w.WindowMinutes != 1440 {
		t.Fatalf("WindowMinutes = %v, want 1440", w.WindowMinutes)
	}
	if w.LimitReached == nil || !*w.LimitReached || w.Allowed == nil || *w.Allowed {
		t.Fatalf("global admission flags should apply to imagegen-primary: %+v", w)
	}
	if w.RemainingPercent == nil || *w.RemainingPercent != 0 {
		t.Fatalf("exhausted imagegen-primary RemainingPercent = %v, want 0", w.RemainingPercent)
	}

	// Label-only x-codex-imagegen-limit-name AND zero-minute disabled scoped
	// secondary slot must NOT suppress bare remapping: both 1440m and
	// durationless partial responses remap cleanly to imagegen-primary.
	for _, tc := range []struct {
		name  string
		extra string
		dur   string
	}{
		{"label-only-1440m", `"x-codex-imagegen-limit-name": "GPT Image",`, `"x-codex-primary-window-minutes": "1440",`},
		{"label-only-durationless", `"x-codex-imagegen-limit-name": "GPT Image",`, ""},
		{"zero-min-scoped-1440m", `"x-codex-imagegen-secondary-window-minutes": "0", "x-codex-imagegen-secondary-used-percent": "0",`, `"x-codex-primary-window-minutes": "1440",`},
		{"zero-min-scoped-durationless", `"x-codex-imagegen-secondary-window-minutes": "0", "x-codex-imagegen-secondary-used-percent": "0",`, ""},
	} {
		lblOnlyPayload := fmt.Sprintf(`[{
			"provider": "codex",
			"quota": {
				"observed_at": %q,
				"signals": {
					"x-codex-active-limit": "imagegen_premium",
					%s
					%s
					"x-codex-primary-used-percent": "100"
				}
			}
		}]`, now.Format(time.RFC3339), tc.extra, tc.dur)
		accs, err := adapter.ParseAuthFilesJSON([]byte(lblOnlyPayload))
		if err != nil || len(accs) != 1 {
			t.Fatalf("%s ParseAuthFilesJSON failed: err=%v", tc.name, err)
		}
		if len(accs[0].Windows) != 1 || accs[0].Windows[0].Name != "imagegen-primary" || accs[0].Windows[0].RemainingPercent == nil || *accs[0].Windows[0].RemainingPercent != 0 {
			t.Fatalf("%s failed to remap bare primary to imagegen-primary: %+v", tc.name, accs[0].Windows)
		}
	}
}

func TestCodexScopedActiveLimitWhitelistAndHybridResponses(t *testing.T) {
	// Strict whitelist: Spark, codex_other, plans, and unknown tokens must NEVER remap bare 5h/7d headers.
	nonScoped := []string{
		"", " ", "codex", "codex_bengalfox", "codex_other", "codex_premium", "unknown_future_limit",
		"primary", "secondary", "default", "premium", "plus", "pro", "pro_200", "prolite", "free", "team", "enterprise",
	}
	for _, raw := range nonScoped {
		if prefix, label, scoped := CodexScopedActiveLimit(raw); scoped {
			t.Errorf("CodexScopedActiveLimit(%q) = (%q, %q, true), want scoped=false", raw, prefix, label)
		}
	}

	scopedCases := []struct {
		raw        string
		wantPrefix string
		wantLabel  string
	}{
		{"imagegen_premium", "imagegen", "GPT Image"},
		{"image_gen", "imagegen", "GPT Image"},
		{"gpt-image-2.6", "imagegen", "GPT Image"},
		{"chatgpt_image", "imagegen", "GPT Image"},
		{"code_review", "code-review", "Code Review"},
		{"codereview", "code-review", "Code Review"},
	}
	for _, tc := range scopedCases {
		prefix, label, scoped := CodexScopedActiveLimit(tc.raw)
		if !scoped || prefix != tc.wantPrefix || label != tc.wantLabel {
			t.Errorf("CodexScopedActiveLimit(%q) = (%q, %q, %v), want (%q, %q, true)", tc.raw, prefix, label, scoped, tc.wantPrefix, tc.wantLabel)
		}
		if IsCodexAccountWindow(QuotaWindow{Name: prefix + "-primary"}) {
			t.Errorf("scoped window %q must not match IsCodexAccountWindow", prefix+"-primary")
		}
	}

	// Real Spark / codex_bengalfox response keeps bare primary(300m)+secondary(10080m) intact.
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	adapter := NewAdapter()
	adapter.Clock = func() time.Time { return now }
	sparkPayload := fmt.Sprintf(`[{
		"provider": "codex",
		"quota": {
			"observed_at": %q,
			"signals": {
				"x-codex-active-limit": "codex_bengalfox",
				"x-codex-primary-window-minutes": "300",
				"x-codex-primary-used-percent": "20",
				"x-codex-secondary-window-minutes": "10080",
				"x-codex-secondary-used-percent": "40",
				"x-codex-bengalfox-primary-window-minutes": "300",
				"x-codex-bengalfox-primary-used-percent": "10"
			}
		}
	}]`, now.Format(time.RFC3339))
	accounts, err := adapter.ParseAuthFilesJSON([]byte(sparkPayload))
	if err != nil || len(accounts) != 1 {
		t.Fatalf("spark ParseAuthFilesJSON failed: err=%v len=%d", err, len(accounts))
	}
	byName := make(map[string]QuotaWindow, len(accounts[0].Windows))
	for _, w := range accounts[0].Windows {
		byName[w.Name] = w
	}
	if w, ok := byName["primary"]; !ok || !IsCodexAccountWindow(w) || *w.RemainingPercent != 80 {
		t.Fatalf("codex_bengalfox remapped bare 5h primary: %+v", accounts[0].Windows)
	}
	if w, ok := byName["secondary"]; !ok || !IsCodexAccountWindow(w) || *w.RemainingPercent != 60 {
		t.Fatalf("codex_bengalfox remapped bare 7d secondary: %+v", accounts[0].Windows)
	}
	if w, ok := byName["bengalfox-primary"]; !ok || IsCodexAccountWindow(w) || *w.RemainingPercent != 90 {
		t.Fatalf("bengalfox-primary missing: %+v", accounts[0].Windows)
	}

	// Hybrid response with active-limit=code_review, explicit x-codex-code-review-*,
	// AND global allowed=false / limit-reached=true / retry-after=60 must keep bare
	// primary at 85%, leave account RetryAfter nil, and clamp code-review to 0%.
	hybridPayload := fmt.Sprintf(`[{
		"provider": "codex",
		"quota": {
			"observed_at": %q,
			"signals": {
				"retry-after": "60",
				"x-codex-active-limit": "code_review",
				"x-codex-allowed": "false",
				"x-codex-limit-reached": "true",
				"x-codex-primary-window-minutes": "300",
				"x-codex-primary-used-percent": "15",
				"x-codex-secondary-window-minutes": "10080",
				"x-codex-secondary-used-percent": "35",
				"x-codex-code-review-used-percent": "95"
			}
		}
	}]`, now.Format(time.RFC3339))
	hybridAccs, err := adapter.ParseAuthFilesJSON([]byte(hybridPayload))
	if err != nil || len(hybridAccs) != 1 {
		t.Fatalf("hybrid ParseAuthFilesJSON failed: err=%v", err)
	}
	if hybridAccs[0].RetryAfter != nil {
		t.Fatalf("hybrid code_review 429 must not set account RetryAfter: %v", *hybridAccs[0].RetryAfter)
	}
	hByName := make(map[string]QuotaWindow, len(hybridAccs[0].Windows))
	for _, w := range hybridAccs[0].Windows {
		hByName[w.Name] = w
	}
	if w, ok := hByName["primary"]; !ok || w.RemainingPercent == nil || *w.RemainingPercent != 85 {
		t.Fatalf("hybrid code_review 429 corrupted bare primary: %+v", hybridAccs[0].Windows)
	}
	if w, ok := hByName["code-review"]; !ok || w.RemainingPercent == nil || *w.RemainingPercent != 0 {
		t.Fatalf("hybrid code_review 429 did not clamp code-review to 0%%: %+v", hybridAccs[0].Windows)
	}

	// Hybrid imagegen_premium 429 with explicit x-codex-imagegen-primary-* + healthy bare 5h/7d:
	// bare primary stays 80%, account RetryAfter stays nil, imagegen-primary clamps to 0%.
	hybridImgPayload := fmt.Sprintf(`[{
		"provider": "codex",
		"quota": {
			"observed_at": %q,
			"signals": {
				"retry-after": "120",
				"x-codex-active-limit": "imagegen_premium",
				"x-codex-allowed": "false",
				"x-codex-limit-reached": "true",
				"x-codex-primary-window-minutes": "300",
				"x-codex-primary-used-percent": "20",
				"x-codex-secondary-window-minutes": "10080",
				"x-codex-secondary-used-percent": "40",
				"x-codex-imagegen-primary-window-minutes": "1440",
				"x-codex-imagegen-primary-used-percent": "90"
			}
		}
	}]`, now.Format(time.RFC3339))
	hybridImgAccs, err := adapter.ParseAuthFilesJSON([]byte(hybridImgPayload))
	if err != nil || len(hybridImgAccs) != 1 {
		t.Fatalf("hybrid imagegen ParseAuthFilesJSON failed: err=%v", err)
	}
	if hybridImgAccs[0].RetryAfter != nil {
		t.Fatalf("hybrid imagegen 429 must not set account RetryAfter: %v", *hybridImgAccs[0].RetryAfter)
	}
	hiByName := make(map[string]QuotaWindow, len(hybridImgAccs[0].Windows))
	for _, w := range hybridImgAccs[0].Windows {
		hiByName[w.Name] = w
	}
	if w, ok := hiByName["primary"]; !ok || w.RemainingPercent == nil || *w.RemainingPercent != 80 {
		t.Fatalf("hybrid imagegen 429 clamped bare primary: %+v", hybridImgAccs[0].Windows)
	}
	if w, ok := hiByName["imagegen-primary"]; !ok || w.RemainingPercent == nil || *w.RemainingPercent != 0 {
		t.Fatalf("hybrid imagegen 429 failed to clamp imagegen-primary: %+v", hybridImgAccs[0].Windows)
	}

	// Spark (codex_bengalfox) 429 with global allowed=false / limit-reached=true / retry-after=300:
	// bare primary stays 80%, account RetryAfter stays nil, bengalfox-primary clamps to 0%.
	spark429Payload := fmt.Sprintf(`[{
		"provider": "codex",
		"quota": {
			"observed_at": %q,
			"signals": {
				"retry-after": "300",
				"x-codex-active-limit": "codex_bengalfox",
				"x-codex-allowed": "false",
				"x-codex-limit-reached": "true",
				"x-codex-primary-window-minutes": "300",
				"x-codex-primary-used-percent": "20",
				"x-codex-secondary-window-minutes": "10080",
				"x-codex-secondary-used-percent": "40",
				"x-codex-bengalfox-primary-window-minutes": "300",
				"x-codex-bengalfox-primary-used-percent": "95"
			}
		}
	}]`, now.Format(time.RFC3339))
	spark429Accs, err := adapter.ParseAuthFilesJSON([]byte(spark429Payload))
	if err != nil || len(spark429Accs) != 1 {
		t.Fatalf("spark 429 ParseAuthFilesJSON failed: err=%v", err)
	}
	if spark429Accs[0].RetryAfter != nil {
		t.Fatalf("spark 429 must not set account RetryAfter: %v", *spark429Accs[0].RetryAfter)
	}
	s429 := make(map[string]QuotaWindow, len(spark429Accs[0].Windows))
	for _, w := range spark429Accs[0].Windows {
		s429[w.Name] = w
	}
	if w, ok := s429["primary"]; !ok || w.RemainingPercent == nil || *w.RemainingPercent != 80 {
		t.Fatalf("spark 429 clamped healthy account primary to 0%%: %+v", spark429Accs[0].Windows)
	}
	if w, ok := s429["bengalfox-primary"]; !ok || w.RemainingPercent == nil || *w.RemainingPercent != 0 {
		t.Fatalf("spark 429 failed to clamp bengalfox-primary: %+v", spark429Accs[0].Windows)
	}

	// Pin heuristic assumption: active-limit=imagegen_premium + bare 300m/10080m pair
	// preserves bare slots as account-wide while still withholding account RetryAfter
	// and global denial from account primary.
	pairImgPayload := fmt.Sprintf(`[{
		"provider": "codex",
		"quota": {
			"observed_at": %q,
			"signals": {
				"retry-after": "90",
				"x-codex-active-limit": "imagegen_premium",
				"x-codex-allowed": "false",
				"x-codex-primary-window-minutes": "300",
				"x-codex-primary-used-percent": "25",
				"x-codex-secondary-window-minutes": "10080",
				"x-codex-secondary-used-percent": "50"
			}
		}
	}]`, now.Format(time.RFC3339))
	pairImgAccs, err := adapter.ParseAuthFilesJSON([]byte(pairImgPayload))
	if err != nil || len(pairImgAccs) != 1 {
		t.Fatalf("pairImg ParseAuthFilesJSON failed: err=%v", err)
	}
	if pairImgAccs[0].RetryAfter != nil {
		t.Fatalf("scoped active-limit must not set account RetryAfter even on 300/10080 pair")
	}
	pImgMap := make(map[string]QuotaWindow, len(pairImgAccs[0].Windows))
	for _, w := range pairImgAccs[0].Windows {
		pImgMap[w.Name] = w
	}
	// Reserved codex_premium / codex_plus and unknown general active-limit without
	// explicit feature headers must still apply global denial + retry-after to account primary.
	for _, limitToken := range []string{"codex_premium", "codex_plus", "unknown_future_limit"} {
		gen429Payload := fmt.Sprintf(`[{
			"provider": "codex",
			"quota": {
				"observed_at": %q,
				"signals": {
					"retry-after": "120",
					"x-codex-active-limit": %q,
					"x-codex-allowed": "false",
					"x-codex-limit-reached": "true",
					"x-codex-primary-window-minutes": "300",
					"x-codex-primary-used-percent": "20",
					"x-codex-secondary-window-minutes": "10080",
					"x-codex-secondary-used-percent": "40"
				}
			}
		}]`, now.Format(time.RFC3339), limitToken)
		genAccs, err := adapter.ParseAuthFilesJSON([]byte(gen429Payload))
		if err != nil || len(genAccs) != 1 {
			t.Fatalf("gen429(%s) ParseAuthFilesJSON failed: err=%v", limitToken, err)
		}
		if genAccs[0].RetryAfter == nil || *genAccs[0].RetryAfter != 120 {
			t.Fatalf("gen429(%s) RetryAfter = %v, want 120", limitToken, genAccs[0].RetryAfter)
		}
		var pWin QuotaWindow
		for _, w := range genAccs[0].Windows {
			if w.Name == "primary" {
				pWin = w
			}
		}
		if pWin.RemainingPercent == nil || *pWin.RemainingPercent != 0 {
			t.Fatalf("gen429(%s) did not clamp account primary to 0%%: %+v", limitToken, genAccs[0].Windows)
		}
	}

	// Websocket Spark 429 using x-codex-additional-gpt-5-3-codex-spark-primary-*
	// with x-codex-active-limit=codex_bengalfox must keep bare primary at 80%,
	// leave account RetryAfter nil, and clamp the Spark window to 0%.
	wsSpark429 := fmt.Sprintf(`[{
		"provider": "codex",
		"quota": {
			"observed_at": %q,
			"signals": {
				"retry-after": "300",
				"x-codex-active-limit": "codex_bengalfox",
				"x-codex-allowed": "false",
				"x-codex-limit-reached": "true",
				"x-codex-primary-window-minutes": "300",
				"x-codex-primary-used-percent": "20",
				"x-codex-secondary-window-minutes": "10080",
				"x-codex-secondary-used-percent": "40",
				"x-codex-additional-gpt-5-3-codex-spark-primary-window-minutes": "300",
				"x-codex-additional-gpt-5-3-codex-spark-primary-used-percent": "95"
			}
		}
	}]`, now.Format(time.RFC3339))
	wsSparkAccs, err := adapter.ParseAuthFilesJSON([]byte(wsSpark429))
	if err != nil || len(wsSparkAccs) != 1 {
		t.Fatalf("wsSpark429 ParseAuthFilesJSON failed: err=%v", err)
	}
	if wsSparkAccs[0].RetryAfter != nil {
		t.Fatalf("websocket Spark 429 set account RetryAfter: %v", *wsSparkAccs[0].RetryAfter)
	}
	wsMap := make(map[string]QuotaWindow, len(wsSparkAccs[0].Windows))
	for _, w := range wsSparkAccs[0].Windows {
		wsMap[w.Name] = w
	}
	if w, ok := wsMap["primary"]; !ok || w.RemainingPercent == nil || *w.RemainingPercent != 80 {
		t.Fatalf("websocket Spark 429 clamped healthy bare primary: %+v", wsSparkAccs[0].Windows)
	}
	if w, ok := wsMap["additional-gpt-5-3-codex-spark-primary"]; !ok || w.RemainingPercent == nil || *w.RemainingPercent != 0 {
		t.Fatalf("websocket Spark 429 failed to clamp Spark window to 0%%: %+v", wsSparkAccs[0].Windows)
	}

	// Websocket Spark spelling unifies with WHAM bengalfox-primary while preserving
	// numeric disambiguation suffix on duplicate Spark entries.
	wsKey := CodexScopedWindowKey(QuotaWindow{Name: "additional-gpt-5-3-codex-spark-primary", LimitName: "GPT-5.3-Codex-Spark"})
	whamKey := CodexScopedWindowKey(QuotaWindow{Name: "bengalfox-primary", LimitName: "GPT-5.3-Codex-Spark"})
	whamKey2 := CodexScopedWindowKey(QuotaWindow{Name: "bengalfox-2-primary", LimitName: "GPT-5.3-Codex-Spark"})
	if wsKey != whamKey {
		t.Fatalf("websocket Spark key %q != WHAM key %q", wsKey, whamKey)
	}
	if whamKey2 == whamKey {
		t.Fatalf("duplicate Spark entry lost numeric suffix: %q == %q", whamKey2, whamKey)
	}
}

func TestParseCodexSignalsAdmissionFlagsStayWithinSameScope(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	adapter := NewAdapter()
	adapter.Clock = func() time.Time { return now }

	// Account-wide global allowed=false must NOT be suppressed by an exhausted unrelated code-review window.
	payload := fmt.Sprintf(`[{
		"provider": "codex",
		"quota": {
			"observed_at": %q,
			"signals": {
				"x-codex-active-limit": "codex",
				"x-codex-allowed": "false",
				"x-codex-limit-reached": "true",
				"x-codex-primary-window-minutes": "300",
				"x-codex-primary-used-percent": "20",
				"x-codex-secondary-window-minutes": "10080",
				"x-codex-secondary-used-percent": "40",
				"x-codex-code-review-used-percent": "100"
			}
		}
	}]`, now.Format(time.RFC3339))
	accounts, err := adapter.ParseAuthFilesJSON([]byte(payload))
	if err != nil || len(accounts) != 1 {
		t.Fatalf("ParseAuthFilesJSON failed: err=%v", err)
	}
	var primary QuotaWindow
	for _, w := range accounts[0].Windows {
		if w.Name == "primary" {
			primary = w
		}
	}
	if primary.Allowed == nil || *primary.Allowed || primary.RemainingPercent == nil || *primary.RemainingPercent != 0 {
		t.Fatalf("unrelated code-review exhaustion suppressed global account-wide denial: %+v", primary)
	}

	// Scoped imagegen global allowed=false must NOT be suppressed by an exhausted unrelated code-review window.
	imgPayload := fmt.Sprintf(`[{
		"provider": "codex",
		"quota": {
			"observed_at": %q,
			"signals": {
				"x-codex-active-limit": "imagegen_premium",
				"x-codex-allowed": "false",
				"x-codex-limit-reached": "true",
				"x-codex-primary-window-minutes": "1440",
				"x-codex-primary-used-percent": "20",
				"x-codex-code-review-used-percent": "100"
			}
		}
	}]`, now.Format(time.RFC3339))
	imgAccs, err := adapter.ParseAuthFilesJSON([]byte(imgPayload))
	if err != nil || len(imgAccs) != 1 {
		t.Fatalf("ParseAuthFilesJSON(img) failed: err=%v", err)
	}
	var imgPrimary QuotaWindow
	for _, w := range imgAccs[0].Windows {
		if w.Name == "imagegen-primary" {
			imgPrimary = w
		}
	}
	if imgPrimary.Allowed == nil || *imgPrimary.Allowed || imgPrimary.RemainingPercent == nil || *imgPrimary.RemainingPercent != 0 {
		t.Fatalf("unrelated code-review exhaustion suppressed imagegen global denial: %+v", imgPrimary)
	}
}

func TestWhitelistSignalsPrioritizesCoreCodexHeaders(t *testing.T) {
	signals := map[string]string{
		"x-codex-active-limit":             "codex",
		"x-codex-primary-used-percent":     "30",
		"x-codex-primary-window-minutes":   "300",
		"x-codex-secondary-used-percent":   "40",
		"x-codex-secondary-window-minutes": "10080",
	}
	for i := 0; i < 70; i++ {
		signals[fmt.Sprintf("x-codex-aaa-%02d-used-percent", i)] = "10"
	}

	out := whitelistSignals("codex", signals)
	if len(out) != MaxSignalsCount {
		t.Fatalf("len(out) = %d, want %d", len(out), MaxSignalsCount)
	}
	for _, mustKeep := range []string{
		"x-codex-active-limit",
		"x-codex-primary-used-percent",
		"x-codex-primary-window-minutes",
		"x-codex-secondary-used-percent",
		"x-codex-secondary-window-minutes",
	} {
		if _, ok := out[mustKeep]; !ok {
			t.Fatalf("core header %q was evicted by scoped headers", mustKeep)
		}
	}
}

func TestParseCodexQuotaAdditionalRateLimitsAndCollisionFreePrefixes(t *testing.T) {
	body := `{
		"plan_type": "plus",
		"rate_limit": {
			"allowed": true,
			"limit_reached": false,
			"primary_window": { "used_percent": 20, "limit_window_seconds": 18000, "reset_after_seconds": 9000 },
			"secondary_window": { "used_percent": 40, "limit_window_seconds": 604800, "reset_after_seconds": 300000 }
		},
		"additional_rate_limits": [
			{
				"limit_name": "imagegen_premium",
				"metered_feature": "image_gen",
				"rate_limit": {
					"allowed": false,
					"limit_reached": true,
					"primary_window": { "used_percent": 100, "limit_window_seconds": 86400, "reset_after_seconds": 50000 },
					"secondary_window": { "used_percent": 0, "limit_window_seconds": 0 }
				}
			},
			{
				"limit_name": "GPT-5.3-Codex-Spark",
				"metered_feature": "codex_bengalfox",
				"rate_limit": {
					"allowed": true,
					"limit_reached": false,
					"primary_window": { "used_percent": 0, "limit_window_seconds": 18000 },
					"secondary_window": { "used_percent": 15, "limit_window_seconds": 604800 }
				}
			},
			{
				"limit_name": "foo",
				"metered_feature": "foo",
				"rate_limit": { "primary_window": { "used_percent": 10, "limit_window_seconds": 86400 } }
			},
			{
				"limit_name": "foo",
				"metered_feature": "foo",
				"rate_limit": { "primary_window": { "used_percent": 20, "limit_window_seconds": 86400 } }
			},
			{
				"limit_name": "foo-2",
				"metered_feature": "foo-2",
				"rate_limit": { "primary_window": { "used_percent": 30, "limit_window_seconds": 86400 } }
			},
			{
				"limit_name": "",
				"metered_feature": "custom_tool",
				"rate_limit": { "primary_window": { "used_percent": 5, "limit_window_seconds": 86400 } }
			},
			{
				"limit_name": "empty_entry",
				"rate_limit": null
			}
		]
	}`

	wins, err := ParseCodexQuota([]byte(body))
	if err != nil {
		t.Fatalf("ParseCodexQuota failed: %v", err)
	}
	byName := make(map[string]QuotaWindow, len(wins))
	for _, w := range wins {
		byName[w.Name] = w
	}

	// Main account-wide windows intact.
	if p, ok := byName["primary"]; !ok || !IsCodexAccountWindow(p) || *p.RemainingPercent != 80 || *p.WindowMinutes != 300 {
		t.Fatalf("primary = %+v", p)
	}
	if s, ok := byName["secondary"]; !ok || !IsCodexAccountWindow(s) || *s.RemainingPercent != 60 || *s.WindowMinutes != 10080 {
		t.Fatalf("secondary = %+v", s)
	}

	// Scoped GPT Image parsed and 0-second secondary omitted.
	if img, ok := byName["imagegen-primary"]; !ok || IsCodexAccountWindow(img) || img.LimitName != "GPT Image" || *img.WindowMinutes != 1440 || *img.RemainingPercent != 0 {
		t.Fatalf("imagegen-primary = %+v", img)
	}
	if _, exists := byName["imagegen-secondary"]; exists {
		t.Fatalf("zero-second imagegen secondary should be skipped")
	}

	// Spark metered_feature codex_bengalfox aligns to bengalfox-primary (matching passive x-codex-bengalfox-primary-*).
	if sparkP, ok := byName["bengalfox-primary"]; !ok || IsCodexAccountWindow(sparkP) || *sparkP.RemainingPercent != 100 || sparkP.LimitName != "GPT-5.3-Codex-Spark" {
		t.Fatalf("bengalfox-primary = %+v", sparkP)
	}
	if sparkS, ok := byName["bengalfox-secondary"]; !ok || IsCodexAccountWindow(sparkS) || *sparkS.RemainingPercent != 85 {
		t.Fatalf("bengalfox-secondary = %+v", sparkS)
	}

	// Collision-free prefixes for foo, foo, foo-2: all 3 distinct values survive.
	if w, ok := byName["foo-primary"]; !ok || *w.RemainingPercent != 90 {
		t.Fatalf("foo-primary = %+v", w)
	}
	if w, ok := byName["foo-2-primary"]; !ok || *w.RemainingPercent != 80 {
		t.Fatalf("foo-2-primary = %+v", w)
	}
	if w, ok := byName["foo-2-2-primary"]; !ok || *w.RemainingPercent != 70 {
		t.Fatalf("foo-2-2-primary = %+v", w)
	}

	// Empty limit_name falls back to metered_feature for display label.
	if w, ok := byName["custom-tool-primary"]; !ok || w.LimitName != "custom_tool" {
		t.Fatalf("custom-tool-primary = %+v", w)
	}

	// Explicit rate_limit: null with additional_rate_limits does not fall back to root.
	nullMain := `{"rate_limit": null, "additional_rate_limits": [{"limit_name": "image_gen", "rate_limit": {"primary_window": {"used_percent": 50, "limit_window_seconds": 86400}}}]}`
	winsNull, err := ParseCodexQuota([]byte(nullMain))
	if err != nil {
		t.Fatalf("ParseCodexQuota(null main) failed: %v", err)
	}
	if len(winsNull) != 1 || winsNull[0].Name != "imagegen-primary" || *winsNull[0].RemainingPercent != 50 {
		t.Fatalf("winsNull = %+v, want only imagegen-primary 50%%", winsNull)
	}
	if HasMeasuredCodexAccountWindow(winsNull) {
		t.Fatalf("feature-only WHAM response must report HasMeasuredCodexAccountWindow == false")
	}
}

func TestSafeCodexLimitLabelStripsControlCharsAndBoundsUTF8Bytes(t *testing.T) {
	raw := "  GPT\x00Image\u0085\u009b\n\t" + strings.Repeat("a", 60) + "가나다"
	got := safeCodexLimitLabel(raw)
	if strings.ContainsAny(got, "\x00\n\t\u0085\u009b") {
		t.Fatalf("control chars leaked: %q", got)
	}
	if len(got) > 64 {
		t.Fatalf("label byte length %d exceeded 64: %q", len(got), got)
	}
}

func TestLongCollidingAdditionalRateLimitSlugsKeepDistinctMergeKeys(t *testing.T) {
	longFeat := strings.Repeat("a", 40)
	body := fmt.Sprintf(`{
		"rate_limit": { "primary_window": { "used_percent": 10, "limit_window_seconds": 18000 } },
		"additional_rate_limits": [
			{ "limit_name": "Long A1", "metered_feature": %q, "rate_limit": { "primary_window": { "used_percent": 20, "limit_window_seconds": 86400 } } },
			{ "limit_name": "Long A2", "metered_feature": %q, "rate_limit": { "primary_window": { "used_percent": 30, "limit_window_seconds": 86400 } } }
		]
	}`, longFeat, longFeat)
	wins, err := ParseCodexQuota([]byte(body))
	if err != nil {
		t.Fatalf("ParseCodexQuota failed: %v", err)
	}
	keys := make(map[string]bool)
	for _, w := range wins {
		if !IsCodexAccountWindow(w) {
			keys[CodexScopedWindowKey(w)] = true
		}
	}
	if len(keys) != 2 {
		t.Fatalf("colliding long slugs collapsed to same merge key: wins=%+v keys=%+v", wins, keys)
	}
}
