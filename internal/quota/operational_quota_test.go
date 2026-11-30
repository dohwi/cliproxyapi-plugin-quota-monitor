package quotamonitor

import (
	"math"
	"testing"
	"time"
)

const sampleGoogleGemini429 = `{
  "error": {
    "code": 429,
    "message": "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 77h5m0s.",
    "status": "RESOURCE_EXHAUSTED",
    "details": [
      {
        "@type": "type.googleapis.com/google.rpc.ErrorInfo",
        "reason": "QUOTA_EXHAUSTED",
        "domain": "cloudcode-pa.googleapis.com",
        "metadata": {
          "uiMessage": "true",
          "model": "gemini-4-hydrogen-xhigh",
          "quotaResetDelay": "77h5m0.025917955s",
          "quotaResetTimeStamp": "2026-12-03T07:05:43Z"
        }
      }
    ]
  }
}`

const sampleGoogleClaude429 = `{
  "error": {
    "code": 429,
    "message": "Individual quota reached.",
    "status": "RESOURCE_EXHAUSTED",
    "details": [
      {
        "@type": "type.googleapis.com/google.rpc.ErrorInfo",
        "reason": "QUOTA_EXHAUSTED",
        "metadata": {
          "model": "gemini-claude-opus-4.6",
          "quotaResetTimeStamp": "2026-12-07T03:35:24Z"
        }
      }
    ]
  }
}`

func TestParseOperationalQuotaExhaustion(t *testing.T) {
	yes := true
	retry := time.Date(2026, 12, 3, 7, 5, 43, 0, time.UTC)

	t.Run("nil and empty operational status", func(t *testing.T) {
		if got := ParseOperationalQuotaExhaustion(nil); got.Exhausted {
			t.Fatalf("nil operational should not be exhausted: %+v", got)
		}
		if got := ParseOperationalQuotaExhaustion(&OperationalStatus{Unavailable: &yes, Status: "error"}); got.Exhausted {
			t.Fatalf("empty error status_message should not be treated as quota exhaustion: %+v", got)
		}
	})

	t.Run("google antigravity gemini 429 json", func(t *testing.T) {
		got := ParseOperationalQuotaExhaustion(&OperationalStatus{
			Unavailable:   &yes,
			Status:        "error",
			StatusMessage: sampleGoogleGemini429,
		})
		if !got.Exhausted || got.Family != "gemini" || got.Model != "gemini-4-hydrogen-xhigh" {
			t.Fatalf("unexpected parsed exhaustion: %+v", got)
		}
		if got.ResetAt == nil || !got.ResetAt.Equal(retry) {
			t.Fatalf("resetAt = %v, want %v", got.ResetAt, retry)
		}
	})

	t.Run("structured 429 json mentioning forbidden text still counts as quota exhaustion", func(t *testing.T) {
		got := ParseOperationalQuotaExhaustion(&OperationalStatus{
			Unavailable:   &yes,
			Status:        "error",
			StatusMessage: `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"quota reached; further calls are forbidden until reset"}}`,
		})
		if !got.Exhausted {
			t.Fatalf("structured code=429 JSON must not be rejected by plain-text auth regex: %+v", got)
		}
	})

	t.Run("google antigravity gemini-claude alias maps to claude family", func(t *testing.T) {
		got := ParseOperationalQuotaExhaustion(&OperationalStatus{
			Unavailable:   &yes,
			Status:        "error",
			StatusMessage: sampleGoogleClaude429,
		})
		if !got.Exhausted || got.Family != "claude" || got.Model != "gemini-claude-opus-4.6" {
			t.Fatalf("gemini-claude model must map to claude family, got %+v", got)
		}
	})

	t.Run("provider rate limit json and plain text fall back to NextRetryAfter", func(t *testing.T) {
		for _, msg := range []string{
			`{"error":{"type":"rate_limit_error","message":"Too many requests"}}`,
			"HTTP 429: rate limit exceeded",
			"usage_limit_reached",
		} {
			got := ParseOperationalQuotaExhaustion(&OperationalStatus{
				Unavailable:    &yes,
				Status:         "error",
				StatusMessage:  msg,
				NextRetryAfter: &retry,
			})
			if !got.Exhausted || got.ResetAt == nil || !got.ResetAt.Equal(retry) {
				t.Fatalf("msg %q: got %+v, want exhausted with NextRetryAfter fallback", msg, got)
			}
		}
	})

	t.Run("limited operational status counts when not auth error", func(t *testing.T) {
		got := ParseOperationalQuotaExhaustion(&OperationalStatus{
			Unavailable: &yes,
			Status:      "limited",
		})
		if !got.Exhausted {
			t.Fatalf("status=limited should be exhausted: %+v", got)
		}
	})

	t.Run("auth permission and non-429 server errors are rejected", func(t *testing.T) {
		cases := []OperationalStatus{
			{Unavailable: &yes, Status: "error", StatusMessage: `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"invalid credentials"}}`},
			{Unavailable: &yes, Status: "error", StatusMessage: `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"quota project denied"}}`},
			{Unavailable: &yes, Status: "error", StatusMessage: "401 Unauthorized: invalid_grant"},
			{Unavailable: &yes, Status: "limited", StatusMessage: "token revoked"},
			{Unavailable: &yes, Status: "error", StatusMessage: "HTTP 500 internal error (request_id=14290)"},
		}
		for _, op := range cases {
			if got := ParseOperationalQuotaExhaustion(&op); got.Exhausted {
				t.Fatalf("non-quota error %q must not be treated as quota exhaustion: %+v", op.StatusMessage, got)
			}
		}
	})
}

func TestOperationalQuotaExhaustionMatchesWindow(t *testing.T) {
	yes := true
	reset := time.Date(2026, 12, 3, 7, 5, 43, 0, time.UTC)
	nearReset := reset.Add(2 * time.Minute)
	nextWeek := reset.Add(7 * 24 * time.Hour)

	rem := func(v float64, r *time.Time) QuotaWindow {
		return QuotaWindow{RemainingPercent: &v, ResetAt: r}
	}

	geminiExhaust := ParseOperationalQuotaExhaustion(&OperationalStatus{
		Unavailable:   &yes,
		Status:        "error",
		StatusMessage: sampleGoogleGemini429,
	})

	if !geminiExhaust.MatchesWindow(rem(0.656, &reset), "gemini", true) {
		t.Fatal("sub-percent gemini window with matching reset should match")
	}
	if !geminiExhaust.MatchesWindow(rem(0.656, &nearReset), "gemini", true) {
		t.Fatal("reset within tolerance should match")
	}
	if geminiExhaust.MatchesWindow(rem(0.656, &reset), "claude", true) {
		t.Fatal("gemini 429 must not match claude family")
	}
	if geminiExhaust.MatchesWindow(rem(5.0, &reset), "gemini", true) {
		t.Fatal("healthy/non-dust window >=5% must not match")
	}
	if geminiExhaust.MatchesWindow(rem(0.656, &nextWeek), "gemini", true) {
		t.Fatal("stale 429 from previous reset cycle must not match new cycle window")
	}

	nan := math.NaN()
	if geminiExhaust.MatchesWindow(QuotaWindow{RemainingPercent: &nan, ResetAt: &reset}, "gemini", true) {
		t.Fatal("NaN remaining must not match")
	}
	if geminiExhaust.MatchesWindow(QuotaWindow{ResetAt: &reset}, "gemini", true) {
		t.Fatal("unmeasured window must not match")
	}

	// Unspecified family in multi-family mode requires matching reset timestamp.
	noFamilyNoReset := OperationalQuotaExhaustion{Exhausted: true}
	if noFamilyNoReset.MatchesWindow(rem(0.4, &reset), "gemini", true) {
		t.Fatal("unspecified family without reset timestamp must not match in multi-family mode")
	}
	if !noFamilyNoReset.MatchesWindow(rem(0.4, &reset), "", false) {
		t.Fatal("single-family provider should match dust window even without reset timestamp")
	}
	noFamilyWithReset := OperationalQuotaExhaustion{Exhausted: true, ResetAt: &reset}
	if !noFamilyWithReset.MatchesWindow(rem(0.4, &reset), "gemini", true) {
		t.Fatal("unspecified family with matching reset timestamp should match")
	}
	if noFamilyWithReset.MatchesWindow(rem(0.4, &nextWeek), "claude", true) {
		t.Fatal("unspecified family with non-matching reset timestamp must not match")
	}
}
