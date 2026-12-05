package availability

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	quotamonitor "quota-monitor/internal/quota"
)

func availWin(name string, minutes int, remaining float64) quotamonitor.QuotaWindow {
	return quotamonitor.QuotaWindow{Name: name, WindowMinutes: &minutes, RemainingPercent: &remaining}
}

func assertOptFloat(t *testing.T, label string, got *float64, want *float64) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("%s = %v, want nil", label, *got)
		}
		return
	}
	if got == nil || *got != *want {
		t.Fatalf("%s = %v, want %v", label, got, *want)
	}
}

func fptr(v float64) *float64 { return &v }

func availEntry(t *testing.T, entries []Entry, key string) Entry {
	t.Helper()
	for _, e := range entries {
		if e.Key == key {
			return e
		}
	}
	t.Fatalf("availability entry %q missing in %+v", key, entries)
	return Entry{}
}

func TestComputeAveragesAccountsAndHonorsWeekly(t *testing.T) {
	yes := true
	accounts := []quotamonitor.AccountQuota{
		{Provider: "claude", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 80), availWin("weekly", 10080, 50)}},
		// Weekly depleted: counts as 0% across effective, short, and weekly even though 5h is full.
		{Provider: "claude", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 100), availWin("weekly", 10080, 0)}},
		// Disabled accounts are excluded from the denominator.
		{Provider: "claude", Status: quotamonitor.StatusKnown, Operational: &quotamonitor.OperationalStatus{Disabled: &yes}, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 10)}},
		// Overage-only account has no 5h window and is ignored.
		{Provider: "claude", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("overage", 0, 100)}},
		{Provider: "codex", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 60), availWin("secondary", 10080, 90)}},
	}
	entries := Compute(accounts)
	claude := availEntry(t, entries, "claude")
	// Account 1: effective=min(80,50)=50, short=80, weekly=50; Account 2: effective=0, short=0, weekly=0
	if claude.RemainingPercent != 25 || claude.Accounts != 2 {
		t.Fatalf("claude = %+v, want effective 25%% over 2 accounts", claude)
	}
	assertOptFloat(t, "claude.short", claude.ShortRemainingPercent, fptr(40))
	assertOptFloat(t, "claude.weekly", claude.WeeklyRemainingPercent, fptr(25))

	gpt := availEntry(t, entries, "codex")
	if gpt.RemainingPercent != 60 || gpt.Accounts != 1 {
		t.Fatalf("codex = %+v, want 60%% over 1 account", gpt)
	}
	assertOptFloat(t, "codex.short", gpt.ShortRemainingPercent, fptr(60))
	assertOptFloat(t, "codex.weekly", gpt.WeeklyRemainingPercent, fptr(90))
}

func TestComputeCodexWeeklyOnlyAvailability(t *testing.T) {
	for _, tc := range []struct {
		name    string
		windows []quotamonitor.QuotaWindow
		want    float64
	}{
		{"weekly in primary with positional duplicate", []quotamonitor.QuotaWindow{availWin("primary", 10080, 65), {Name: "secondary", RemainingPercent: new(float64)}}, 65},
		{"weekly in secondary", []quotamonitor.QuotaWindow{availWin("secondary", 10080, 70)}, 70},
		{"weekly exhausted", []quotamonitor.QuotaWindow{availWin("primary", 10080, 0)}, 0},
		{"two distinct windows", []quotamonitor.QuotaWindow{availWin("primary", 300, 50), availWin("secondary", 10080, 70)}, 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := quotamonitor.AccountQuota{Provider: "codex", Status: quotamonitor.StatusKnown, Windows: tc.windows}
			if got := availEntry(t, Compute([]quotamonitor.AccountQuota{a}), "codex"); got.RemainingPercent != tc.want || got.Accounts != 1 {
				t.Fatalf("codex = %+v, want %v%% over 1 account", got, tc.want)
			}
		})
	}
}

func TestComputeKeepsErrorAndUnavailableAccountsInDenominatorAtZero(t *testing.T) {
	yes := true
	accounts := []quotamonitor.AccountQuota{
		{Provider: "claude", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 100)}},
		{Provider: "claude", Status: quotamonitor.StatusError, Operational: &quotamonitor.OperationalStatus{Unavailable: &yes}, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 0)}},
		// Unusable error/unavailable accounts stay in the denominator at 0% so account counts never fluctuate.
		{Provider: "claude", Status: quotamonitor.StatusError, Operational: &quotamonitor.OperationalStatus{Unavailable: &yes}, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 70)}},
	}
	got := availEntry(t, Compute(accounts), "claude")
	if got.RemainingPercent != 33.3 || got.Accounts != 3 {
		t.Fatalf("claude = %+v, want 33.3%% over 3 accounts", got)
	}
	assertOptFloat(t, "claude.short", got.ShortRemainingPercent, fptr(33.3))
}

func TestComputeSplitsAntigravityFamilies(t *testing.T) {
	accounts := []quotamonitor.AccountQuota{
		{Provider: "antigravity", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{
			availWin("Gemini Models / 5h", 300, 90), availWin("Gemini Models / weekly", 10080, 40),
			availWin("Claude and GPT models / 5h", 300, 20), availWin("Claude and GPT models / weekly", 10080, 0),
		}},
		{Provider: "antigravity", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{
			availWin("Gemini Models / 5h", 300, 50), availWin("Gemini Models / weekly", 10080, 60),
		}},
	}
	entries := Compute(accounts)
	g := availEntry(t, entries, "antigravity_gemini")
	// Account 1: (90, 40); Account 2: (50, 60) -> short 70%, weekly 50%, effective min(70, 50) = 50%.
	if g.RemainingPercent != 50 || g.Accounts != 2 {
		t.Fatalf("gemini family = %+v, want effective 50%% over 2 accounts", g)
	}
	assertOptFloat(t, "gemini.short", g.ShortRemainingPercent, fptr(70))
	assertOptFloat(t, "gemini.weekly", g.WeeklyRemainingPercent, fptr(50))

	// Weekly depleted blocks the Claude/GPT family even though 5h has 20% left.
	c := availEntry(t, entries, "antigravity_claude")
	if c.RemainingPercent != 0 || c.Accounts != 1 {
		t.Fatalf("claude/gpt family = %+v, want 0%% over 1 account", c)
	}
	assertOptFloat(t, "claude.short", c.ShortRemainingPercent, fptr(0))
	assertOptFloat(t, "claude.weekly", c.WeeklyRemainingPercent, fptr(0))
}

func TestWeeklyOnlyAvailabilityOutsideCodex(t *testing.T) {
	for _, tc := range []struct {
		provider, key, short, weekly string
	}{
		{"claude", "claude", "five-hour", "weekly"},
		{"antigravity", "antigravity_gemini", "Gemini Models / 5h", "Gemini Models / weekly"},
		{"antigravity", "antigravity_claude", "Claude and GPT models / 5h", "Claude and GPT models / weekly"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			for _, remaining := range []float64{42, 0} {
				accounts := []quotamonitor.AccountQuota{{Provider: tc.provider, Windows: []quotamonitor.QuotaWindow{
					{Name: tc.short, WindowMinutes: availWin(tc.short, 300, 0).WindowMinutes},
					availWin(tc.weekly, 10080, remaining),
				}}}
				got := availEntry(t, Compute(accounts), tc.key)
				if got.RemainingPercent != remaining || got.Accounts != 1 {
					t.Fatalf("want measured weekly quota %v%%, got %+v", remaining, got)
				}
				accounts[0].Windows = accounts[0].Windows[:1]
				if got := Compute(accounts); len(got) != 0 {
					t.Fatalf("metadata-only 5h window invented availability: %+v", got)
				}
			}
		})
	}
}

func TestComputeEmptyWhenNothingMeasurable(t *testing.T) {
	if got := Compute(nil); len(got) != 0 {
		t.Fatalf("empty fleet produced %+v", got)
	}
}

// A model-scoped weekly window (weekly-sonnet) shares the weekly duration but
// meters one model only, so it must not stand in for the account-wide weekly
// window when availability is computed.
func TestModelScopedWeeklyDoesNotReplaceAccountWindow(t *testing.T) {
	account := quotamonitor.AccountQuota{
		Provider: "claude", Status: quotamonitor.StatusKnown,
		Windows: []quotamonitor.QuotaWindow{
			availWin("five-hour", 300, 80),
			availWin("weekly-sonnet", 10080, 0),
		},
	}
	entries := Compute([]quotamonitor.AccountQuota{account})
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want one Claude entry", entries)
	}
	if entries[0].RemainingPercent != 80 {
		t.Errorf("remaining = %v, want the 5h window's 80 (model-scoped weekly is not the account window)", entries[0].RemainingPercent)
	}
}

func TestComputeUnifiesAntigravityWithTierWeights(t *testing.T) {
	accounts := []quotamonitor.AccountQuota{
		{
			Provider: "antigravity", PlanType: "ultra", ModelTier: quotamonitor.AntigravityTier4, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{
				availWin("Gemini Models / Five Hour Limit Remaining", 300, 100),
				availWin("Gemini Models / Weekly Limit Remaining", 10080, 100),
				availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100),
				availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100),
			},
		},
		{
			Provider: "antigravity", PlanType: "pro", ModelTier: quotamonitor.AntigravityTier4, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{
				availWin("Gemini Models / Five Hour Limit Remaining", 300, 40),
				availWin("Gemini Models / Weekly Limit Remaining", 10080, 40),
				availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 0),
				availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 0),
			},
		},
	}

	entries := Compute(accounts)
	if len(entries) != 2 {
		t.Fatalf("entries = %#v, want 2 unified AGY entries (gemini + claude)", entries)
	}
	// Ultra (weight 5) at 100% + Pro (weight 1) at 40% -> 540/6 = 90%
	if e := availEntry(t, entries, "antigravity_gemini"); e.RemainingPercent != 90 || e.Accounts != 2 || e.Label != "AGY · Gemini" || e.Short != "AG" || len(e.Tiers) != 2 {
		t.Fatalf("antigravity_gemini = %+v", e)
	}
	// Ultra (weight 5) at 100% + Pro (weight 1) at 0% -> 500/6 = 83.3%
	if e := availEntry(t, entries, "antigravity_claude"); e.RemainingPercent != 83.3 || e.Accounts != 2 || e.Label != "AGY · Claude" || e.Short != "AG" || len(e.Tiers) != 2 {
		t.Fatalf("antigravity_claude = %+v", e)
	}
}

func TestComputeAutoSplitsAntigravityWhenModelPoolsDiffer(t *testing.T) {
	accounts := []quotamonitor.AccountQuota{
		{
			Provider: "antigravity", PlanType: "ultra", ModelTier: quotamonitor.AntigravityTierFull, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{
				availWin("Gemini Models / Five Hour Limit Remaining", 300, 99),
				availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100),
			},
		},
		{
			Provider: "antigravity", PlanType: "pro", ModelTier: quotamonitor.AntigravityTierLite, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{
				availWin("Gemini Models / Five Hour Limit Remaining", 300, 80),
				availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 20),
			},
		},
		{
			Provider: "antigravity", PlanType: "pro", ModelTier: quotamonitor.AntigravityTierLite, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{
				availWin("Gemini Models / Five Hour Limit Remaining", 300, 60),
				availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 40),
			},
		},
	}

	entries := Compute(accounts)
	// Lite (AI Pro Trial) accounts do not support third-party Claude models, so
	// antigravity_lite_claude is omitted even if upstream still returns a stale bucket.
	if len(entries) != 3 {
		t.Fatalf("entries = %#v, want 3 split AGY entries (full gemini+claude + lite gemini)", entries)
	}
	if e := availEntry(t, entries, "antigravity_gemini"); e.RemainingPercent != 99 || e.Accounts != 1 || e.Label != "AGY · Gemini" {
		t.Fatalf("antigravity_gemini = %+v", e)
	}
	if e := availEntry(t, entries, "antigravity_claude"); e.RemainingPercent != 100 || e.Accounts != 1 || e.Label != "AGY · Claude" {
		t.Fatalf("antigravity_claude = %+v", e)
	}
	if e := availEntry(t, entries, "antigravity_lite_gemini"); e.RemainingPercent != 70 || e.Accounts != 2 || e.Label != "AGY (AI Pro Trial) · Gemini" || e.Short != "AGT" || len(e.Tiers) != 1 || e.Tiers[0].Label != "AI Pro Trial" {
		t.Fatalf("antigravity_lite_gemini = %+v", e)
	}
	for _, e := range entries {
		if e.Key == "antigravity_lite_claude" {
			t.Fatalf("trial/lite pool must not emit antigravity_lite_claude: %+v", e)
		}
	}

	// Unsplit lite-only pro accounts emit Gemini only and label their tier as AI Pro Trial.
	liteOnly := Compute(accounts[1:])
	if len(liteOnly) != 1 {
		t.Fatalf("liteOnly entries = %#v, want 1 Gemini-only AGY entry", liteOnly)
	}
	if e := availEntry(t, liteOnly, "antigravity_gemini"); len(e.Tiers) != 1 || e.Tiers[0].Label != "AI Pro Trial" {
		t.Fatalf("liteOnly antigravity_gemini = %+v, want AI Pro Trial tier", e)
	}
}

func TestComputeWeightsFleetAvailabilityByTierCapacity(t *testing.T) {
	accounts := []quotamonitor.AccountQuota{
		// Claude: Ultra (weight 10) at 0% + Pro (weight 1) at 100% -> 100/11 = 9.1%
		{
			Provider: "claude", PlanType: "ultra", Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{
				availWin("five-hour", 300, 0),
				availWin("weekly", 10080, 0),
			},
		},
		{
			Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{
				availWin("five-hour", 300, 100),
				availWin("weekly", 10080, 100),
			},
		},
		// Codex: Pro (weight 20) at 0% + Pro 100 (weight 5) at 100% + Plus (weight 1) at 100% -> 600/26 = 23.1%
		{
			Provider: "codex", PlanType: "pro", Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 0)},
		},
		{
			Provider: "codex", PlanType: "pro_100", Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 100)},
		},
		{
			Provider: "codex", PlanType: "plus", Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 100)},
		},
		// Antigravity paid: AI Ultra (weight 5) at 0% + AI Pro (weight 1) at 100% -> 100/6 = 16.7%
		{
			Provider: "antigravity", PlanType: "ultra", Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 0)},
		},
		{
			Provider: "antigravity", PlanType: "pro", Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 100)},
		},
	}

	entries := Compute(accounts)

	cl := availEntry(t, entries, "claude")
	if cl.RemainingPercent != 9.1 || cl.Accounts != 2 || len(cl.Tiers) != 2 {
		t.Fatalf("claude weighted = %+v, want 9.1%% with 2 tiers", cl)
	}
	if cl.Tiers[0].Tier != "ultra" || cl.Tiers[0].Label != "Ultra" || cl.Tiers[0].RemainingPercent != 0 || cl.Tiers[1].Tier != "pro" || cl.Tiers[1].RemainingPercent != 100 {
		t.Fatalf("claude tiers = %+v", cl.Tiers)
	}

	cx := availEntry(t, entries, "codex")
	if cx.RemainingPercent != 23.1 || cx.Accounts != 3 || len(cx.Tiers) != 3 {
		t.Fatalf("codex weighted = %+v, want 23.1%% with 3 tiers", cx)
	}
	if cx.Tiers[0].Label != "Pro" || cx.Tiers[1].Label != "Pro 100" || cx.Tiers[2].Label != "Plus" {
		t.Fatalf("codex tier labels = %+v", cx.Tiers)
	}

	ag := availEntry(t, entries, "antigravity_gemini")
	if ag.RemainingPercent != 16.7 || ag.Accounts != 2 || len(ag.Tiers) != 2 {
		t.Fatalf("antigravity weighted = %+v, want 16.7%% with 2 tiers", ag)
	}
	if ag.Tiers[0].Label != "AI Ultra" || ag.Tiers[1].Label != "AI Pro" {
		t.Fatalf("antigravity tier labels = %+v", ag.Tiers)
	}
}

func TestComputeDualWindowEdgeCasesAndJSONSerialization(t *testing.T) {
	// 1. Nearly depleted weekly caps effective remaining (no 100% cliff) while keeping short/weekly separate.
	cliff := Compute([]quotamonitor.AccountQuota{{
		Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusKnown,
		Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 100), availWin("weekly", 10080, 5)},
	}})
	cl := availEntry(t, cliff, "claude")
	if cl.RemainingPercent != 5 {
		t.Fatalf("cliff effective = %v, want 5", cl.RemainingPercent)
	}
	assertOptFloat(t, "cliff.short", cl.ShortRemainingPercent, fptr(100))
	assertOptFloat(t, "cliff.weekly", cl.WeeklyRemainingPercent, fptr(5))
	assertOptFloat(t, "cliff.tier.short", cl.Tiers[0].ShortRemainingPercent, fptr(100))
	assertOptFloat(t, "cliff.tier.weekly", cl.Tiers[0].WeeklyRemainingPercent, fptr(5))

	// 2. Short-limited (5h=0%) with healthy weekly (7d=90%): effective=0, short=0 (serialized!), weekly=90.
	shortLimited := Compute([]quotamonitor.AccountQuota{{
		Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusKnown,
		Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 0), availWin("weekly", 10080, 90)},
	}})
	sl := availEntry(t, shortLimited, "claude")
	if sl.RemainingPercent != 0 {
		t.Fatalf("shortLimited effective = %v, want 0", sl.RemainingPercent)
	}
	assertOptFloat(t, "shortLimited.short", sl.ShortRemainingPercent, fptr(0))
	assertOptFloat(t, "shortLimited.weekly", sl.WeeklyRemainingPercent, fptr(90))
	raw, err := json.Marshal(sl)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	if !strings.Contains(string(raw), `"short_remaining_percent":0`) || !strings.Contains(string(raw), `"weekly_remaining_percent":90`) {
		t.Fatalf("JSON must keep explicit 0 for short_remaining_percent: %s", raw)
	}

	// 3. Mixed fleet: one account has 5h+7d, one has 5h-only -> weekly averages only accounts that reported 7d,
	// and effective remaining matches min(short, weekly) so summary gauges match the tighter displayed window.
	mixed := Compute([]quotamonitor.AccountQuota{
		{Provider: "codex", PlanType: "plus", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 80), availWin("secondary", 10080, 40)}},
		{Provider: "codex", PlanType: "plus", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 60)}},
	})
	mx := availEntry(t, mixed, "codex")
	// short=(80+60)/2=70; weekly=40/1=40 -> effective min(70,40)=40.
	if mx.RemainingPercent != 40 {
		t.Fatalf("mixed effective = %v, want 40", mx.RemainingPercent)
	}
	assertOptFloat(t, "mixed.short", mx.ShortRemainingPercent, fptr(70))
	assertOptFloat(t, "mixed.weekly", mx.WeeklyRemainingPercent, fptr(40))
	assertOptFloat(t, "mixed.tier.short", mx.Tiers[0].ShortRemainingPercent, fptr(70))
	assertOptFloat(t, "mixed.tier.weekly", mx.Tiers[0].WeeklyRemainingPercent, fptr(40))

	// 3b. Complementary accounts across tiers (Max 0/90 + Pro 100/5): effective matches min(fleetShort, fleetWeekly).
	comp := Compute([]quotamonitor.AccountQuota{
		{Provider: "claude", PlanType: "max", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 0), availWin("weekly", 10080, 90)}},
		{Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 100), availWin("weekly", 10080, 5)}},
	})
	cp := availEntry(t, comp, "claude")
	// short = (0*5 + 100*1)/6 = 16.7, weekly = (90*5 + 5*1)/6 = 75.8 -> effective = 16.7.
	if cp.RemainingPercent != 16.7 {
		t.Fatalf("comp effective = %v, want 16.7", cp.RemainingPercent)
	}
	assertOptFloat(t, "comp.short", cp.ShortRemainingPercent, fptr(16.7))
	assertOptFloat(t, "comp.weekly", cp.WeeklyRemainingPercent, fptr(75.8))

	// 4. Single-window account omits the unmeasured field in JSON.
	single := Compute([]quotamonitor.AccountQuota{{
		Provider: "codex", Status: quotamonitor.StatusKnown,
		Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 75)},
	}})
	sn := availEntry(t, single, "codex")
	assertOptFloat(t, "single.short", sn.ShortRemainingPercent, fptr(75))
	assertOptFloat(t, "single.weekly", sn.WeeklyRemainingPercent, nil)
	rawSingle, _ := json.Marshal(sn)
	if strings.Contains(string(rawSingle), "weekly_remaining_percent") {
		t.Fatalf("single-window JSON must omit weekly_remaining_percent: %s", rawSingle)
	}

	// 5. Antigravity name fallback when WindowMinutes is omitted.
	rem80, rem30 := 80.0, 30.0
	agFallback := Compute([]quotamonitor.AccountQuota{{
		Provider: "antigravity", Status: quotamonitor.StatusKnown,
		Windows: []quotamonitor.QuotaWindow{
			{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem80},
			{Name: "Gemini Models / Weekly Limit Remaining", RemainingPercent: &rem30},
		},
	}})
	agf := availEntry(t, agFallback, "antigravity_gemini")
	if agf.RemainingPercent != 30 {
		t.Fatalf("agFallback effective = %v, want 30", agf.RemainingPercent)
	}
	assertOptFloat(t, "agFallback.short", agf.ShortRemainingPercent, fptr(80))
	assertOptFloat(t, "agFallback.weekly", agf.WeeklyRemainingPercent, fptr(30))
}

func TestComputeDynamicModelSetSplitAndMerge(t *testing.T) {
	fullCodex := []string{"gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.5-pro"}
	baseCodex := []string{"gpt-6.2-astra", "gpt-6.2-sol"}

	// 1. Codex Pro 200 has an exclusive model while Pro 100 & Plus share the base set -> auto-splits into 2 pools.
	split := Compute([]quotamonitor.AccountQuota{
		{Provider: "codex", PlanType: "pro_200", Models: fullCodex, Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 90), availWin("secondary", 10080, 80)}},
		{Provider: "codex", PlanType: "pro_100", Models: baseCodex, Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 50), availWin("secondary", 10080, 40)}},
		{Provider: "codex", PlanType: "plus", Models: baseCodex, Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 20), availWin("secondary", 10080, 10)}},
	})
	if len(split) != 2 {
		t.Fatalf("expected 2 split codex pools, got %d: %+v", len(split), split)
	}
	if split[0].Key != "codex" || split[0].Label != "GPT · Pro 200" || split[0].Accounts != 1 || split[0].RemainingPercent != 80 {
		t.Fatalf("pool[0] = %+v, want codex / GPT · Pro 200 / 1 / 80", split[0])
	}
	if !strings.HasPrefix(split[1].Key, "codex_pool_") || split[1].Label != "GPT · Pro 100/Plus" || split[1].Accounts != 2 {
		t.Fatalf("pool[1] = %+v, want codex_pool_* / GPT · Pro 100/Plus / 2", split[1])
	}

	// 2. When Pro 100 & Plus receive the same model catalog as Pro 200 (order-independent) -> auto-merges into 1 GPT pool.
	reordered := []string{"openai/gpt-6.5-pro", "gpt-6.2-sol", "GPT-6.2-ASTRA"}
	merged := Compute([]quotamonitor.AccountQuota{
		{Provider: "codex", PlanType: "pro_200", Models: fullCodex, Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 90), availWin("secondary", 10080, 80)}},
		{Provider: "codex", PlanType: "pro_100", Models: reordered, Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 50), availWin("secondary", 10080, 40)}},
	})
	if len(merged) != 1 || merged[0].Key != "codex" || merged[0].Label != "GPT" || merged[0].Accounts != 2 {
		t.Fatalf("expected 1 merged GPT pool, got %+v", merged)
	}

	// 3. Claude Max vs Pro with differing model sets -> auto-splits into Claude · Max and Claude · Pro.
	claudeSplit := Compute([]quotamonitor.AccountQuota{
		{Provider: "claude", PlanType: "max", Models: []string{"claude-opus-5.5", "claude-sonnet-5.5", "claude-haiku-5.5"}, Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 70)}},
		{Provider: "claude", PlanType: "pro", Models: []string{"claude-sonnet-5.5", "claude-haiku-5.5"}, Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 30)}},
	})
	if len(claudeSplit) != 2 || claudeSplit[0].Key != "claude" || claudeSplit[0].Label != "Claude · Max" || !strings.HasPrefix(claudeSplit[1].Key, "claude_pool_") || claudeSplit[1].Label != "Claude · Pro" {
		t.Fatalf("claudeSplit = %+v", claudeSplit)
	}

	// 4. Same plan with differing model sets disambiguates cleanly by model count.
	samePlan := Compute([]quotamonitor.AccountQuota{
		{Provider: "codex", PlanType: "plus", Models: fullCodex, Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 80)}},
		{Provider: "codex", PlanType: "plus", Models: baseCodex, Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 300, 40)}},
	})
	if len(samePlan) != 2 || samePlan[0].Label != "GPT · Plus (3)" || samePlan[1].Label != "GPT · Plus (2)" {
		t.Fatalf("samePlan disambiguation = %+v", samePlan)
	}

	// 5. Antigravity spanning 3 distinct model pools (Ultra full, Pro full, Free lite) emits 5 entries (Free lite omits Claude).
	ag3 := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "ultra", ModelTier: "full", Models: []string{"gemini-4-carbon", "gemini-4-neon", "gemini-4-hydrogen", "gemini-claude-opus-5.5"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 90), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 95)}},
		{Provider: "antigravity", PlanType: "pro", ModelTier: "full", Models: []string{"gemini-4-carbon", "gemini-4-hydrogen", "gemini-claude-sonnet-5.5"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 60), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 65)}},
		{Provider: "antigravity", PlanType: "free", ModelTier: "lite", Models: []string{"gemini-3.1-flash-image", "gemini-4-hydrogen"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 20), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 10)}},
	})
	if len(ag3) != 5 {
		t.Fatalf("expected 5 AG entries (2 paid pools x 2 families + 1 free Gemini-only), got %d: %+v", len(ag3), ag3)
	}
	if ag3[0].Key != "antigravity_gemini" || ag3[1].Key != "antigravity_claude" || ag3[1].Label != "AGY · Claude" {
		t.Fatalf("ag3 primary keys/labels = %+v, %+v", ag3[0], ag3[1])
	}
	if !strings.HasPrefix(ag3[2].Key, "antigravity_pool_") || !strings.HasSuffix(ag3[2].Key, "_gemini") || ag3[2].Label != "AGY (AI Pro) · Gemini" {
		t.Fatalf("ag3 mid pool gemini = %+v", ag3[2])
	}
	if ag3[4].Key != "antigravity_lite_gemini" || ag3[4].Label != "AGY (Free) · Gemini" {
		t.Fatalf("ag3 lite entry = %+v", ag3[4])
	}
	if ag3[0].ModelCount != 4 || ag3[2].ModelCount != 3 || ag3[4].ModelCount != 2 {
		t.Fatalf("ag3 model counts = [%d, %d, %d], want [4, 3, 2]", ag3[0].ModelCount, ag3[2].ModelCount, ag3[4].ModelCount)
	}

	// 6. Antigravity pools with identical tier mix (Ultra+Pro in both) disambiguate BOTH Pool 0 and Pool 1 by model count.
	agSameTiers := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "ultra", Models: []string{"gemini-4-carbon-high", "gemini-4-neon-xhigh", "claude-opus-5-5-high", "claude-sonnet-5-5-high"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 98), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100)}},
		{Provider: "antigravity", PlanType: "pro", Models: []string{"gemini-4-carbon-high", "gemini-4-neon-xhigh", "claude-opus-5-5-high", "claude-sonnet-5-5-high"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 92), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100)}},
		{Provider: "antigravity", PlanType: "ultra", Models: []string{"gemini-4-neon-xhigh", "gemini-4-hydrogen-xhigh", "claude-sonnet-5-5-high"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 70), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 80)}},
		{Provider: "antigravity", PlanType: "pro", Models: []string{"gemini-4-neon-xhigh", "gemini-4-hydrogen-xhigh", "claude-sonnet-5-5-high"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 60), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 50)}},
	})
	if len(agSameTiers) != 4 {
		t.Fatalf("expected 4 AG entries (2 pools x 2 families), got %d: %+v", len(agSameTiers), agSameTiers)
	}
	if agSameTiers[0].Key != "antigravity_gemini" || agSameTiers[0].Label != "AGY (AI Ultra/AI Pro (4)) · Gemini" || agSameTiers[0].ModelCount != 4 || agSameTiers[0].Accounts != 2 {
		t.Fatalf("agSameTiers pool[0] gemini = %+v", agSameTiers[0])
	}
	if !strings.HasPrefix(agSameTiers[2].Key, "antigravity_pool_") || agSameTiers[2].Label != "AGY (AI Ultra/AI Pro (3)) · Gemini" || agSameTiers[2].ModelCount != 3 || agSameTiers[2].Accounts != 2 {
		t.Fatalf("agSameTiers pool[1] gemini = %+v", agSameTiers[2])
	}

	// 7. ModelTier-only fallback must NOT emit a synthetic ModelCount (e.g. 1000).
	tierOnly := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "ultra", ModelTier: "full", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 90)}},
		{Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 50)}},
	})
	for _, e := range tierOnly {
		if e.ModelCount != 0 {
			t.Fatalf("tier-only entry %q leaked synthetic ModelCount=%d", e.Key, e.ModelCount)
		}
	}

	// 8. Non-frontier/retired model drift (staggered 3-hour CLIProxyAPI capability
	// refresh dropping retired claude-4.6 on one Trial account before its sibling)
	// must NOT split identical-tier Trial accounts AND must omit Claude availability.
	staggeredTrial := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "ultra", Models: []string{"gemini-3.1-flash-image", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon", "claude-opus-5-5-high", "claude-sonnet-5-5-high"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 100), availWin("Gemini Models / Weekly Limit Remaining", 10080, 60), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100), availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100)}},
		{Provider: "antigravity", PlanType: "pro", Models: []string{"gemini-3.1-flash-image", "gemini-4-hydrogen", "gemini-claude-opus-4.6", "gemini-claude-sonnet-4.6"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 100), availWin("Gemini Models / Weekly Limit Remaining", 10080, 0), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100), availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100)}},
		{Provider: "antigravity", PlanType: "pro", Models: []string{"gemini-3.1-flash-image", "gemini-4-hydrogen"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 100), availWin("Gemini Models / Weekly Limit Remaining", 10080, 0), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100), availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100)}},
	})
	if len(staggeredTrial) != 3 {
		t.Fatalf("staggered trial drift must stay 3 entries (Ultra gemini+claude, Trial gemini only), got %d: %+v", len(staggeredTrial), staggeredTrial)
	}
	trialGem := availEntry(t, staggeredTrial, "antigravity_lite_gemini")
	if trialGem.Label != "AGY (AI Pro Trial) · Gemini" || trialGem.Accounts != 2 || trialGem.RemainingPercent != 0 {
		t.Fatalf("staggered trial gemini = %+v, want 1 unified AI Pro Trial pool over 2 accounts", trialGem)
	}
	for _, e := range staggeredTrial {
		if e.Key == "antigravity_lite_claude" {
			t.Fatalf("trial accounts must not emit antigravity_lite_claude: %+v", e)
		}
	}

	// 8d. Trial account granted Gemini 4 Neon/Carbon (without Claude 5.5) splits
	// from Paid Pro (with Claude 5.5), labels itself "AI Pro Trial", and emits Gemini only.
	trialWithNeon := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "pro", Models: []string{"gemini-4-neon", "gemini-4-carbon", "gemini-4-hydrogen", "claude-opus-5-5-high", "claude-sonnet-5-5-high"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 90), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 80)}},
		{Provider: "antigravity", PlanType: "pro", Models: []string{"gemini-4-neon", "gemini-4-carbon", "gemini-4-hydrogen"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 50), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100)}},
	})
	if len(trialWithNeon) != 3 {
		t.Fatalf("paid Pro + Neon-enabled Trial should emit 3 entries (Paid gemini+claude, Trial gemini only), got %d: %+v", len(trialWithNeon), trialWithNeon)
	}
	if trialWithNeon[0].Key != "antigravity_gemini" || trialWithNeon[0].Accounts != 1 || trialWithNeon[1].Key != "antigravity_claude" || trialWithNeon[1].Accounts != 1 {
		t.Fatalf("paid Pro pool = %+v, %+v", trialWithNeon[0], trialWithNeon[1])
	}
	if !strings.HasSuffix(trialWithNeon[2].Key, "_gemini") || trialWithNeon[2].Label != "AGY (AI Pro Trial) · Gemini" || trialWithNeon[2].Accounts != 1 || trialWithNeon[2].RemainingPercent != 50 {
		t.Fatalf("Neon-enabled Trial pool = %+v, want AI Pro Trial Gemini-only at 50%%", trialWithNeon[2])
	}

	// 8e. Own paid AI Ultra (with Claude 5.5) + non-owner/family AI Ultra (Gemini-only,
	// without Claude 5.5) + AI Pro Trial (Lite) disambiguate semantically as
	// "AI Ultra" vs "AI Ultra (Gemini)" instead of appending "(6)"/"(4)", and omit
	// Claude entries on both non-owner Ultra and Trial.
	mixedUltra := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "ultra", Models: []string{"gemini-3.1-flash-image", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon", "gemini-claude-opus-5.5", "gemini-claude-sonnet-5.5"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 93), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100)}},
		{Provider: "antigravity", PlanType: "ultra", Models: []string{"gemini-3.1-flash-image", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 80), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100)}},
		{Provider: "antigravity", PlanType: "pro", Models: []string{"gemini-3.1-flash-image", "gemini-4-hydrogen"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 68), availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100)}},
	})
	if len(mixedUltra) != 4 {
		t.Fatalf("own Ultra + non-owner Ultra + Trial should emit 4 entries (own Ultra gemini+claude, non-owner Ultra gemini, Trial gemini), got %d: %+v", len(mixedUltra), mixedUltra)
	}
	if mixedUltra[0].Key != "antigravity_gemini" || mixedUltra[0].Label != "AGY · Gemini" || mixedUltra[1].Key != "antigravity_claude" || mixedUltra[1].Label != "AGY · Claude" {
		t.Fatalf("own Ultra entries = %+v, %+v", mixedUltra[0], mixedUltra[1])
	}
	if !strings.HasPrefix(mixedUltra[2].Key, "antigravity_pool_") || !strings.HasSuffix(mixedUltra[2].Key, "_gemini") || mixedUltra[2].Label != "AGY (AI Ultra (Gemini)) · Gemini" || mixedUltra[2].Accounts != 1 || mixedUltra[2].RemainingPercent != 80 {
		t.Fatalf("non-owner Ultra entry = %+v, want AGY (AI Ultra (Gemini)) · Gemini at 80%%", mixedUltra[2])
	}
	if mixedUltra[3].Key != "antigravity_lite_gemini" || mixedUltra[3].Label != "AGY (AI Pro Trial) · Gemini" || mixedUltra[3].Accounts != 1 || mixedUltra[3].RemainingPercent != 68 {
		t.Fatalf("Trial entry = %+v, want AGY (AI Pro Trial) · Gemini at 68%%", mixedUltra[3])
	}

	// 8b. Two AI Ultra accounts sharing the same frontier set but differing in
	// non-frontier models (e.g. staggered claude-4.6 removal) stay unified too.
	staggeredUltra := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "ultra", Models: []string{"gemini-3.1-flash-image", "gemini-4-argon", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon", "gemini-claude-opus-4.6", "gemini-claude-sonnet-4.6"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 100)}},
		{Provider: "antigravity", PlanType: "ultra", Models: []string{"gemini-3.1-flash-image", "gemini-4-argon", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 60)}},
	})
	if len(staggeredUltra) != 1 || staggeredUltra[0].Key != "antigravity_gemini" || staggeredUltra[0].Accounts != 2 || staggeredUltra[0].RemainingPercent != 80 {
		t.Fatalf("staggered ultra must stay unified, got %+v", staggeredUltra)
	}

	// 8c. All-Lite fleet (AI Pro Trial + Free) with differing non-frontier models
	// unifies into a single weighted Lite pool and preserves AI Pro Trial tier labeling.
	agAllLite := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "pro", Models: []string{"gemini-3.8-flash-high", "gemini-4-hydrogen-xhigh", "claude-opus-4-6-thinking"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 80)}},
		{Provider: "antigravity", PlanType: "free", Models: []string{"gemini-3.8-flash-high", "gemini-4-hydrogen-xhigh"}, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 40)}},
	})
	if len(agAllLite) != 1 || agAllLite[0].Key != "antigravity_gemini" || agAllLite[0].Accounts != 2 {
		t.Fatalf("all-Lite fleet should unify into 1 weighted entry, got %+v", agAllLite)
	}
	if len(agAllLite[0].Tiers) != 2 || agAllLite[0].Tiers[0].Label != "AI Pro Trial" || agAllLite[0].Tiers[1].Label != "Free" {
		t.Fatalf("all-Lite tiers = %+v, want [AI Pro Trial, Free]", agAllLite[0].Tiers)
	}

	// 9. Transient error in Pool 0 (AI Ultra) stays counted at 0% and never collapses Pool 1 (AI Pro Trial).
	fullModels := []string{"gemini-4-argon-high", "gemini-4-carbon-high", "claude-opus-5-5-high"}
	liteModels := []string{"gemini-3.8-flash-high", "gemini-4-hydrogen-xhigh"}
	transientErr := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "ultra", Models: fullModels, Status: quotamonitor.StatusError,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 95)}},
		{Provider: "antigravity", PlanType: "pro", Models: liteModels, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 50)}},
	})
	pool0Gem := availEntry(t, transientErr, "antigravity_gemini")
	if pool0Gem.Accounts != 1 || pool0Gem.RemainingPercent != 0 {
		t.Fatalf("Pool 0 error account must remain at 0%% over 1 account: %+v", pool0Gem)
	}
	pool1Gem := availEntry(t, transientErr, "antigravity_lite_gemini")
	if pool1Gem.Label != "AGY (AI Pro Trial) · Gemini" || pool1Gem.Accounts != 1 || pool1Gem.RemainingPercent != 50 {
		t.Fatalf("transient Pool 0 error collapsed split identity: %+v", transientErr)
	}

	// Explicitly disabling Pool 0 DOES collapse back to unified antigravity_gemini.
	disabledTrue := true
	disabledPool0 := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "ultra", Models: fullModels, Status: quotamonitor.StatusKnown,
			Operational: &quotamonitor.OperationalStatus{Disabled: &disabledTrue},
			Windows:     []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 95)}},
		{Provider: "antigravity", PlanType: "pro", Models: liteModels, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 50)}},
	})
	if len(disabledPool0) != 1 || disabledPool0[0].Key != "antigravity_gemini" {
		t.Fatalf("disabled Pool 0 should collapse to unified antigravity_gemini: %+v", disabledPool0)
	}

	// 10. Tier-only account (Models=nil, ModelTier="full") must attach to the exact Full pool, never create a phantom "ag:full" pool.
	mixedExactAndTier := Compute([]quotamonitor.AccountQuota{
		{Provider: "antigravity", PlanType: "ultra", Models: fullModels, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 90)}},
		{Provider: "antigravity", PlanType: "ultra", ModelTier: "full", Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 70)}},
		{Provider: "antigravity", PlanType: "pro", Models: liteModels, Status: quotamonitor.StatusKnown,
			Windows: []quotamonitor.QuotaWindow{availWin("Gemini Models / Five Hour Limit Remaining", 300, 50)}},
	})
	if len(mixedExactAndTier) != 2 {
		t.Fatalf("expected 2 pools (not phantom ag:full), got %d: %+v", len(mixedExactAndTier), mixedExactAndTier)
	}
	if mixedExactAndTier[0].Key != "antigravity_gemini" || mixedExactAndTier[0].Accounts != 2 || mixedExactAndTier[0].ModelCount != 3 {
		t.Fatalf("full pool = %+v, want antigravity_gemini accounts=2 model_count=3", mixedExactAndTier[0])
	}
	if mixedExactAndTier[1].Key != "antigravity_lite_gemini" || mixedExactAndTier[1].Accounts != 1 || mixedExactAndTier[1].ModelCount != 2 {
		t.Fatalf("lite pool = %+v, want antigravity_lite_gemini accounts=1 model_count=2", mixedExactAndTier[1])
	}
}

func TestComputeAntigravitySiblingExhaustionKeepsHealthyFamily(t *testing.T) {
	yes := true

	t.Run("gemini weekly exhaustion keeps healthy claude family in count on paid pool and omits claude on lite pool", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{
			{
				Provider: "antigravity", PlanType: "ultra", ModelTier: "full", Status: quotamonitor.StatusKnown,
				Operational: &quotamonitor.OperationalStatus{Unavailable: &yes, Status: "error"},
				Windows: []quotamonitor.QuotaWindow{
					availWin("Gemini Models / Five Hour Limit Remaining", 300, 98),
					availWin("Gemini Models / Weekly Limit Remaining", 10080, 0),
					availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100),
					availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100),
				},
			},
			{
				Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown,
				Windows: []quotamonitor.QuotaWindow{
					availWin("Gemini Models / Five Hour Limit Remaining", 300, 99),
					availWin("Gemini Models / Weekly Limit Remaining", 10080, 16),
					availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100),
					availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100),
				},
			},
			{
				Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown,
				Windows: []quotamonitor.QuotaWindow{
					availWin("Gemini Models / Five Hour Limit Remaining", 300, 60),
					availWin("Gemini Models / Weekly Limit Remaining", 10080, 38),
					availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100),
					availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100),
				},
			},
			{
				// Account-level unavailable=true triggered by Gemini weekly exhaustion on Trial/Lite.
				Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown,
				Operational: &quotamonitor.OperationalStatus{Unavailable: &yes, Status: "error"},
				Windows: []quotamonitor.QuotaWindow{
					availWin("Gemini Models / Five Hour Limit Remaining", 300, 89),
					availWin("Gemini Models / Weekly Limit Remaining", 10080, 0),
					availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100),
					availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100),
				},
			},
		}
		entries := Compute(accounts)
		// Paid Ultra pool: Gemini is 0% (weekly exhausted), Claude stays 100% despite account Unavailable.
		ug := availEntry(t, entries, "antigravity_gemini")
		if ug.Accounts != 1 || ug.RemainingPercent != 0 {
			t.Fatalf("antigravity_gemini = %+v, want 1 account and 0%%", ug)
		}
		uc := availEntry(t, entries, "antigravity_claude")
		if uc.Accounts != 1 || uc.RemainingPercent != 100 {
			t.Fatalf("antigravity_claude = %+v, want 1 account and 100%%", uc)
		}
		assertOptFloat(t, "full_claude.short", uc.ShortRemainingPercent, fptr(100))
		assertOptFloat(t, "full_claude.weekly", uc.WeeklyRemainingPercent, fptr(100))

		// Trial/Lite pool: all 3 accounts count in Gemini, and Claude is omitted (unsupported on Trial).
		lg := availEntry(t, entries, "antigravity_lite_gemini")
		if lg.Accounts != 3 || lg.RemainingPercent != 18 {
			t.Fatalf("antigravity_lite_gemini = %+v, want 3 accounts and 18%%", lg)
		}
		assertOptFloat(t, "lite_gemini.short", lg.ShortRemainingPercent, fptr(53))
		assertOptFloat(t, "lite_gemini.weekly", lg.WeeklyRemainingPercent, fptr(18))

		for _, e := range entries {
			if e.Key == "antigravity_lite_claude" {
				t.Fatalf("lite/trial pool must omit antigravity_lite_claude: %+v", e)
			}
		}
	})

	t.Run("claude exhaustion keeps healthy gemini family in count", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{{
			Provider: "antigravity", Status: quotamonitor.StatusKnown,
			Operational: &quotamonitor.OperationalStatus{Unavailable: &yes, Status: "error"},
			Windows: []quotamonitor.QuotaWindow{
				availWin("Gemini Models / Five Hour Limit Remaining", 300, 80),
				availWin("Gemini Models / Weekly Limit Remaining", 10080, 70),
				availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 50),
				availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 0),
			},
		}}
		entries := Compute(accounts)
		g := availEntry(t, entries, "antigravity_gemini")
		if g.Accounts != 1 || g.RemainingPercent != 70 {
			t.Fatalf("antigravity_gemini = %+v, want 1 account and 70%%", g)
		}
		c := availEntry(t, entries, "antigravity_claude")
		if c.Accounts != 1 || c.RemainingPercent != 0 {
			t.Fatalf("antigravity_claude = %+v, want 1 account and 0%%", c)
		}
	})

	t.Run("unavailable without any exhausted family window counts both families at zero", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{{
			Provider: "antigravity", Status: quotamonitor.StatusKnown,
			Operational: &quotamonitor.OperationalStatus{Unavailable: &yes, Status: "error"},
			Windows: []quotamonitor.QuotaWindow{
				availWin("Gemini Models / Five Hour Limit Remaining", 300, 80),
				availWin("Claude and GPT models / Five Hour Limit Remaining", 300, 100),
				availWin("other-surface / daily", 1440, 0),
			},
		}}
		got := Compute(accounts)
		g := availEntry(t, got, "antigravity_gemini")
		c := availEntry(t, got, "antigravity_claude")
		if g.Accounts != 1 || g.RemainingPercent != 0 || c.Accounts != 1 || c.RemainingPercent != 0 {
			t.Fatalf("non-quota unavailable account must stay counted at 0%% in both families: %+v", got)
		}
	})

	t.Run("status error or auth error counts both families at zero without leaking stale sibling quota", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			status    quotamonitor.Status
			errorKind string
		}{
			{"status_error", quotamonitor.StatusError, "active"},
			{"stale_auth_error", quotamonitor.StatusStale, "auth"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				accounts := []quotamonitor.AccountQuota{{
					Provider: "antigravity", Status: tc.status, ErrorKind: tc.errorKind,
					Operational: &quotamonitor.OperationalStatus{Unavailable: &yes, Status: "error"},
					Windows: []quotamonitor.QuotaWindow{
						availWin("Gemini Models / Weekly Limit Remaining", 10080, 0),
						availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100),
					},
				}}
				entries := Compute(accounts)
				g := availEntry(t, entries, "antigravity_gemini")
				c := availEntry(t, entries, "antigravity_claude")
				if g.Accounts != 1 || g.RemainingPercent != 0 || c.Accounts != 1 || c.RemainingPercent != 0 {
					t.Fatalf("want both families counted at 0%%, got %+v", entries)
				}
			})
		}
	})

	t.Run("disabled account is excluded even with exhausted family", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{{
			Provider: "antigravity", Status: quotamonitor.StatusKnown,
			Operational: &quotamonitor.OperationalStatus{Disabled: &yes, Unavailable: &yes},
			Windows: []quotamonitor.QuotaWindow{
				availWin("Gemini Models / Weekly Limit Remaining", 10080, 0),
				availWin("Claude and GPT models / Weekly Limit Remaining", 10080, 100),
			},
		}}
		if got := Compute(accounts); len(got) != 0 {
			t.Fatalf("disabled account should be excluded: %+v", got)
		}
	})
}

func availWinAt(name string, minutes int, remaining float64, resetAt time.Time) quotamonitor.QuotaWindow {
	w := availWin(name, minutes, remaining)
	w.ResetAt = &resetAt
	return w
}

func TestComputeAntigravityOperationalQuotaExhaustionWithSubPercentResidual(t *testing.T) {
	yes := true
	gemReset1 := time.Date(2026, 12, 3, 7, 5, 43, 0, time.UTC)
	gemReset2 := time.Date(2026, 12, 3, 7, 4, 47, 0, time.UTC)
	gemReset3 := time.Date(2026, 12, 3, 7, 3, 10, 0, time.UTC)
	shortReset := time.Date(2026, 11, 30, 7, 0, 28, 0, time.UTC)
	claudeReset := time.Date(2026, 12, 7, 3, 35, 24, 0, time.UTC)

	make429 := func(model string, reset time.Time) string {
		return `{"error":{"code":429,"message":"Individual quota reached.","status":"RESOURCE_EXHAUSTED","details":[{"reason":"QUOTA_EXHAUSTED","metadata":{"model":"` + model + `","quotaResetTimeStamp":"` + reset.Format(time.RFC3339) + `"}}]}}`
	}

	t.Run("three AI Pro Trial accounts with sub-percent residual all count and clamp exhausted weekly", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{
			{
				Provider: "antigravity", PlanType: "ultra", ModelTier: "full", Status: quotamonitor.StatusKnown,
				Windows: []quotamonitor.QuotaWindow{
					availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 96.1, shortReset),
					availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 66.7, gemReset1),
					availWinAt("Claude and GPT models / Five Hour Limit Remaining", 300, 100, shortReset),
					availWinAt("Claude and GPT models / Weekly Limit Remaining", 10080, 100, claudeReset),
				},
			},
			{
				Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown,
				Operational: &quotamonitor.OperationalStatus{
					Unavailable:    &yes,
					Status:         "error",
					StatusMessage:  make429("gemini-4-hydrogen-xhigh", gemReset1),
					NextRetryAfter: &gemReset1,
				},
				Windows: []quotamonitor.QuotaWindow{
					availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 96.5, shortReset),
					availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 0.656, gemReset1),
					availWinAt("Claude and GPT models / Five Hour Limit Remaining", 300, 100, shortReset),
					availWinAt("Claude and GPT models / Weekly Limit Remaining", 10080, 100, claudeReset),
				},
			},
			{
				Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown,
				Operational: &quotamonitor.OperationalStatus{
					Unavailable:    &yes,
					Status:         "error",
					StatusMessage:  make429("gemini-4-hydrogen-xhigh", gemReset2),
					NextRetryAfter: &gemReset2,
				},
				Windows: []quotamonitor.QuotaWindow{
					availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 97.8, shortReset),
					availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 0.538, gemReset2),
					availWinAt("Claude and GPT models / Five Hour Limit Remaining", 300, 100, shortReset),
					availWinAt("Claude and GPT models / Weekly Limit Remaining", 10080, 100, claudeReset),
				},
			},
			{
				Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown,
				Operational: &quotamonitor.OperationalStatus{
					Unavailable:    &yes,
					Status:         "error",
					StatusMessage:  make429("gemini-4-hydrogen-xhigh", gemReset3),
					NextRetryAfter: &gemReset3,
				},
				Windows: []quotamonitor.QuotaWindow{
					availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 99.4, shortReset),
					availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 0, gemReset3),
					availWinAt("Claude and GPT models / Five Hour Limit Remaining", 300, 100, shortReset),
					availWinAt("Claude and GPT models / Weekly Limit Remaining", 10080, 100, claudeReset),
				},
			},
		}

		entries := Compute(accounts)
		lg := availEntry(t, entries, "antigravity_lite_gemini")
		if lg.Accounts != 3 || lg.RemainingPercent != 0 {
			t.Fatalf("antigravity_lite_gemini = %+v, want 3 accounts and 0%%", lg)
		}
		assertOptFloat(t, "lite_gemini.short", lg.ShortRemainingPercent, fptr(0))
		assertOptFloat(t, "lite_gemini.weekly", lg.WeeklyRemainingPercent, fptr(0))

		// Trial/Lite accounts no longer emit Claude availability.
		for _, e := range entries {
			if e.Key == "antigravity_lite_claude" {
				t.Fatalf("trial/lite pool must omit antigravity_lite_claude: %+v", e)
			}
		}

		// Compute must not mutate caller windows.
		if accounts[1].Windows[1].LimitReached != nil {
			t.Fatalf("Compute mutated input window LimitReached: %+v", accounts[1].Windows[1])
		}
	})

	t.Run("short-window 429 clamps only 5h and preserves weekly", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{{
			Provider: "antigravity", Status: quotamonitor.StatusKnown,
			Operational: &quotamonitor.OperationalStatus{
				Unavailable:   &yes,
				Status:        "error",
				StatusMessage: make429("gemini-4-hydrogen-xhigh", shortReset),
			},
			Windows: []quotamonitor.QuotaWindow{
				availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 0.4, shortReset),
				availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 40, gemReset1),
				availWinAt("Claude and GPT models / Weekly Limit Remaining", 10080, 100, claudeReset),
			},
		}}
		entries := Compute(accounts)
		g := availEntry(t, entries, "antigravity_gemini")
		if g.Accounts != 1 || g.RemainingPercent != 0 {
			t.Fatalf("antigravity_gemini = %+v, want 1 account and 0%% effective", g)
		}
		assertOptFloat(t, "gemini.short", g.ShortRemainingPercent, fptr(0))
		assertOptFloat(t, "gemini.weekly", g.WeeklyRemainingPercent, fptr(40))
	})

	t.Run("gemini-claude 429 clamps claude family without affecting gemini", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{{
			Provider: "antigravity", Status: quotamonitor.StatusKnown,
			Operational: &quotamonitor.OperationalStatus{
				Unavailable:   &yes,
				Status:        "error",
				StatusMessage: make429("gemini-claude-opus-4.6", claudeReset),
			},
			Windows: []quotamonitor.QuotaWindow{
				availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 90, shortReset),
				availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 80, gemReset1),
				availWinAt("Claude and GPT models / Five Hour Limit Remaining", 300, 95, shortReset),
				availWinAt("Claude and GPT models / Weekly Limit Remaining", 10080, 0.5, claudeReset),
			},
		}}
		entries := Compute(accounts)
		g := availEntry(t, entries, "antigravity_gemini")
		if g.Accounts != 1 || g.RemainingPercent != 80 {
			t.Fatalf("antigravity_gemini = %+v, want 1 account and 80%%", g)
		}
		c := availEntry(t, entries, "antigravity_claude")
		if c.Accounts != 1 || c.RemainingPercent != 0 {
			t.Fatalf("antigravity_claude = %+v, want 1 account and 0%%", c)
		}
		assertOptFloat(t, "claude.short", c.ShortRemainingPercent, fptr(0))
		assertOptFloat(t, "claude.weekly", c.WeeklyRemainingPercent, fptr(0))
	})

	t.Run("transient 429 with healthy windows keeps account without clamping", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{{
			Provider: "antigravity", Status: quotamonitor.StatusKnown,
			Operational: &quotamonitor.OperationalStatus{
				Unavailable:   &yes,
				Status:        "error",
				StatusMessage: make429("gemini-4-hydrogen-xhigh", gemReset1),
			},
			Windows: []quotamonitor.QuotaWindow{
				availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 80, shortReset),
				availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 60, gemReset1),
				availWinAt("Claude and GPT models / Weekly Limit Remaining", 10080, 100, claudeReset),
			},
		}}
		entries := Compute(accounts)
		g := availEntry(t, entries, "antigravity_gemini")
		if g.Accounts != 1 || g.RemainingPercent != 60 {
			t.Fatalf("healthy windows must not be clamped on transient 429: %+v", g)
		}
	})

	t.Run("auth failure unavailable without exhausted window counts at zero in both families", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{{
			Provider: "antigravity", Status: quotamonitor.StatusKnown,
			Operational: &quotamonitor.OperationalStatus{
				Unavailable:   &yes,
				Status:        "error",
				StatusMessage: `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"invalid credentials"}}`,
			},
			Windows: []quotamonitor.QuotaWindow{
				availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 0.5, gemReset1),
				availWinAt("Claude and GPT models / Weekly Limit Remaining", 10080, 100, claudeReset),
			},
		}}
		got := Compute(accounts)
		g := availEntry(t, got, "antigravity_gemini")
		c := availEntry(t, got, "antigravity_claude")
		if g.Accounts != 1 || g.RemainingPercent != 0 || c.Accounts != 1 || c.RemainingPercent != 0 {
			t.Fatalf("401 unavailable account must count as 0%% in both families: %+v", got)
		}
	})

	t.Run("stable denominator invariant: 0/100/100 and error/100/100 both keep 3 accounts at 66.7%", func(t *testing.T) {
		cases := []struct {
			name     string
			accounts []quotamonitor.AccountQuota
		}{
			{
				name: "exhausted plus two full",
				accounts: []quotamonitor.AccountQuota{
					{Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 0), availWin("weekly", 10080, 0)}},
					{Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 100), availWin("weekly", 10080, 100)}},
					{Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 100), availWin("weekly", 10080, 100)}},
				},
			},
			{
				name: "windowless error account plus two full",
				accounts: []quotamonitor.AccountQuota{
					{Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusError, ErrorKind: "auth"},
					{Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 100), availWin("weekly", 10080, 100)}},
					{Provider: "claude", PlanType: "pro", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 100), availWin("weekly", 10080, 100)}},
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := availEntry(t, Compute(tc.accounts), "claude")
				if got.Accounts != 3 || got.RemainingPercent != 66.7 {
					t.Fatalf("claude = %+v, want 3 accounts at 66.7%%", got)
				}
				assertOptFloat(t, "short", got.ShortRemainingPercent, fptr(66.7))
				assertOptFloat(t, "weekly", got.WeeklyRemainingPercent, fptr(66.7))
				if len(got.Tiers) != 1 || got.Tiers[0].Accounts != 3 || got.Tiers[0].RemainingPercent != 66.7 {
					t.Fatalf("tier = %+v, want 3 accounts at 66.7%%", got.Tiers)
				}
			})
		}
	})

	t.Run("codex weekly-only pool with windowless error keeps 2 accounts without fabricating 5h", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{
			{Provider: "codex", PlanType: "pro_100", Status: quotamonitor.StatusError},
			{Provider: "codex", PlanType: "pro_100", Status: quotamonitor.StatusKnown, Windows: []quotamonitor.QuotaWindow{availWin("primary", 10080, 100)}},
		}
		got := availEntry(t, Compute(accounts), "codex")
		if got.Accounts != 2 || got.RemainingPercent != 50 {
			t.Fatalf("codex = %+v, want 2 accounts at 50%%", got)
		}
		assertOptFloat(t, "codex.short", got.ShortRemainingPercent, nil)
		assertOptFloat(t, "codex.weekly", got.WeeklyRemainingPercent, fptr(50))
	})

	t.Run("gemini-only error account does not invent phantom claude family entry", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{{
			Provider: "antigravity", Status: quotamonitor.StatusError,
			Windows: []quotamonitor.QuotaWindow{
				availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 0, gemReset1),
			},
		}}
		got := Compute(accounts)
		if len(got) != 1 || got[0].Key != "antigravity_gemini" || got[0].Accounts != 1 || got[0].RemainingPercent != 0 {
			t.Fatalf("gemini-only error account should only count in gemini family: %+v", got)
		}
	})

	t.Run("sub-1% weekly dust zeroes 5h even after restart before first 429", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{
			{
				Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown,
				Windows: []quotamonitor.QuotaWindow{
					availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 96.5, shortReset),
					availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 0.656, gemReset1),
				},
			},
			{
				Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown,
				Windows: []quotamonitor.QuotaWindow{
					availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 97.8, shortReset),
					availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 0.538, gemReset2),
				},
			},
			{
				Provider: "antigravity", PlanType: "pro", ModelTier: "lite", Status: quotamonitor.StatusKnown,
				Windows: []quotamonitor.QuotaWindow{
					availWinAt("Gemini Models / Five Hour Limit Remaining", 300, 99.4, shortReset),
					availWinAt("Gemini Models / Weekly Limit Remaining", 10080, 0, gemReset3),
				},
			},
		}
		got := availEntry(t, Compute(accounts), "antigravity_gemini")
		if got.Accounts != 3 {
			t.Fatalf("accounts = %d, want 3", got.Accounts)
		}
		assertOptFloat(t, "short", got.ShortRemainingPercent, fptr(0))
		assertOptFloat(t, "weekly", got.WeeklyRemainingPercent, fptr(0.4))
	})

	t.Run("claude single-family operational 429 with dust remaining counts at zero", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{
			{
				Provider: "claude", Status: quotamonitor.StatusKnown,
				Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 100)},
			},
			{
				Provider: "claude", Status: quotamonitor.StatusKnown,
				Operational: &quotamonitor.OperationalStatus{
					Unavailable:   &yes,
					Status:        "error",
					StatusMessage: `{"error":{"type":"rate_limit_error","message":"Too many requests"}}`,
				},
				Windows: []quotamonitor.QuotaWindow{availWin("five-hour", 300, 0.4)},
			},
		}
		got := availEntry(t, Compute(accounts), "claude")
		if got.Accounts != 2 || got.RemainingPercent != 50 {
			t.Fatalf("claude = %+v, want 2 accounts and 50%%", got)
		}
	})
}

func TestComputeMistralMonthlyAvailability(t *testing.T) {
	a := quotamonitor.AccountQuota{AccountKey: "m1", Provider: "mistral-vibe", PlanType: "edu", Status: quotamonitor.StatusKnown,
		Windows: []quotamonitor.QuotaWindow{availWin("monthly", 43200, 87.5)}}
	e := availEntry(t, Compute([]quotamonitor.AccountQuota{a}), "mistral")
	if e.Label != "Mistral" || e.RemainingPercent != 87.5 || e.Accounts != 1 || e.ShortRemainingPercent != nil || e.WeeklyRemainingPercent != nil {
		t.Fatalf("entry %+v", e)
	}
	if len(e.Tiers) != 1 || e.Tiers[0].Label != "Student" {
		t.Fatalf("tiers %+v", e.Tiers)
	}
	for _, x := range Compute(nil) {
		if x.Key == "mistral" {
			t.Fatal("no mistral entry without a mistral account")
		}
	}
}

func TestMistralAPIBudgetDoesNotDriveAvailability(t *testing.T) {
	zero := 0.0
	a := quotamonitor.AccountQuota{AccountKey: "m1", Provider: "mistral-vibe", Status: quotamonitor.StatusKnown,
		Windows: []quotamonitor.QuotaWindow{availWin("monthly", 43200, 60), {Name: "api-monthly", RemainingPercent: &zero}}}
	if e := availEntry(t, Compute([]quotamonitor.AccountQuota{a}), "mistral"); e.RemainingPercent != 60 {
		t.Fatalf("entry %+v", e)
	}
}
