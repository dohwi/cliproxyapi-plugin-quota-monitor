package plugin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	quotamonitor "quota-monitor/internal/quota"
)

func TestSanitizedAccountKeepsMaskedAndFullName(t *testing.T) {
	safe := sanitizeAccounts([]quotamonitor.AccountQuota{
		{AccountKey: "k1", Provider: "claude", Account: "  dohwi.kim@gmail.com \n"},
		{AccountKey: "k2", Provider: "codex", Account: ""},
		{AccountKey: "k3", Provider: "codex", Account: "a\x00b\x1b" + strings.Repeat("x", 200)},
	})
	if got := safe[0].Account; got != "d***m@gmail.com" {
		t.Fatalf("masked account = %q", got)
	}
	if got := safe[0].AccountName; got != "dohwi.kim@gmail.com" {
		t.Fatalf("account_name = %q", got)
	}
	if safe[1].AccountName != "" {
		t.Fatalf("empty account must stay empty, got %q", safe[1].AccountName)
	}
	if n := len([]rune(safe[2].AccountName)); n != 128 || strings.ContainsAny(safe[2].AccountName, "\x00\x1b") {
		t.Fatalf("account_name not bounded/cleaned: len=%d %q", n, safe[2].AccountName[:8])
	}
}

func TestFullAccountNameOnlyOnManagementSnapshot(t *testing.T) {
	reset(t)
	configureTestServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`[]`)) })
	state.mu.Lock()
	state.last = []quotamonitor.AccountQuota{{AccountKey: "opaque", Provider: "codex", Account: "private.person@example.com"}}
	state.cachedAt = now()
	state.lastSuccessAt = state.cachedAt
	state.mu.Unlock()
	body := func(path string) string {
		var e struct {
			Result managementResponse `json:"result"`
		}
		if err := json.Unmarshal(handleManagementHandle(request(path)), &e); err != nil {
			t.Fatal(err)
		}
		return string(e.Result.Body)
	}
	if raw := body(mgmtBase + "/data/accounts"); !strings.Contains(raw, `"account_name":"private.person@example.com"`) {
		t.Fatalf("management snapshot should carry account_name: %.300s", raw)
	}
	for _, path := range []string{resourceBase + "/dashboard", resourceBase + "/assets/suit-regular.woff2", resourceBase + "/data/accounts", resourceBase + "/accounts"} {
		if raw := body(path); strings.Contains(raw, "private.person") {
			t.Fatalf("public resource %s leaked the account name", path)
		}
	}
}
