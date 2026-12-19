package availability

import (
	"fmt"
	"reflect"
	"sort"
	"testing"

	quotamonitor "quota-monitor/internal/quota"
)

func acct(provider, plan, tier string, models ...string) quotamonitor.AccountQuota {
	return quotamonitor.AccountQuota{Provider: provider, PlanType: plan, ModelTier: tier, Models: models, Status: quotamonitor.StatusKnown}
}

// poolGroups assigns AccountKey a0..aN and returns the account indexes grouped
// by pool key, each group sorted and the groups ordered by first index.
func poolGroups(t *testing.T, accounts []quotamonitor.AccountQuota) [][]int {
	t.Helper()
	for i := range accounts {
		accounts[i].AccountKey = fmt.Sprintf("a%d", i)
	}
	keys := AccountPoolKeys(accounts)
	byUnit := map[string][]int{}
	for i, a := range accounts {
		if unit, ok := keys[a.AccountKey]; ok {
			byUnit[unit] = append(byUnit[unit], i)
		}
	}
	groups := make([][]int, 0, len(byUnit))
	for _, g := range byUnit {
		sort.Ints(g)
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i][0] < groups[j][0] })
	return groups
}

func TestAccountPoolKeysPartitionsByModelSet(t *testing.T) {
	fullCodex := []string{"gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.5-pro"}
	baseCodex := []string{"gpt-6.2-astra", "gpt-6.2-sol"}
	agFull := []string{"gemini-4-argon-high", "gemini-4-carbon-high", "claude-opus-5-5-high"}
	agLite := []string{"gemini-3.8-flash-high", "gemini-4-hydrogen-xhigh"}
	disabled := true

	cases := []struct {
		name     string
		accounts []quotamonitor.AccountQuota
		want     [][]int
	}{
		{"codex exclusive model splits", []quotamonitor.AccountQuota{
			acct("codex", "pro_200", "", fullCodex...), acct("codex", "pro_100", "", baseCodex...), acct("codex", "plus", "", baseCodex...),
		}, [][]int{{0}, {1, 2}}},
		{"codex same catalog merges regardless of order and prefix", []quotamonitor.AccountQuota{
			acct("codex", "pro_200", "", fullCodex...), acct("codex", "pro_100", "", "openai/gpt-6.5-pro", "gpt-6.2-sol", "GPT-6.2-ASTRA"),
		}, [][]int{{0, 1}}},
		{"claude differing model sets split", []quotamonitor.AccountQuota{
			acct("claude", "max", "", "claude-opus-5.5", "claude-sonnet-5.5", "claude-haiku-5.5"), acct("claude", "pro", "", "claude-sonnet-5.5", "claude-haiku-5.5"),
		}, [][]int{{0}, {1}}},
		{"same plan differing models split", []quotamonitor.AccountQuota{
			acct("codex", "plus", "", fullCodex...), acct("codex", "plus", "", baseCodex...),
		}, [][]int{{0}, {1}}},
		{"antigravity three model pools", []quotamonitor.AccountQuota{
			acct("antigravity", "ultra", "full", "gemini-4-carbon", "gemini-4-neon", "gemini-4-hydrogen", "gemini-claude-opus-5.5"),
			acct("antigravity", "pro", "full", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-claude-sonnet-5.5"),
			acct("antigravity", "free", "lite", "gemini-3.1-flash-image", "gemini-4-hydrogen"),
		}, [][]int{{0}, {1}, {2}}},
		{"antigravity identical tier mix splits by model set", []quotamonitor.AccountQuota{
			acct("antigravity", "ultra", "", "gemini-4-carbon-high", "gemini-4-neon-xhigh", "claude-opus-5-5-high", "claude-sonnet-5-5-high"),
			acct("antigravity", "pro", "", "gemini-4-carbon-high", "gemini-4-neon-xhigh", "claude-opus-5-5-high", "claude-sonnet-5-5-high"),
			acct("antigravity", "ultra", "", "gemini-4-neon-xhigh", "gemini-4-hydrogen-xhigh", "claude-sonnet-5-5-high"),
			acct("antigravity", "pro", "", "gemini-4-neon-xhigh", "gemini-4-hydrogen-xhigh", "claude-sonnet-5-5-high"),
		}, [][]int{{0, 1}, {2, 3}}},
		{"retired model drift keeps trial accounts together", []quotamonitor.AccountQuota{
			acct("antigravity", "ultra", "", "gemini-3.1-flash-image", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon", "claude-opus-5-5-high", "claude-sonnet-5-5-high"),
			acct("antigravity", "pro", "", "gemini-3.1-flash-image", "gemini-4-hydrogen", "gemini-claude-opus-4.6", "gemini-claude-sonnet-4.6"),
			acct("antigravity", "pro", "", "gemini-3.1-flash-image", "gemini-4-hydrogen"),
		}, [][]int{{0}, {1, 2}}},
		{"trial with neon splits from paid pro", []quotamonitor.AccountQuota{
			acct("antigravity", "pro", "", "gemini-4-neon", "gemini-4-carbon", "gemini-4-hydrogen", "claude-opus-5-5-high", "claude-sonnet-5-5-high"),
			acct("antigravity", "pro", "", "gemini-4-neon", "gemini-4-carbon", "gemini-4-hydrogen"),
		}, [][]int{{0}, {1}}},
		{"own ultra, gemini-only ultra and trial", []quotamonitor.AccountQuota{
			acct("antigravity", "ultra", "", "gemini-3.1-flash-image", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon", "gemini-claude-opus-5.5", "gemini-claude-sonnet-5.5"),
			acct("antigravity", "ultra", "", "gemini-3.1-flash-image", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon"),
			acct("antigravity", "pro", "", "gemini-3.1-flash-image", "gemini-4-hydrogen"),
		}, [][]int{{0}, {1}, {2}}},
		{"non-frontier drift keeps ultra accounts together", []quotamonitor.AccountQuota{
			acct("antigravity", "ultra", "", "gemini-3.1-flash-image", "gemini-4-argon", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon", "gemini-claude-opus-4.6", "gemini-claude-sonnet-4.6"),
			acct("antigravity", "ultra", "", "gemini-3.1-flash-image", "gemini-4-argon", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon"),
		}, [][]int{{0, 1}}},
		{"all-lite fleet unifies", []quotamonitor.AccountQuota{
			acct("antigravity", "pro", "", "gemini-3.8-flash-high", "gemini-4-hydrogen-xhigh", "claude-opus-4-6-thinking"),
			acct("antigravity", "free", "", "gemini-3.8-flash-high", "gemini-4-hydrogen-xhigh"),
		}, [][]int{{0, 1}}},
		{"error account keeps its pool", []quotamonitor.AccountQuota{
			{Provider: "antigravity", PlanType: "ultra", Models: agFull, Status: quotamonitor.StatusError},
			acct("antigravity", "pro", "", agLite...),
		}, [][]int{{0}, {1}}},
		{"tier-only account attaches to exact full pool", []quotamonitor.AccountQuota{
			acct("antigravity", "ultra", "", agFull...), acct("antigravity", "ultra", "full"), acct("antigravity", "pro", "", agLite...),
		}, [][]int{{0, 1}, {2}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := poolGroups(t, tc.accounts); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("pool groups = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("disabled account collapses the split", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{
			{Provider: "antigravity", PlanType: "ultra", Models: agFull, Status: quotamonitor.StatusKnown, Operational: &quotamonitor.OperationalStatus{Disabled: &disabled}},
			acct("antigravity", "pro", "", agLite...),
		}
		poolGroups(t, accounts)
		if got := AccountPoolKeys(accounts)["a1"]; got != "antigravity" {
			t.Fatalf("remaining account unit = %q, want unsplit antigravity", got)
		}
	})

	t.Run("single pool uses the provider key", func(t *testing.T) {
		accounts := []quotamonitor.AccountQuota{acct("claude", "max", ""), acct("claude", "pro", "")}
		poolGroups(t, accounts)
		keys := AccountPoolKeys(accounts)
		if keys["a0"] != "claude" || keys["a1"] != "claude" {
			t.Fatalf("keys = %v, want both claude", keys)
		}
	})

	t.Run("empty input and missing account keys", func(t *testing.T) {
		if got := AccountPoolKeys(nil); len(got) != 0 {
			t.Fatalf("nil input = %v", got)
		}
		if got := AccountPoolKeys([]quotamonitor.AccountQuota{acct("codex", "plus", "")}); len(got) != 0 {
			t.Fatalf("account without AccountKey must be skipped: %v", got)
		}
	})
}

func TestAntigravitySubscriptionRank(t *testing.T) {
	for want, plan := range []string{"ultra", "ultra-lite", "pro", "plus", "standard", "free"} {
		if got := tierRank("antigravity", plan); got != want {
			t.Errorf("rank(%s) = %d, want %d", plan, got, want)
		}
	}
}
