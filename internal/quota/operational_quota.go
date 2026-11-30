package quotamonitor

import (
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"time"
)

const (
	// OperationalExhaustionDustPercent is the maximum residual remaining
	// percentage still treated as operationally exhausted when the upstream
	// serving endpoint actively rejects requests with HTTP 429 / QUOTA_EXHAUSTED
	// for the same window. Google's Antigravity quota summary can report small
	// non-zero fractions (e.g. 0.54%–0.66%) even after serving returns 429
	// RESOURCE_EXHAUSTED until the weekly reset.
	OperationalExhaustionDustPercent = 5.0

	// OperationalExhaustionResetTolerance bounds clock skew and rounding between
	// a 429 payload's quotaResetTimeStamp / next_retry_after and a window's reset_at.
	OperationalExhaustionResetTolerance = 5 * time.Minute
)

// OperationalQuotaExhaustion describes a quota or rate-limit exhaustion signal
// parsed from CLIProxyAPI's auth-file OperationalStatus.
type OperationalQuotaExhaustion struct {
	Exhausted bool
	Family    string     // "gemini", "claude", or "" when unspecified
	Model     string     // upstream model reported in error details, if any
	ResetAt   *time.Time // quotaResetTimeStamp from error payload, falling back to NextRetryAfter
}

var (
	opAuthFailurePattern = regexp.MustCompile(`(?i)\b(unauthenticated|permission_denied|invalid_grant|invalid_api_key|unauthorized|forbidden|account_suspended|revoked|suspended|401|403)\b`)
	opQuotaTextPattern   = regexp.MustCompile(`(?i)\b(resource_exhausted|quota_exhausted|quota_exceeded|insufficient_quota|rate_limit_exceeded|rate_limit_error|usage_limit_reached)\b|individual quota reached|quota reached|too many requests|\brate[- ]limit(?:ed)?\b|\b(?:http|status|code)[\s:=]+429\b`)
)

// AccountDisabled is the single source of truth for whether an account is
// explicitly disabled in CLIProxyAPI (either Operational.Disabled == true or
// Operational.Status == "disabled").
func AccountDisabled(a AccountQuota) bool {
	if a.Operational == nil {
		return false
	}
	if a.Operational.Disabled != nil && *a.Operational.Disabled {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(a.Operational.Status), "disabled")
}

// IsOperationalAuthError reports whether op carries an explicit authentication,
// permission, or suspension error (e.g. HTTP 401/403, UNAUTHENTICATED,
// PERMISSION_DENIED, invalid_grant, revoked, suspended).
func IsOperationalAuthError(op *OperationalStatus) bool {
	if op == nil {
		return false
	}
	msg := strings.TrimSpace(op.StatusMessage)
	if msg == "" {
		return false
	}
	if strings.HasPrefix(msg, "{") {
		var envelope struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
			Error   *struct {
				Code    int    `json:"code"`
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(msg), &envelope); err == nil {
			code := envelope.Code
			errStatus := envelope.Status
			errMsg := envelope.Message
			if envelope.Error != nil {
				if envelope.Error.Code != 0 {
					code = envelope.Error.Code
				}
				if envelope.Error.Status != "" {
					errStatus = envelope.Error.Status
				}
				if envelope.Error.Message != "" {
					errMsg = envelope.Error.Message
				}
			}
			errStatusUp := strings.ToUpper(strings.TrimSpace(errStatus))
			if code == 401 || code == 403 || errStatusUp == "UNAUTHENTICATED" || errStatusUp == "PERMISSION_DENIED" {
				return true
			}
			if code == 429 || errStatusUp == "RESOURCE_EXHAUSTED" {
				return false
			}
			return errMsg != "" && opAuthFailurePattern.MatchString(errMsg)
		}
	}
	return opAuthFailurePattern.MatchString(msg)
}

// IsOperationalQuotaExhausted reports whether op explicitly reflects a quota or
// rate-limit error (e.g. HTTP 429 / RESOURCE_EXHAUSTED / QUOTA_EXHAUSTED) rather
// than a generic or authentication failure.
func IsOperationalQuotaExhausted(op *OperationalStatus) bool {
	return ParseOperationalQuotaExhaustion(op).Exhausted
}

// ParseOperationalQuotaExhaustion inspects op for structured (Google RPC /
// provider JSON) or plain-text quota exhaustion details. Auth/permission errors
// (401/403/UNAUTHENTICATED/invalid_grant) always return Exhausted=false.
func ParseOperationalQuotaExhaustion(op *OperationalStatus) OperationalQuotaExhaustion {
	if op == nil {
		return OperationalQuotaExhaustion{}
	}

	msg := strings.TrimSpace(op.StatusMessage)
	statusLow := strings.ToLower(strings.TrimSpace(op.Status))
	var out OperationalQuotaExhaustion

	parsedJSON := false
	if strings.HasPrefix(msg, "{") {
		var envelope struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Type    string `json:"type"`
			Message string `json:"message"`
			Error   *struct {
				Code    int    `json:"code"`
				Status  string `json:"status"`
				Type    string `json:"type"`
				Message string `json:"message"`
				Details []struct {
					Reason   string         `json:"reason"`
					Metadata map[string]any `json:"metadata"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(msg), &envelope); err == nil {
			parsedJSON = true
			code := envelope.Code
			errStatus := envelope.Status
			errType := envelope.Type
			errMsg := envelope.Message
			if envelope.Error != nil {
				if envelope.Error.Code != 0 {
					code = envelope.Error.Code
				}
				if envelope.Error.Status != "" {
					errStatus = envelope.Error.Status
				}
				if envelope.Error.Type != "" {
					errType = envelope.Error.Type
				}
				if envelope.Error.Message != "" {
					errMsg = envelope.Error.Message
				}
				for _, d := range envelope.Error.Details {
					reason := strings.ToUpper(strings.TrimSpace(d.Reason))
					if reason == "QUOTA_EXHAUSTED" || reason == "RATE_LIMIT_EXCEEDED" {
						out.Exhausted = true
					}
					if d.Metadata != nil {
						if out.Model == "" {
							if m, ok := d.Metadata["model"].(string); ok {
								out.Model = strings.TrimSpace(m)
							}
						}
						if out.ResetAt == nil {
							for _, key := range []string{"quotaResetTimeStamp", "quota_reset_timestamp", "resetAt", "reset_at"} {
								if raw, exists := d.Metadata[key]; exists {
									if ts, ok := parseAnyTimestamp(raw); ok {
										out.ResetAt = ts
										break
									}
								}
							}
						}
					}
				}
			}

			errStatusUp := strings.ToUpper(strings.TrimSpace(errStatus))
			if code == 401 || code == 403 || errStatusUp == "UNAUTHENTICATED" || errStatusUp == "PERMISSION_DENIED" {
				return OperationalQuotaExhaustion{}
			}
			errTypeLow := strings.ToLower(strings.TrimSpace(errType))
			if code == 429 ||
				errStatusUp == "RESOURCE_EXHAUSTED" ||
				errTypeLow == "rate_limit_error" ||
				errTypeLow == "quota_exceeded" ||
				errTypeLow == "insufficient_quota" ||
				errTypeLow == "usage_limit_reached" {
				out.Exhausted = true
			}
			if !out.Exhausted && errMsg != "" {
				if opAuthFailurePattern.MatchString(errMsg) {
					return OperationalQuotaExhaustion{}
				}
				if opQuotaTextPattern.MatchString(errMsg) {
					out.Exhausted = true
				}
			}
			if out.Model != "" {
				out.Family = classifyOperationalModelFamily(out.Model)
			}
		}
	}

	if !parsedJSON && msg != "" {
		if opAuthFailurePattern.MatchString(msg) {
			return OperationalQuotaExhaustion{}
		}
		if !out.Exhausted && opQuotaTextPattern.MatchString(msg) {
			out.Exhausted = true
		}
	}
	if !out.Exhausted && (statusLow == "limited" || statusLow == "rate_limited" || statusLow == "quota_exceeded") {
		out.Exhausted = true
	}

	if !out.Exhausted {
		return OperationalQuotaExhaustion{}
	}
	if out.ResetAt == nil && op.NextRetryAfter != nil {
		ts := *op.NextRetryAfter
		out.ResetAt = &ts
	}
	return out
}

// classifyOperationalModelFamily maps a model name from an upstream error
// payload to its Antigravity quota family ("claude" or "gemini"). Claude/GPT
// models are checked before Gemini because Antigravity aliases Claude models
// with a "gemini-claude-*" prefix.
func classifyOperationalModelFamily(model string) string {
	low := strings.ToLower(strings.TrimSpace(model))
	if low == "" {
		return ""
	}
	if strings.Contains(low, "claude") || strings.Contains(low, "gpt") {
		return "claude"
	}
	if strings.Contains(low, "gemini") {
		return "gemini"
	}
	return ""
}

// MatchesWindow reports whether this operational quota exhaustion applies to w.
// A window matches only when its measured remaining percentage is small dust
// (< OperationalExhaustionDustPercent) and, when both reset timestamps exist,
// they agree within OperationalExhaustionResetTolerance. For multi-family
// providers (Antigravity), mismatched families never match, and an unspecified
// family requires a matching reset timestamp on both sides.
func (e OperationalQuotaExhaustion) MatchesWindow(w QuotaWindow, family string, multiFamily bool) bool {
	if !e.Exhausted {
		return false
	}
	rem, known := operationalWindowRemaining(w)
	if !known || rem >= OperationalExhaustionDustPercent {
		return false
	}
	if multiFamily {
		if e.Family != "" && !strings.EqualFold(e.Family, family) {
			return false
		}
		if e.Family == "" && (e.ResetAt == nil || w.ResetAt == nil) {
			return false
		}
	}
	if e.ResetAt != nil && w.ResetAt != nil {
		diff := w.ResetAt.Sub(*e.ResetAt)
		if diff < 0 {
			diff = -diff
		}
		if diff > OperationalExhaustionResetTolerance {
			return false
		}
	}
	return true
}

func operationalWindowRemaining(w QuotaWindow) (float64, bool) {
	if (w.LimitReached != nil && *w.LimitReached) || (w.Allowed != nil && !*w.Allowed) {
		return 0, true
	}
	if w.RemainingPercent != nil && !math.IsNaN(*w.RemainingPercent) && !math.IsInf(*w.RemainingPercent, 0) {
		v := *w.RemainingPercent
		if v < 0 {
			v = 0
		} else if v > 100 {
			v = 100
		}
		return v, true
	}
	if w.UsedPercent != nil && !math.IsNaN(*w.UsedPercent) && !math.IsInf(*w.UsedPercent, 0) {
		v := 100 - *w.UsedPercent
		if v < 0 {
			v = 0
		} else if v > 100 {
			v = 100
		}
		return v, true
	}
	return 0, false
}
