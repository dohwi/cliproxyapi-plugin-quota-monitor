package quotamonitor

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	CodexFiveHour = "five-hour"
	CodexWeekly   = "weekly"
)

var codexWindowSeparators = strings.NewReplacer("_", "-", " ", "-")

func codexWindowName(name string) string {
	return codexWindowSeparators.Replace(strings.ToLower(strings.TrimSpace(name)))
}

func codexDurationLabel(name string) string {
	switch name {
	case "5h", "5-hour", "5-hours", "five-hour", "five-hours":
		return CodexFiveHour
	case "7d", "7-day", "7-days", "seven-day", "seven-days", "week", "weekly":
		return CodexWeekly
	}
	return ""
}

func codexSlotKind(name string) string {
	switch name {
	case "primary", "primary-window", "primary-limit":
		return CodexFiveHour
	case "secondary", "secondary-window", "secondary-limit":
		return CodexWeekly
	}
	return ""
}

// SameCodexWindowSlot reports whether two observations use the same positional
// account-wide slot, independently of its metering period.
func SameCodexWindowSlot(a, b QuotaWindow) bool {
	slot := codexSlotKind(codexWindowName(a.Name))
	return slot != "" && slot == codexSlotKind(codexWindowName(b.Name))
}

// IsCodexAccountWindow distinguishes the two account-wide slots from scoped
// limits such as code review or a specific model's primary quota.
func IsCodexAccountWindow(w QuotaWindow) bool {
	name := codexWindowName(w.Name)
	return codexSlotKind(name) != "" || codexDurationLabel(name) != ""
}

const (
	maxCodexFeatureSlugLen = 28
	maxCodexScopedKeySlug  = 36
)

// sanitizeCodexFeatureSlugBounded reduces a feature/limit identifier to a
// bounded lowercase ASCII slug suitable for synthetic window name prefixes.
func sanitizeCodexFeatureSlugBounded(raw string, maxLen int) string {
	var b strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= maxLen {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func sanitizeCodexFeatureSlug(raw string) string {
	return sanitizeCodexFeatureSlugBounded(raw, maxCodexFeatureSlugLen)
}

func isCodexReservedAccountPrefix(norm string) bool {
	if norm == "" {
		return true
	}
	if codexSlotKind(norm) != "" || codexDurationLabel(norm) != "" {
		return true
	}
	switch norm {
	case "codex", "codex-other", "default", "premium", "standard", "general", "account", "plan", "main", "primary-limit", "secondary-limit":
		return true
	}
	if NormalizeCodexPlanType(norm) != "" {
		return true
	}
	if trimmed := strings.TrimPrefix(norm, "codex-"); trimmed != "" && trimmed != norm {
		return isCodexReservedAccountPrefix(trimmed)
	}
	return false
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// codexKnownFeatureIdentity matches explicitly known non-account Codex feature
// surfaces that can overload bare x-codex-primary/secondary-* headers or appear
// in WHAM additional_rate_limits.
func codexKnownFeatureIdentity(norm string) (prefix, label string, ok bool) {
	if norm == "" {
		return "", "", false
	}
	trimmed := strings.TrimPrefix(norm, "codex-")
	if trimmed != "" {
		norm = trimmed
	}
	switch {
	case norm == "imagegen" || strings.HasPrefix(norm, "imagegen-") ||
		norm == "image-gen" || strings.HasPrefix(norm, "image-gen-") ||
		norm == "image-generation" || strings.HasPrefix(norm, "image-generation-") ||
		norm == "gpt-image" || strings.HasPrefix(norm, "gpt-image-") ||
		norm == "chatgpt-image" || strings.HasPrefix(norm, "chatgpt-image-"):
		return "imagegen", "GPT Image", true
	case norm == "code-review" || strings.HasPrefix(norm, "code-review-") ||
		norm == "codereview" || strings.HasPrefix(norm, "codereview-"):
		return "code-review", "Code Review", true
	}
	return "", "", false
}

// CodexScopedActiveLimit classifies x-codex-active-limit using a strict
// whitelist of known feature surfaces (image generation, code review) whose
// endpoints overload bare x-codex-primary/secondary-* headers. Unknown or
// general values (including codex_bengalfox, codex_other, codex_premium) return
// scoped=false so real account-wide 5h/weekly headers are never remapped away.
func CodexScopedActiveLimit(activeLimit string) (prefix, limitName string, scoped bool) {
	norm := codexWindowName(activeLimit)
	if isCodexReservedAccountPrefix(norm) {
		return "", "", false
	}
	return codexKnownFeatureIdentity(norm)
}

// CodexScopedPrefixFromFeature derives a canonical scoped window prefix and
// safe display label from a WHAM additional_rate_limits entry's limit_name and
// metered_feature. Redundant "codex-" prefixes are stripped so WHAM entries
// align with passive x-codex-<feature>-* headers (e.g. codex_bengalfox -> bengalfox).
func CodexScopedPrefixFromFeature(limitName, meteredFeature string) (prefix, displayName string) {
	for _, candidate := range []string{meteredFeature, limitName} {
		norm := codexWindowName(candidate)
		if p, lbl, ok := codexKnownFeatureIdentity(norm); ok {
			return p, lbl
		}
	}
	rawLabel := strings.TrimSpace(limitName)
	if rawLabel == "" {
		rawLabel = strings.TrimSpace(meteredFeature)
	}
	rawSlugSource := strings.TrimSpace(meteredFeature)
	if rawSlugSource == "" {
		rawSlugSource = rawLabel
	}
	slug := sanitizeCodexFeatureSlug(rawSlugSource)
	if trimmed := strings.TrimPrefix(slug, "codex-"); trimmed != "" && trimmed != slug && !isCodexReservedAccountPrefix(trimmed) {
		slug = trimmed
	}
	if slug == "" || isCodexReservedAccountPrefix(slug) {
		slug = "additional"
	}
	return slug, safeCodexLimitLabel(rawLabel)
}

// CodexActiveLimitScope classifies who owns top-level admission flags
// (x-codex-allowed, x-codex-limit-reached, retry-after) on a Codex response.
// Reserved/general tokens (empty, "codex", "codex_other", plan names, slot
// names) return isAccount=true; feature limits ("imagegen_premium",
// "codex_bengalfox", "code_review", etc.) return the canonical feature prefix
// and isAccount=false so feature 429s never clamp healthy account 5h/7d windows.
func CodexActiveLimitScope(activeLimit string) (prefix string, isAccount bool) {
	norm := codexWindowName(activeLimit)
	if isCodexReservedAccountPrefix(norm) {
		return "", true
	}
	p, _ := CodexScopedPrefixFromFeature("", activeLimit)
	return p, false
}

// CodexScopedWindowKey returns a stable merge identity for non-account Codex
// windows that is invariant to WindowMinutes and LimitName differences between
// passive HTTP headers and active WHAM additional_rate_limits.
func CodexScopedWindowKey(w QuotaWindow) string {
	norm := codexWindowName(w.Name)
	slot := "primary"
	feat := norm
	switch {
	case strings.HasSuffix(norm, "-primary"):
		slot = "primary"
		feat = strings.TrimSuffix(norm, "-primary")
	case strings.HasSuffix(norm, "-secondary"):
		slot = "secondary"
		feat = strings.TrimSuffix(norm, "-secondary")
	}
	feat = sanitizeCodexFeatureSlugBounded(feat, maxCodexScopedKeySlug)
	if trimmed := strings.TrimPrefix(feat, "codex-"); trimmed != "" && trimmed != feat {
		feat = trimmed
	}
	// Canonicalize known feature aliases and websocket additional-* Spark spellings
	// so passive websocket headers unify cleanly with HTTP/WHAM additional_rate_limits,
	// while preserving trailing numeric disambiguation suffixes (e.g. bengalfox-2).
	if stripped := strings.TrimPrefix(feat, "additional-"); stripped != "" && stripped != feat {
		feat = stripped
	}
	numSuffix := ""
	featBase := feat
	if idx := strings.LastIndexByte(feat, '-'); idx > 0 && isDigitsOnly(feat[idx+1:]) {
		featBase = feat[:idx]
		numSuffix = feat[idx:]
	}
	if strings.Contains(featBase, "codex-spark") || strings.Contains(codexWindowName(w.LimitName), "codex-spark") {
		feat = "bengalfox" + numSuffix
	} else if p, _, ok := codexKnownFeatureIdentity(featBase); ok {
		feat = p + numSuffix
	}
	if feat == "" {
		feat = "additional"
	}
	return "codex:scoped:" + feat + "-" + slot
}

// CodexWindowScope returns "" for account-wide Codex windows and the canonical
// feature scope (e.g. "imagegen", "code-review", "bengalfox") for scoped windows.
func CodexWindowScope(w QuotaWindow) string {
	if IsCodexAccountWindow(w) {
		return ""
	}
	key := strings.TrimPrefix(CodexScopedWindowKey(w), "codex:scoped:")
	key = strings.TrimSuffix(key, "-primary")
	key = strings.TrimSuffix(key, "-secondary")
	return key
}

// HasMeasuredCodexAccountWindow reports whether windows contains at least one
// account-wide 5h/weekly Codex window with a measured observation.
func HasMeasuredCodexAccountWindow(windows []QuotaWindow) bool {
	for _, w := range windows {
		if !IsCodexAccountWindow(w) || CodexWindowKind(w) == "" {
			continue
		}
		if HasMeasuredQuotaWindow([]QuotaWindow{w}) {
			return true
		}
	}
	return false
}

// HasMeasuredCodexRateLimitWindow reports whether a top-level WHAM rate_limit
// response contains any measured account-slot window (including non-standard
// plan durations such as 60m, while excluding additional_rate_limits scoped rows).
func HasMeasuredCodexRateLimitWindow(windows []QuotaWindow) bool {
	for _, w := range windows {
		if !IsCodexAccountWindow(w) {
			continue
		}
		if HasMeasuredQuotaWindow([]QuotaWindow{w}) {
			return true
		}
	}
	return false
}

// IsCodexFeatureScopedWindow reports whether w is an explicitly feature-scoped
// Codex limit (e.g. imagegen-primary, code-review, bengalfox-primary, or any
// synthetic <feature>-primary/secondary window from WHAM additional_rate_limits).
// Unlike !IsCodexAccountWindow, it does not misclassify descriptive account
// window names (such as "5-hour request limit") or legacy test windows ("overage")
// as feature-scoped limits.
func IsCodexFeatureScopedWindow(w QuotaWindow) bool {
	if IsCodexAccountWindow(w) {
		return false
	}
	norm := codexWindowName(w.Name)
	if norm == "" {
		return false
	}
	if strings.HasSuffix(norm, "-primary") || strings.HasSuffix(norm, "-secondary") {
		return true
	}
	if _, _, ok := codexKnownFeatureIdentity(norm); ok {
		return true
	}
	trimmed := strings.TrimPrefix(norm, "codex-")
	if trimmed == "bengalfox" || strings.HasPrefix(trimmed, "bengalfox-") {
		return true
	}
	return strings.TrimSpace(w.LimitName) != ""
}

func isCodexWindowExhausted(w QuotaWindow) bool {
	return (w.LimitReached != nil && *w.LimitReached) ||
		(w.Allowed != nil && !*w.Allowed) ||
		(w.RemainingPercent != nil && *w.RemainingPercent <= 0) ||
		(w.UsedPercent != nil && *w.UsedPercent >= 100)
}

// HasExhaustedCodexScopeWindow reports whether activeLimit names a feature
// scope (non-account) AND windows contains an exhausted window in that exact
// scope.
func HasExhaustedCodexScopeWindow(windows []QuotaWindow, activeLimit string) bool {
	scope, isAccount := CodexActiveLimitScope(activeLimit)
	if isAccount || scope == "" {
		return false
	}
	for _, w := range windows {
		if !IsCodexAccountWindow(w) && CodexWindowScope(w) == scope && isCodexWindowExhausted(w) {
			return true
		}
	}
	return false
}

// IsCodexScopedOperationalRejection reports whether a Codex account's
// operational unavailable/quota-exhausted state is attributable strictly to a
// feature-scoped limit (such as GPT Image 429 or Spark 429), without requiring
// measured 5h/7d account windows to exist yet. Auth failures, non-quota errors,
// exhausted account windows, and uncorroborated or reset-mismatched host blocks
// always return false so genuine account outages are never masked.
func IsCodexScopedOperationalRejection(a AccountQuota) bool {
	if !strings.EqualFold(strings.TrimSpace(a.Provider), "codex") {
		return false
	}
	if a.Status == StatusError || strings.EqualFold(strings.TrimSpace(a.ErrorKind), "auth") {
		return false
	}
	if IsOperationalAuthError(a.Operational) {
		return false
	}
	// If any account-wide 5h/weekly window is exhausted, the block is account-wide.
	for _, w := range a.Windows {
		if IsCodexAccountWindow(w) && CodexWindowKind(w) != "" && isCodexWindowExhausted(w) {
			return false
		}
	}
	// Explicit non-quota status messages (e.g. 500, account suspended, invalid_grant)
	// must never be dismissed as a scoped feature limit. Verified quota-exhaustion
	// errors (even when the host labels status="error" with 429 usage_limit_reached)
	// proceed to scope matching below.
	opExhaust := ParseOperationalQuotaExhaustion(a.Operational)
	if a.Operational != nil {
		opStatus := strings.ToLower(strings.TrimSpace(a.Operational.Status))
		if opStatus == "disabled" {
			return false
		}
		if opStatus == "error" && !opExhaust.Exhausted {
			return false
		}
		if msg := strings.TrimSpace(a.Operational.StatusMessage); msg != "" && !opExhaust.Exhausted {
			return false
		}
	}
	opReset := opExhaust.ResetAt
	if opReset == nil && a.Operational != nil {
		opReset = a.Operational.NextRetryAfter
	}
	// If the operational reset timestamp matches an account-wide 5h/7d window,
	// treat it as an account-wide limit rather than a feature-scoped block.
	if opReset != nil {
		for _, w := range a.Windows {
			if !IsCodexAccountWindow(w) || CodexWindowKind(w) == "" || w.ResetAt == nil {
				continue
			}
			diff := w.ResetAt.Sub(*opReset)
			if diff < 0 {
				diff = -diff
			}
			if diff <= OperationalExhaustionResetTolerance {
				return false
			}
		}
	}
	// Determine whether opReset is purely a short host retry backoff (<=30m from
	// the latest account or scoped observation time, with no separate reset parsed
	// from StatusMessage).
	shortHostBackoff := false
	if a.Operational != nil && a.Operational.NextRetryAfter != nil &&
		(opExhaust.ResetAt == nil || opExhaust.ResetAt.Equal(*a.Operational.NextRetryAfter)) {
		var ref time.Time
		for _, ts := range []*time.Time{a.LastSuccessAt, a.ObservedAt, a.ScopedObservedAt} {
			if ts != nil && ts.After(ref) {
				ref = *ts
			}
		}
		if !ref.IsZero() {
			delta := a.Operational.NextRetryAfter.Sub(ref)
			if delta >= -time.Minute && delta <= 30*time.Minute {
				shortHostBackoff = true
			}
		}
	}
	// Corroborate via active feature scope matching an exhausted window of that
	// exact scope. When an explicit non-backoff operational reset exists, require
	// a matching w.ResetAt so an unrelated long block is never masked.
	activePrefix, activeIsAccount := CodexActiveLimitScope(a.ActiveLimit)
	if !activeIsAccount && activePrefix != "" {
		for _, w := range a.Windows {
			if IsCodexAccountWindow(w) || CodexWindowScope(w) != activePrefix || !isCodexWindowExhausted(w) {
				continue
			}
			if opReset == nil || shortHostBackoff {
				return true
			}
			if w.ResetAt == nil {
				continue
			}
			diff := w.ResetAt.Sub(*opReset)
			if diff < 0 {
				diff = -diff
			}
			if diff <= OperationalExhaustionResetTolerance {
				return true
			}
		}
	}
	// Fallback: even without ActiveLimit, an exhausted scoped window whose ResetAt
	// agrees with the operational reset timestamp proves the block is scoped.
	if opReset != nil {
		for _, w := range a.Windows {
			if IsCodexAccountWindow(w) || !isCodexWindowExhausted(w) || w.ResetAt == nil {
				continue
			}
			diff := w.ResetAt.Sub(*opReset)
			if diff < 0 {
				diff = -diff
			}
			if diff <= OperationalExhaustionResetTolerance {
				return true
			}
		}
	}
	return false
}

// IsCodexScopedOperationalBlock reports whether a Codex account's operational
// unavailable/quota-exhausted state is attributable strictly to a feature-scoped
// limit while the account-wide 5h/7d quota is measured and healthy.
func IsCodexScopedOperationalBlock(a AccountQuota) bool {
	if !IsCodexScopedOperationalRejection(a) {
		return false
	}
	for _, w := range a.Windows {
		if !IsCodexAccountWindow(w) || CodexWindowKind(w) == "" {
			continue
		}
		if (w.RemainingPercent != nil && *w.RemainingPercent > 0) || (w.UsedPercent != nil && *w.UsedPercent < 100) {
			return true
		}
	}
	return false
}

func safeCodexLimitLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		rLen := utf8.RuneLen(r)
		if rLen < 0 || b.Len()+rLen > 64 {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// CodexWindowKind uses the full metering period, never the time until reset.
// WHAM can put the weekly limit in primary on accounts without a 5h window.
// Slot names are a legacy fallback when the period was not reported.
func CodexWindowKind(w QuotaWindow) string {
	if w.WindowMinutes != nil {
		switch *w.WindowMinutes {
		case 300:
			return CodexFiveHour
		case 10080:
			return CodexWeekly
		default:
			return ""
		}
	}
	name := codexWindowName(w.Name)
	if kind := codexDurationLabel(name); kind != "" {
		return kind
	}
	if kind := codexDurationLabel(codexWindowName(w.LimitName)); kind != "" {
		return kind
	}
	if kind := codexSlotKind(name); kind != "" {
		return kind
	}
	if strings.HasSuffix(name, "-primary") {
		return CodexFiveHour
	}
	if strings.HasSuffix(name, "-secondary") {
		return CodexWeekly
	}
	return ""
}

// DistinctCodexWindows preserves wire names and scoped limits. For each
// account-wide period, prefer a measured duration over a positional fallback.
// A zero-length account slot is a placeholder, not a metered quota.
func DistinctCodexWindows(windows []QuotaWindow) []QuotaWindow {
	chosen := make(map[string]int, 2)
	for i, w := range windows {
		if kind := CodexWindowKind(w); kind != "" && IsCodexAccountWindow(w) {
			if j, ok := chosen[kind]; !ok || (windows[j].WindowMinutes == nil && w.WindowMinutes != nil) {
				chosen[kind] = i
			}
		}
	}
	var out []QuotaWindow
	for i, w := range windows {
		if IsCodexAccountWindow(w) {
			if w.WindowMinutes != nil && *w.WindowMinutes == 0 {
				continue
			}
			if j, ok := chosen[CodexWindowKind(w)]; ok && i != j {
				continue
			}
		}
		out = append(out, w)
	}
	return out
}
