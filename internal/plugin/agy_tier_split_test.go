package plugin

import (
	"context"
	"net/http"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"quota-monitor/internal/availability"
	quotamonitor "quota-monitor/internal/quota"
)

func TestAntigravityModelTierCollectionAndSanitization(t *testing.T) {
	reset(t)
	var failModels atomic.Bool
	configureTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/management/auth-files":
			_, _ = w.Write([]byte(`{"files":[
				{"name":"ag-ultra.json","provider":"antigravity","auth_index":"1","account":"ultra@example.com"},
				{"name":"ag-pro.json","provider":"antigravity","auth_index":"2","account":"pro@example.com"}
			]}`))
		case "/management/auth-files/models":
			if failModels.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			switch r.URL.Query().Get("name") {
			case "ag-ultra.json":
				_, _ = w.Write([]byte(`{"models":[{"id":"gemini-3.8-flash"},{"id":"gemini-4-argon"},{"id":"gemini-claude-opus-5.5"}]}`))
			case "ag-pro.json":
				_, _ = w.Write([]byte(`{"models":[{"id":"gemini-3.8-flash"},{"id":"gemini-claude-opus-4.6"}]}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case "/management/api-call":
			_, _ = w.Write([]byte(`{"status_code":200,"body":"{\"groups\":[{\"displayName\":\"Gemini Models\",\"buckets\":[{\"displayName\":\"Five Hour Limit Remaining\",\"bucketId\":\"gemini-5h\",\"window\":\"5h\",\"remainingFraction\":0.95}]},{\"displayName\":\"Claude and GPT models\",\"buckets\":[{\"displayName\":\"Five Hour Limit Remaining\",\"bucketId\":\"3p-5h\",\"window\":\"5h\",\"remainingFraction\":0.8}]}]}"}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})

	first := collectAccounts(context.Background(), true)
	if first.err != nil || len(first.accounts) != 2 {
		t.Fatalf("first collect: len=%d err=%v", len(first.accounts), first.err)
	}
	byAcc := map[string]quotamonitor.AccountQuota{}
	for _, a := range first.accounts {
		byAcc[a.Account] = a
	}
	if byAcc["ultra@example.com"].ModelTier != quotamonitor.AntigravityTierFull {
		t.Fatalf("ultra model_tier = %q, want full", byAcc["ultra@example.com"].ModelTier)
	}
	if byAcc["pro@example.com"].ModelTier != quotamonitor.AntigravityTierLite {
		t.Fatalf("pro model_tier = %q, want lite", byAcc["pro@example.com"].ModelTier)
	}

	// Transient models endpoint failure must retain last-good model_tier.
	failModels.Store(true)
	state.mu.Lock()
	state.cachedAt = time.Time{}
	state.lastForceAt = time.Time{}
	for k := range state.probeDue {
		state.probeDue[k] = now().Add(-time.Second)
	}
	state.mu.Unlock()

	second := collectAccounts(context.Background(), true)
	if second.err != nil || len(second.accounts) != 2 {
		t.Fatalf("second collect: len=%d err=%v", len(second.accounts), second.err)
	}
	for _, a := range second.accounts {
		byAcc[a.Account] = a
	}
	if byAcc["ultra@example.com"].ModelTier != quotamonitor.AntigravityTierFull || byAcc["pro@example.com"].ModelTier != quotamonitor.AntigravityTierLite {
		t.Fatalf("model_tier lost on transient error: ultra=%q pro=%q", byAcc["ultra@example.com"].ModelTier, byAcc["pro@example.com"].ModelTier)
	}

	// Allowlist sanitization drops hostile or non-Antigravity model_tier values.
	safe := sanitizeAccounts([]quotamonitor.AccountQuota{
		{AccountKey: "k1", Provider: "antigravity", Account: "a@x.com", ModelTier: "4"},
		{AccountKey: "k2", Provider: "antigravity", Account: "b@x.com", ModelTier: "<script>alert(1)</script>"},
		{AccountKey: "k3", Provider: "codex", Account: "c@x.com", ModelTier: "4"},
	})
	if safe[0].ModelTier != quotamonitor.AntigravityTierFull || safe[1].ModelTier != "" || safe[2].ModelTier != "" {
		t.Fatalf("sanitized tiers = [%q, %q, %q], want [full, \"\", \"\"]", safe[0].ModelTier, safe[1].ModelTier, safe[2].ModelTier)
	}
}

func TestAntigravityCurrentAccountSplitByModelTier(t *testing.T) {
	reset(t)
	nowTime := now()
	t1 := nowTime.Add(-2 * time.Minute)
	t2 := nowTime.Add(-5 * time.Minute)
	t3 := nowTime.Add(-1 * time.Minute)
	rem := 80.0
	win := []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem}}

	accounts := []quotamonitor.AccountQuota{
		{AccountKey: "ag4", Provider: "antigravity", ModelTier: "4", Account: "u@x.com", Status: quotamonitor.StatusKnown, Windows: win, LastUsedAt: &t2},
		{AccountKey: "ag38-old", Provider: "antigravity", ModelTier: "3.8", Account: "p1@x.com", Status: quotamonitor.StatusKnown, Windows: win, LastUsedAt: &t1},
		{AccountKey: "ag38-new", Provider: "antigravity", ModelTier: "3.8", Account: "p2@x.com", Status: quotamonitor.StatusKnown, Windows: win, LastUsedAt: &t3},
	}

	safe := sanitizeAccounts(accounts)
	current := map[string]bool{}
	for _, s := range safe {
		current[s.AccountKey] = s.CurrentAccount
	}
	if !current["ag4"] || !current["ag38-new"] || current["ag38-old"] {
		t.Fatalf("per-pool antigravity current selection wrong: %+v", current)
	}
}

func TestAntigravityModelTierDemoteGuard(t *testing.T) {
	reset(t)
	var omitGemini4 atomic.Bool
	configureTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/management/auth-files":
			_, _ = w.Write([]byte(`{"files":[{"name":"ag-ultra.json","provider":"antigravity","auth_index":"1","account":"ultra@example.com"}]}`))
		case "/management/auth-files/models":
			if omitGemini4.Load() {
				_, _ = w.Write([]byte(`{"models":[{"id":"gemini-4-hydrogen"},{"id":"gemini-claude-opus-4.6"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"models":[{"id":"gemini-4-hydrogen"},{"id":"gemini-4-neon"}]}`))
		case "/management/api-call":
			_, _ = w.Write([]byte(`{"status_code":200,"body":"{\"groups\":[{\"displayName\":\"Gemini Models\",\"buckets\":[{\"displayName\":\"Five Hour Limit Remaining\",\"bucketId\":\"gemini-5h\",\"window\":\"5h\",\"remainingFraction\":0.95}]}]}"}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})

	forceCollect := func() string {
		state.mu.Lock()
		state.cachedAt = time.Time{}
		state.lastForceAt = time.Time{}
		for k := range state.probeDue {
			state.probeDue[k] = now().Add(-time.Second)
		}
		state.mu.Unlock()
		res := collectAccounts(context.Background(), true)
		if res.err != nil || len(res.accounts) != 1 {
			t.Fatalf("collect failed: len=%d err=%v", len(res.accounts), res.err)
		}
		return res.accounts[0].ModelTier
	}

	if got := forceCollect(); got != quotamonitor.AntigravityTierFull {
		t.Fatalf("initial tier = %q, want full", got)
	}

	// Two transient "lite" catalogs must not demote a confirmed "full" account.
	omitGemini4.Store(true)
	for i := 1; i < antigravityTier4DemoteThreshold; i++ {
		if got := forceCollect(); got != quotamonitor.AntigravityTierFull {
			t.Fatalf("transient miss #%d demoted early: got %q, want full", i, got)
		}
	}

	// A recovered "full" catalog resets the demotion counter.
	omitGemini4.Store(false)
	if got := forceCollect(); got != quotamonitor.AntigravityTierFull {
		t.Fatalf("recovered tier = %q, want full", got)
	}

	// Three consecutive "lite" catalogs finally demote the account.
	omitGemini4.Store(true)
	for i := 1; i < antigravityTier4DemoteThreshold; i++ {
		if got := forceCollect(); got != quotamonitor.AntigravityTierFull {
			t.Fatalf("post-reset miss #%d demoted early: got %q, want full", i, got)
		}
	}
	if got := forceCollect(); got != quotamonitor.AntigravityTierLite {
		t.Fatalf("miss #%d should demote to lite, got %q", antigravityTier4DemoteThreshold, got)
	}
}

func TestDashboardAntigravityTierSplitNodeContract(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available")
	}
	script := `
const vm = require('vm');
const assert = require('assert');
const html = process.argv[1];
const m = html.match(/<script>([\s\S]*?)<\/script>/);
if (!m) throw new Error('script tag not found');

function makeEl(tag) {
  const el = {
    tagName: (tag || 'div').toUpperCase(),
    children: [],
    attrs: {},
    style: {},
    className: '',
    value: 'all',
    innerHTML: '',
    textContent: '',
    title: '',
    options: [],
    selectedIndex: 0,
    appendChild(c) {
      if (c && c.tagName === 'FRAG') {
        for (const child of c.children) this.children.push(child);
        return c;
      }
      this.children.push(c);
      if (this.tagName === 'SELECT') this.options.push(c);
      return c;
    },
    removeChild(c) { const i = this.children.indexOf(c); if (i >= 0) this.children.splice(i, 1); if (this.tagName === 'SELECT') this.options = this.children.slice(); },
    get firstChild() { return this.children[0] || null; },
    setAttribute(k, v) { this.attrs[k] = String(v); },
    getAttribute(k) { return this.attrs[k]; },
    addEventListener() {},
    querySelectorAll() { return []; },
    querySelector() { return null; },
    classList: { add() {}, remove() {}, contains() { return false; } },
  };
  return el;
}

const byId = {
  providerFilter: makeEl('select'),
  endpointFilter: makeEl('select'),
  statusFilter: makeEl('select'),
  fleetAvailability: makeEl('ul'),
  accountsList: makeEl('div'),
  accountsEmpty: makeEl('div'),
};

const ctx = {
  console, Date, Math, Number, String, Array, Object, Boolean, RegExp, JSON, Error,
  isFinite, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent,
  setTimeout: () => 0, clearTimeout: () => {}, setInterval: () => 0, clearInterval: () => {},
  navigator: { language: 'ko-KR' },
  location: { href: 'http://127.0.0.1/', pathname: '/', search: '' },
  localStorage: { getItem: () => null, setItem: () => {} },
  sessionStorage: { getItem: () => null, setItem: () => {} },
  document: {
    documentElement: { lang: 'ko', setAttribute() {}, getAttribute() { return ''; } },
    getElementById: id => byId[id] || null,
    createElement: tag => makeEl(tag),
    createDocumentFragment: () => makeEl('frag'),
    querySelectorAll: () => [],
    querySelector: () => null,
    addEventListener() {},
  },
  window: { addEventListener() {}, matchMedia: () => ({ matches: false, addEventListener() {} }) },
};
ctx.window.document = ctx.document;
vm.createContext(ctx);
vm.runInContext(m[1], ctx);

// 1. Fleet availability collapses AGY (4) and AGY (3.8) into separate chips.
ctx.renderFleetAvailability([
  { key: 'claude', label: 'Claude', remaining_percent: 60, accounts: 3 },
  { key: 'codex', label: 'GPT', remaining_percent: 80, accounts: 1 },
  { key: 'antigravity_4_gemini', label: 'AGY (4) · Gemini', remaining_percent: 99.3, accounts: 1 },
  { key: 'antigravity_4_claude', label: 'AGY (4) · Claude/GPT', remaining_percent: 100, accounts: 1 },
  { key: 'antigravity_3_8_gemini', label: 'AGY (3.8) · Gemini', remaining_percent: 98.9, accounts: 3 },
  { key: 'antigravity_3_8_claude', label: 'AGY (3.8) · Claude/GPT', remaining_percent: 0, accounts: 3 },
]);
const fleetHTML = byId.fleetAvailability.innerHTML;
assert(fleetHTML.includes('>AGY (4)<'), 'missing AGY (4) fleet chip: ' + fleetHTML);
assert(fleetHTML.includes('>AGY (3.8)<'), 'missing AGY (3.8) fleet chip: ' + fleetHTML);
assert(fleetHTML.includes('99.3%') && fleetHTML.includes('100%'), 'missing AGY (4) percentages');
assert(fleetHTML.includes('98.9%') && fleetHTML.includes('0%'), 'missing AGY (3.8) percentages');

// 1b. Fleet availability preserves nested parentheses on disambiguated AGY pool labels (Pool 0 and Pool 1) and shows tier counts in tooltip.
ctx.renderFleetAvailability([
  { key: 'antigravity_gemini', label: 'AGY (AI Ultra/AI Pro (15)) · Gemini', remaining_percent: 97, accounts: 5, model_count: 15, tiers: [{ tier: 'ultra', label: 'AI Ultra', remaining_percent: 98, accounts: 2 }, { tier: 'pro', label: 'AI Pro', remaining_percent: 95, accounts: 3 }] },
  { key: 'antigravity_claude', label: 'AGY (AI Ultra/AI Pro (15)) · Claude/GPT', remaining_percent: 100, accounts: 5, model_count: 15 },
  { key: 'antigravity_pool_deadbeef_gemini', label: 'AGY (AI Ultra/AI Pro (12)) · Gemini', remaining_percent: 70, accounts: 2, model_count: 12 },
  { key: 'antigravity_pool_deadbeef_claude', label: 'AGY (AI Ultra/AI Pro (12)) · Claude/GPT', remaining_percent: 80, accounts: 2, model_count: 12 },
]);
const nestedHTML = byId.fleetAvailability.innerHTML;
assert(nestedHTML.includes('>AGY · AI Ultra/AI Pro (15)<'), 'Pool 0 nested-paren label broken: ' + nestedHTML);
assert(nestedHTML.includes('>AGY · AI Ultra/AI Pro (12)<'), 'Pool 1 nested-paren label broken: ' + nestedHTML);
assert(nestedHTML.includes('AI Ultra 98% (2개)'), 'tier tooltip missing account count: ' + nestedHTML);

// 2. Provider filter lists antigravity as a single unified provider unit.
const accs = [
  { account_key: 'k-cl', provider: 'claude', account: 'c@x', status: 'known', endpoint: 'direct', windows: [{ name: 'five-hour', remaining_percent: 50 }] },
  { account_key: 'k-38a', provider: 'antigravity', model_tier: '3.8', account: 'p1@x', status: 'known', endpoint: 'direct', windows: [{ name: 'Gemini Models / Five Hour Limit Remaining', remaining_percent: 98 }] },
  { account_key: 'k-38b', provider: 'antigravity', model_tier: '3.8', account: 'p2@x', status: 'known', endpoint: 'direct', windows: [{ name: 'Gemini Models / Five Hour Limit Remaining', remaining_percent: 99 }] },
  { account_key: 'k-4', provider: 'antigravity', model_tier: '4', account: 'u@x', status: 'known', endpoint: 'direct', windows: [{ name: 'Gemini Models / Five Hour Limit Remaining', remaining_percent: 100 }] },
  { account_key: 'k-cx', provider: 'codex', account: 'g@x', status: 'known', endpoint: 'direct', windows: [{ name: 'primary', remaining_percent: 80 }] },
];
ctx.populateProviderSegmented(accs);
const optVals = byId.providerFilter.options.map(o => o.value);
assert.strictEqual(JSON.stringify(optVals), JSON.stringify(['all', 'Antigravity', 'Codex', 'Claude']), 'unexpected filter options: ' + JSON.stringify(optVals));
assert.strictEqual(byId.providerFilter.options[1].textContent, 'Antigravity (3)');

// 3. Sorting puts AGY (4) before AGY (3.8) before codex before claude.
const sorted = ctx.sortAccountsByEndpoint(accs).map(a => a.account_key);
assert.strictEqual(JSON.stringify(sorted), JSON.stringify(['k-4', 'k-38a', 'k-38b', 'k-cx', 'k-cl']), 'unexpected sort order: ' + JSON.stringify(sorted));

// 4. Filtering by Antigravity returns all antigravity accounts sorted by tier.
let renderedKeys = [];
const origRender = ctx.renderAccounts;
ctx.cachedAccounts = accs;
ctx.renderAccounts = list => { renderedKeys = Array.from(list, a => a.account_key); };
ctx.selectedProvider = 'Antigravity';
ctx.applyFilters();
assert.strictEqual(JSON.stringify(renderedKeys), JSON.stringify(['k-4', 'k-38a', 'k-38b']), 'Antigravity filter failed: ' + JSON.stringify(renderedKeys));

// 5. Card rendering ignores hostile model_tier.
ctx.renderAccounts = origRender;
const hostile = { account_key: 'k-x', provider: 'antigravity', model_tier: '<img onerror=alert(1)>', account: 'h@x', status: 'known', endpoint: 'direct', windows: [{ name: 'Gemini Models / Five Hour Limit Remaining', remaining_percent: 50 }] };
assert.strictEqual(ctx.accountProviderUnit(hostile), 'Antigravity', 'hostile model_tier must be ignored');
ctx.renderAccounts([accs[3], accs[1], hostile]);
assert.strictEqual(byId.accountsList.children.length, 3);
const card4 = byId.accountsList.children[0];
const card38 = byId.accountsList.children[1];
const cardHostile = byId.accountsList.children[2];
assert.strictEqual(card4.getAttribute('data-model-tier'), 'full');
assert.strictEqual(card38.getAttribute('data-model-tier'), 'lite');
assert.strictEqual(cardHostile.getAttribute('data-model-tier'), undefined);

// 4. operational.status === 'disabled' without disabled:true matches backend AccountDisabled.
const statusDisabledAcc = {
  account_key: 'k-dis', provider: 'antigravity', plan_type: 'free', account: 'g@x', status: 'known',
  operational: { status: 'disabled' },
  windows: [{ name: 'Gemini Models / Weekly Limit Remaining', remaining_percent: 0, reset_after_seconds: 60 }]
};
assert.strictEqual(ctx.getCanonicalStatus(statusDisabledAcc).key, 'disabled');
assert.strictEqual(ctx.getAvailabilityState(statusDisabledAcc).key, 'disabled');
assert.strictEqual(ctx.isOpDisabled(statusDisabledAcc.operational), true);

console.log('OK_AGY_TIER_SPLIT');
`
	cmd := nodeDashboardCmd(t, "node", script)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "OK_AGY_TIER_SPLIT") {
		t.Fatalf("dashboard AGY tier split contract failed: %v\n%s", err, out)
	}
}

func TestAntigravityStartupEmptyModelsRecoversBeforeQuotaDue(t *testing.T) {
	reset(t)
	var modelsReady atomic.Bool
	var apiCalls atomic.Int32
	var modelCalls atomic.Int32
	configureTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/management/auth-files":
			_, _ = w.Write([]byte(`{"files":[
				{"name":"ag-ultra.json","provider":"antigravity","auth_index":"1","account":"ultra@example.com"},
				{"name":"ag-pro.json","provider":"antigravity","auth_index":"2","account":"pro@example.com"},
				{"name":"ag-disabled.json","provider":"antigravity","auth_index":"3","account":"off@example.com","disabled":true}
			]}`))
		case "/management/auth-files/models":
			modelCalls.Add(1)
			if !modelsReady.Load() {
				_, _ = w.Write([]byte(`{"models":[]}`))
				return
			}
			switch r.URL.Query().Get("name") {
			case "ag-ultra.json":
				_, _ = w.Write([]byte(`{"models":[{"id":"gemini-4-neon-xhigh"},{"id":"gemini-4-carbon-high"},{"id":"claude-opus-5-5-high"}]}`))
			case "ag-pro.json":
				_, _ = w.Write([]byte(`{"models":[{"id":"gemini-3.1-flash-image"},{"id":"gemini-4-hydrogen-xhigh"}]}`))
			default:
				t.Errorf("unexpected models lookup for %q (disabled account must not be queried)", r.URL.Query().Get("name"))
				w.WriteHeader(http.StatusNotFound)
			}
		case "/management/api-call":
			apiCalls.Add(1)
			_, _ = w.Write([]byte(`{"status_code":200,"body":"{\"groups\":[{\"displayName\":\"Gemini Models\",\"buckets\":[{\"displayName\":\"Five Hour Limit Remaining\",\"bucketId\":\"gemini-5h\",\"window\":\"5h\",\"remainingFraction\":0.95}]},{\"displayName\":\"Claude and GPT models\",\"buckets\":[{\"displayName\":\"Five Hour Limit Remaining\",\"bucketId\":\"3p-5h\",\"window\":\"5h\",\"remainingFraction\":0.8}]}]}"}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})

	// 1. Initial collection right after host startup: CLIProxyAPI async model discovery
	// has not finished yet, so /management/auth-files/models returns [].
	first := collectAccounts(context.Background(), false)
	if first.err != nil || len(first.accounts) != 3 {
		t.Fatalf("first collect: len=%d err=%v", len(first.accounts), first.err)
	}
	avail1 := availability.Compute(first.accounts)
	if len(avail1) != 2 {
		t.Fatalf("expected 2 merged entries before models ready, got %d: %+v", len(avail1), avail1)
	}
	apiAfterFirst := apiCalls.Load()

	// 2. Host finishes async discovery. Expire only cacheTTL (NOT per-account probeDue,
	// which is 8m–45m in the future) and run a normal non-force collection.
	modelsReady.Store(true)
	state.mu.Lock()
	state.cachedAt = time.Time{}
	state.mu.Unlock()

	second := collectAccounts(context.Background(), false)
	if second.err != nil || len(second.accounts) != 3 {
		t.Fatalf("second collect: len=%d err=%v", len(second.accounts), second.err)
	}
	// Upstream quota API must NOT have been re-called while accounts are not due.
	if got := apiCalls.Load(); got != apiAfterFirst {
		t.Fatalf("non-due accounts triggered upstream api-call: before=%d after=%d", apiAfterFirst, got)
	}
	// Local loopback model refresh must have populated Models and split availability immediately:
	// Ultra gets Gemini+Claude, while Pro Trial (Lite, no Claude 5.5) gets Gemini only.
	avail2 := availability.Compute(second.accounts)
	if len(avail2) != 3 {
		t.Fatalf("expected 3 split entries after loopback model recovery, got %d: %+v", len(avail2), avail2)
	}
	safe := sanitizeAccounts(second.accounts)
	countsByAcc := map[string]int{}
	for _, s := range safe {
		countsByAcc[s.Account] = s.ModelCount
		if s.Account == "p***o@example.com" {
			if s.ClaudeSupported == nil || *s.ClaudeSupported {
				t.Fatalf("trial account should set claude_supported=false: %+v", s)
			}
			for _, w := range s.Windows {
				if quotamonitor.IsAntigravityClaudeWindow(w) {
					t.Fatalf("trial account must strip Claude windows, found %+v", w)
				}
			}
		}
		if s.Account == "u***a@example.com" && s.ClaudeSupported != nil {
			t.Fatalf("paid ultra account must not set claude_supported=false: %+v", s)
		}
	}
	if countsByAcc["u***a@example.com"] != 3 || countsByAcc["p***o@example.com"] != 2 {
		t.Fatalf("sanitized model_count = %+v, want ultra=3 pro=2", countsByAcc)
	}
}

func TestAntigravityPerPoolCurrentAccountBorders(t *testing.T) {
	reset(t)
	fullModels := []string{"gemini-4-neon-xhigh", "gemini-4-carbon-high", "claude-opus-5-5-high"}
	liteModels := []string{"gemini-3.1-flash-image", "gemini-4-hydrogen-xhigh"}
	t1 := now().Add(-1 * time.Minute)
	t2 := now().Add(-2 * time.Minute)
	t3 := now().Add(-4 * time.Minute)
	rem90, rem50 := 90.0, 50.0

	accounts := []quotamonitor.AccountQuota{
		{
			AccountKey: "ag-ultra-active", Provider: "antigravity", PlanType: "ultra",
			ModelTier: "full", Models: fullModels, Status: quotamonitor.StatusKnown,
			LastUsedAt: &t2,
			Windows:    []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem90}},
		},
		{
			AccountKey: "ag-ultra-older", Provider: "antigravity", PlanType: "ultra",
			ModelTier: "full", Models: fullModels, Status: quotamonitor.StatusKnown,
			LastUsedAt: &t3,
			Windows:    []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem90}},
		},
		{
			AccountKey: "ag-trial-active", Provider: "antigravity", PlanType: "pro",
			ModelTier: "lite", Models: liteModels, Status: quotamonitor.StatusKnown,
			LastUsedAt: &t1,
			Windows:    []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem50}},
		},
	}

	safe := sanitizeAccounts(accounts)
	byKey := map[string]safeAccount{}
	for _, s := range safe {
		byKey[s.AccountKey] = s
	}
	if !byKey["ag-ultra-active"].CurrentAccount {
		t.Fatalf("Ultra (Full pool) active account must get its own CurrentAccount border even when Lite pool was used more recently: %+v", byKey)
	}
	if byKey["ag-ultra-older"].CurrentAccount {
		t.Fatalf("older account in the same Full pool must NOT get CurrentAccount border: %+v", byKey["ag-ultra-older"])
	}
	if !byKey["ag-trial-active"].CurrentAccount {
		t.Fatalf("AI Pro Trial (Lite pool) active account must also get its own CurrentAccount border: %+v", byKey["ag-trial-active"])
	}

	// An account attached to the Full pool via ModelTier fallback (Models=nil)
	// must share the Full pool's unit key, so only 1 border appears per displayed pool.
	tierAttached := []quotamonitor.AccountQuota{
		{
			AccountKey: "ag-full-exact", Provider: "antigravity", PlanType: "ultra",
			ModelTier: "full", Models: fullModels, Status: quotamonitor.StatusKnown,
			LastUsedAt: &t1,
			Windows:    []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem90}},
		},
		{
			AccountKey: "ag-full-tier-only", Provider: "antigravity", PlanType: "ultra",
			ModelTier: "full", Status: quotamonitor.StatusKnown,
			LastUsedAt: &t2,
			Windows:    []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem90}},
		},
		{
			AccountKey: "ag-lite-exact", Provider: "antigravity", PlanType: "pro",
			ModelTier: "lite", Models: liteModels, Status: quotamonitor.StatusKnown,
			LastUsedAt: &t3,
			Windows:    []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem50}},
		},
	}
	safeAttached := sanitizeAccounts(tierAttached)
	attachedByKey := map[string]bool{}
	for _, s := range safeAttached {
		attachedByKey[s.AccountKey] = s.CurrentAccount
	}
	if !attachedByKey["ag-full-exact"] || attachedByKey["ag-full-tier-only"] || !attachedByKey["ag-lite-exact"] {
		t.Fatalf("tier-attached account must share Full pool unit key: %+v", attachedByKey)
	}

	// Two AI Pro Trial (Lite) accounts with differing non-frontier model counts (4 vs 2)
	// must share one Lite pool unit key so only the most recent gets the current border.
	staggeredLite := []quotamonitor.AccountQuota{
		{
			AccountKey: "ag-ultra", Provider: "antigravity", PlanType: "ultra",
			ModelTier: "full", Models: fullModels, Status: quotamonitor.StatusKnown,
			LastUsedAt: &t3,
			Windows:    []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem90}},
		},
		{
			AccountKey: "ag-trial-4", Provider: "antigravity", PlanType: "pro",
			ModelTier: "lite", Models: []string{"gemini-3.1-flash-image", "gemini-4-hydrogen", "gemini-claude-opus-4.6", "gemini-claude-sonnet-4.6"}, Status: quotamonitor.StatusKnown,
			LastUsedAt: &t2,
			Windows:    []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem50}},
		},
		{
			AccountKey: "ag-trial-2", Provider: "antigravity", PlanType: "pro",
			ModelTier: "lite", Models: []string{"gemini-3.1-flash-image", "gemini-4-hydrogen"}, Status: quotamonitor.StatusKnown,
			LastUsedAt: &t1,
			Windows:    []quotamonitor.QuotaWindow{{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &rem50}},
		},
	}
	safeStaggered := sanitizeAccounts(staggeredLite)
	staggeredByKey := map[string]bool{}
	for _, s := range safeStaggered {
		staggeredByKey[s.AccountKey] = s.CurrentAccount
	}
	if !staggeredByKey["ag-ultra"] || staggeredByKey["ag-trial-4"] || !staggeredByKey["ag-trial-2"] {
		t.Fatalf("staggered lite accounts must share one unit key: %+v", staggeredByKey)
	}
}

func TestModelPoolShrinkSwapHysteresisPreventsFlapping(t *testing.T) {
	reset(t)
	full15 := []string{"claude-opus-5-5-high", "gemini-4-argon-high", "gemini-4-carbon-high", "gemini-3.1-flash-image"}
	partial14 := []string{"claude-opus-5-5-high", "gemini-4-argon-high", "gemini-4-carbon-high"}
	partialAlt := []string{"claude-opus-5-5-high", "gemini-4-argon-high", "gemini-3.1-flash-image"}
	superset16 := []string{"claude-opus-5-5-high", "gemini-4-argon-high", "gemini-4-carbon-high", "gemini-3.1-flash-image", "gemini-4-neon-xhigh"}

	a := quotamonitor.AccountQuota{Provider: "antigravity"}

	// Initial discovery adopts immediately.
	mergeAccountModelPool(&a, full15)
	if len(a.Models) != 4 || a.ModelTier != quotamonitor.AntigravityTierFull {
		t.Fatalf("initial discovery failed: models=%v tier=%q", a.Models, a.ModelTier)
	}

	// 1st and 2nd transient shrink observations (still "full" tier!) must NOT overwrite confirmed catalog.
	mergeAccountModelPool(&a, partial14)
	mergeAccountModelPool(&a, partial14)
	if len(a.Models) != 4 {
		t.Fatalf("transient shrink flapped models early: %v", a.Models)
	}

	// Full catalog returning resets streak.
	mergeAccountModelPool(&a, full15)
	if a.PendingModelsStreak != 0 || a.PendingModelsSig != "" {
		t.Fatalf("streak did not reset on full match: sig=%q streak=%d", a.PendingModelsSig, a.PendingModelsStreak)
	}

	// Alternating different partial signatures never reach threshold.
	mergeAccountModelPool(&a, partial14)
	mergeAccountModelPool(&a, partialAlt)
	mergeAccountModelPool(&a, partial14)
	mergeAccountModelPool(&a, partialAlt)
	if len(a.Models) != 4 {
		t.Fatalf("alternating partial signatures flapped models: %v", a.Models)
	}

	// Strict superset growth adopts immediately.
	mergeAccountModelPool(&a, superset16)
	if len(a.Models) != 5 {
		t.Fatalf("superset growth should adopt immediately: %v", a.Models)
	}

	// 3 consecutive identical shrink observations commit cleanly.
	mergeAccountModelPool(&a, partial14)
	mergeAccountModelPool(&a, partial14)
	if len(a.Models) != 5 {
		t.Fatalf("should hold on 2nd consecutive shrink: %v", a.Models)
	}
	mergeAccountModelPool(&a, partial14)
	if len(a.Models) != 3 || a.PendingModelsStreak != 0 {
		t.Fatalf("3rd consecutive shrink should commit: models=%v streak=%d", a.Models, a.PendingModelsStreak)
	}

	// End-to-end across real collectAccounts cycles: PendingModelsSig/Streak must
	// persist through applyLastGoodWindows so 1-2 transient shrinks do not flap
	// pools, while 3 consecutive identical shrinks commit cleanly.
	var shrinkMode atomic.Bool
	configureTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/management/auth-files":
			_, _ = w.Write([]byte(`{"files":[
				{"name":"ag-ultra.json","provider":"antigravity","auth_index":"1","account":"ultra@example.com"},
				{"name":"ag-pro.json","provider":"antigravity","auth_index":"2","account":"pro@example.com"}
			]}`))
		case "/management/auth-files/models":
			if r.URL.Query().Get("name") == "ag-ultra.json" && shrinkMode.Load() {
				_, _ = w.Write([]byte(`{"models":[{"id":"gemini-4-argon-high"},{"id":"gemini-4-carbon-high"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"models":[{"id":"gemini-4-argon-high"},{"id":"gemini-4-carbon-high"},{"id":"claude-opus-5-5-high"}]}`))
		case "/management/api-call":
			_, _ = w.Write([]byte(`{"status_code":200,"body":"{\"groups\":[{\"displayName\":\"Gemini Models\",\"buckets\":[{\"displayName\":\"Five Hour Limit Remaining\",\"bucketId\":\"g-5h\",\"window\":\"5h\",\"remainingFraction\":0.9}]}]}"}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})

	runNext := func() []quotamonitor.AccountQuota {
		state.mu.Lock()
		state.cachedAt = time.Time{}
		state.lastForceAt = time.Time{}
		state.mu.Unlock()
		res := collectAccounts(context.Background(), true)
		if res.err != nil {
			t.Fatalf("collectAccounts err: %v", res.err)
		}
		return res.accounts
	}

	// Initial: both accounts have 3 models -> 1 merged pool.
	accs0 := runNext()
	if avail := availability.Compute(accs0); len(avail) != 1 {
		t.Fatalf("initial should be 1 merged pool, got %d: %+v", len(avail), avail)
	}

	// Shrink #1 and #2 on ultra: must stay 1 merged pool (3 models retained).
	shrinkMode.Store(true)
	for cycle := 1; cycle <= 2; cycle++ {
		accs := runNext()
		if avail := availability.Compute(accs); len(avail) != 1 || avail[0].ModelCount != 3 {
			t.Fatalf("shrink cycle %d flapped prematurely: %+v", cycle, avail)
		}
	}

	// Shrink #3: confirmed permanent change -> splits cleanly into 2 pools (3 vs 2).
	accs3 := runNext()
	if avail := availability.Compute(accs3); len(avail) != 2 {
		t.Fatalf("shrink cycle 3 should commit split into 2 pools, got %d: %+v", len(avail), avail)
	}
}

// Before the host model registry is ready (e.g. right after a restart) an AI
// Pro Trial account has no Models, yet its quota response carries only the
// Gemini group. The card must not flash an empty Claude section meanwhile,
// while a paid account that reports a Claude group keeps it.
func TestSanitizeHidesClaudeForGeminiOnlyWindowsBeforeModels(t *testing.T) {
	g5, gw, cw := 95.3, 97.6, 0.0
	gemini := []quotamonitor.QuotaWindow{
		{Name: "Gemini Models / Five Hour Limit Remaining", RemainingPercent: &g5},
		{Name: "Gemini Models / Weekly Limit Remaining", RemainingPercent: &gw},
	}
	paid := append(append([]quotamonitor.QuotaWindow(nil), gemini...), quotamonitor.QuotaWindow{Name: "Claude and GPT models / Weekly Limit Remaining", RemainingPercent: &cw})
	safe := sanitizeAccounts([]quotamonitor.AccountQuota{
		{AccountKey: "trial", Provider: "antigravity", PlanType: "pro", Account: "t@x.com", Status: quotamonitor.StatusKnown, Windows: gemini},
		{AccountKey: "paid", Provider: "antigravity", PlanType: "pro", Account: "p@x.com", Status: quotamonitor.StatusKnown, Windows: paid},
		{AccountKey: "fresh", Provider: "antigravity", PlanType: "pro", Account: "f@x.com", Status: quotamonitor.StatusKnown},
	})
	if s := safe[0]; s.ClaudeSupported == nil || *s.ClaudeSupported {
		t.Fatalf("gemini-only trial before models must set claude_supported=false: %+v", s)
	}
	if s := safe[1]; s.ClaudeSupported != nil || len(s.Windows) != 3 {
		t.Fatalf("paid account with a Claude group must keep Claude: %+v", s)
	}
	if s := safe[2]; s.ClaudeSupported != nil {
		t.Fatalf("account without measured windows keeps Claude assumed: %+v", s)
	}
}
