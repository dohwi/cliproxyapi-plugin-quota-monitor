package quotamonitor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Shape returned by GET https://api.mistral.ai/v1/billing/budget for a Vibe key.
const mistralBudgetBody = `{"vibe_budget":{"usage_percentage":12.5,"initial_budget":150.0,"currency":"USD","reset_at":"2027-01-01T00:00:00Z","payg_enabled":false},"api_budget":{"usage_percentage":90,"initial_budget":15.0,"currency":"USD","reset_at":"2027-01-01T00:00:00Z","payg_enabled":false},"usage_percentage":90,"initial_budget":15.0,"currency":"USD","reset_at":"2027-01-01T00:00:00Z"}`

func TestParseMistralVibeBudget(t *testing.T) {
	ws, err := ParseMistralVibeBudget([]byte(mistralBudgetBody))
	if err != nil || len(ws) != 2 {
		t.Fatalf("windows=%+v err=%v", ws, err)
	}
	w := ws[0]
	if w.Name != MistralVibeMonthlyName || w.WindowMinutes == nil || *w.WindowMinutes != 43200 {
		t.Fatalf("window identity %+v", w)
	}
	// vibe_budget only: the top-level/api_budget 90% must not leak in.
	if *w.UsedPercent != 12.5 || *w.RemainingPercent != 87.5 || w.LimitReached != nil {
		t.Fatalf("percent %+v", w)
	}
	if w.ResetAt == nil || !w.ResetAt.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("reset %v", w.ResetAt)
	}
}

func TestParseMistralVibeBudgetEdges(t *testing.T) {
	for name, body := range map[string]string{
		"no vibe budget":    `{"usage_percentage":5,"initial_budget":15}`,
		"zero allowance":    `{"vibe_budget":{"usage_percentage":0,"initial_budget":0}}`,
		"missing allowance": `{"vibe_budget":{"usage_percentage":3}}`,
	} {
		ws, err := ParseMistralVibeBudget([]byte(body))
		if err != nil || len(ws) != 0 {
			t.Fatalf("%s: windows=%+v err=%v", name, ws, err)
		}
	}
	ws, err := ParseMistralVibeBudget([]byte(`{"vibe_budget":{"usage_percentage":130,"initial_budget":150}}`))
	if err != nil || len(ws) != 1 || *ws[0].RemainingPercent != 0 || ws[0].LimitReached == nil || !*ws[0].LimitReached {
		t.Fatalf("exhausted: %+v err=%v", ws, err)
	}
	if _, err := ParseMistralVibeBudget([]byte(`{"vibe_budget":{"usage_percentage":"x","initial_budget":150}}`)); err == nil {
		t.Fatal("invalid usage must fail")
	}
	if _, err := ParseMistralVibeBudget([]byte(`not json`)); err == nil {
		t.Fatal("invalid json must fail")
	}
}

func TestFetchMistralVibeBudgetUsesAllowlistedAPICall(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/management/api-call" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		body, _ := json.Marshal(map[string]any{"status_code": 200, "body": mistralBudgetBody})
		_, _ = w.Write(body)
	}))
	defer server.Close()

	c := NewClient(server.URL, "mgmt")
	ws, err := c.FetchActiveQuota(context.Background(), AccountQuota{Provider: "mistral-vibe", AuthIndex: "abc"})
	if err != nil || len(ws) != 2 || *ws[0].RemainingPercent != 87.5 {
		t.Fatalf("windows=%+v err=%v", ws, err)
	}
	if got["url"] != "https://api.mistral.ai/v1/billing/budget" || got["method"] != "GET" || got["auth_index"] != "abc" {
		t.Fatalf("api-call payload %+v", got)
	}
	if h, _ := got["header"].(map[string]any); h["Authorization"] != "Bearer $TOKEN$" {
		t.Fatalf("token must be host-injected, got %+v", got["header"])
	}
}

func TestMistralVibeAuthEntry(t *testing.T) {
	data := `{"files":[{"auth_index":"9c3988e5ad067cbf","name":"mistral-vibe-c7092c5f.json","provider":"mistral-vibe","type":"mistral-vibe","label":"Mistral Vibe (EDU · 1c33aba6)","status":"active","disabled":false}]}`
	accs, err := NewAdapter().ParseAuthFilesJSON([]byte(data))
	if err != nil || len(accs) != 1 {
		t.Fatalf("accounts=%+v err=%v", accs, err)
	}
	a := accs[0]
	if a.Account != "Vibe 1c33aba6" || a.PlanType != "edu" || a.AuthIndex != "9c3988e5ad067cbf" {
		t.Fatalf("account %+v", a)
	}
	for in, want := range map[string]string{
		"Mistral Vibe (EDU · 1c33aba6)": "Vibe 1c33aba6",
		"Mistral Vibe (1c33aba6)":       "Vibe 1c33aba6",
		"Mistral Vibe":                  "Vibe",
		"Mistral Vibe (user@x.com)":     "Vibe",
		"Mistral Vibe (EDU · ZZZZZZZZ)": "Vibe",
	} {
		if got := MistralVibeAccountLabel(in); got != want {
			t.Fatalf("label %q = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"EDU": "edu", "INDIVIDUAL": "pro", "Team": "team", "FREE": "free", "weird": ""} {
		if got := NormalizeMistralPlanType(in); got != want {
			t.Fatalf("plan %q = %q, want %q", in, got, want)
		}
	}
}

func TestParseMistralBudgetIncludesAPIBudget(t *testing.T) {
	ws, err := ParseMistralVibeBudget([]byte(mistralBudgetBody))
	if err != nil || len(ws) != 2 {
		t.Fatalf("windows=%+v err=%v", ws, err)
	}
	api := ws[1]
	if !IsMistralAPIWindow(api) || api.WindowMinutes != nil || *api.RemainingPercent != 10 || api.ResetAt == nil {
		t.Fatalf("api window %+v", api)
	}
	if IsMistralAPIWindow(ws[0]) {
		t.Fatal("vibe window misclassified")
	}
}

func TestParseMistralBudgetAmounts(t *testing.T) {
	ws, _ := ParseMistralVibeBudget([]byte(mistralBudgetBody))
	if *ws[0].BudgetTotal != 150 || *ws[0].BudgetUsed != 18.75 || ws[0].Currency != "USD" {
		t.Fatalf("vibe amounts %+v", ws[0])
	}
	if *ws[1].BudgetTotal != 15 || *ws[1].BudgetUsed != 13.5 {
		t.Fatalf("api amounts %+v", ws[1])
	}
	if mistralCurrency("eur") != "EUR" || mistralCurrency("<b>") != "USD" {
		t.Fatal("currency allowlist")
	}
}
