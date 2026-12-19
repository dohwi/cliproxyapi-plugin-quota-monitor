package availability

import (
	"sort"
	"strings"

	quotamonitor "quota-monitor/internal/quota"
)

func accountIsDisabled(a quotamonitor.AccountQuota) bool {
	return quotamonitor.AccountDisabled(a)
}

// tierRank orders subscription tiers within a provider (lower is higher tier);
// unknown plans sort last.
func tierRank(provider, plan string) int {
	p := strings.ToLower(strings.TrimSpace(provider))
	t := quotamonitor.NormalizePlanType(p, plan)
	switch p {
	case "claude":
		switch t {
		case "ultra":
			return 0
		case "max":
			return 1
		case "enterprise":
			return 2
		case "team":
			return 3
		case "pro":
			return 4
		case "free":
			return 5
		default:
			return 99
		}
	case "codex":
		switch t {
		case "pro_500":
			return 0
		case "pro_200":
			return 1
		case "pro_100":
			return 2
		case "enterprise":
			return 3
		case "team":
			return 4
		case "edu":
			return 5
		case "plus":
			return 6
		case "k12":
			return 7
		case "go":
			return 8
		case "free":
			return 9
		default:
			return 99
		}
	case quotamonitor.MistralVibeProvider:
		switch t {
		case "enterprise":
			return 0
		case "team":
			return 1
		case "pro":
			return 2
		case "edu":
			return 3
		case "free":
			return 4
		default:
			return 99
		}
	case "antigravity":
		switch t {
		case "ultra":
			return 0
		case "ultra-lite":
			return 1
		case "pro":
			return 2
		case "plus":
			return 3
		case "standard":
			return 4
		case "free":
			return 5
		default:
			return 99
		}
	default:
		return 99
	}
}

type modelPool struct {
	sig             string
	sortModelCount  int
	exactModelCount int
	isLite          bool
	bestRank        int
	accounts        []quotamonitor.AccountQuota // contributing accounts for availability math
	allAccounts     []quotamonitor.AccountQuota // all non-disabled accounts in this pool (for stable topology/labels)
}

func accountModelPoolMeta(provName string, a quotamonitor.AccountQuota) (sig string, sortCount, exactCount int, isLite bool, exact bool) {
	norm := quotamonitor.NormalizeModelList(a.Models)
	if provName == "antigravity" {
		if len(norm) > 0 {
			// Partition Antigravity pools by frontier model capability rather than
			// raw full-catalog hash: CLIProxyAPI refreshes antigravity_capability_hints
			// per account on a staggered 3-hour timer, so non-frontier/legacy catalog
			// drift (e.g. claude-4.6 or image models dropping on one account before its
			// sibling) must not split identical-tier accounts into duplicate chips.
			frontier := quotamonitor.AntigravityFrontierModels(norm)
			if len(frontier) > 0 {
				return quotamonitor.ModelSetSignature(frontier), len(frontier), len(norm), false, true
			}
			return "ag:lite", 1, len(norm), true, true
		}
		switch quotamonitor.NormalizeAntigravityTier(a.ModelTier) {
		case quotamonitor.AntigravityTierFull:
			return "ag:full", 1000, 0, false, false
		case quotamonitor.AntigravityTierLite:
			return "ag:lite", 1, 0, true, false
		}
		return "", 0, 0, false, false
	}
	if len(norm) > 0 {
		return quotamonitor.ModelSetSignature(norm), len(norm), len(norm), false, true
	}
	return "", 0, 0, false, false
}

// partitionProviderPools derives stable model-set pool topology across all
// non-disabled accounts of a provider. Every non-disabled account stays in its
// pool regardless of transient errors or quota exhaustion so pool identities
// and account counts never fluctuate on health changes.
func partitionProviderPools(accounts []quotamonitor.AccountQuota, provName string) ([]modelPool, bool) {
	type taggedAccount struct {
		acc      quotamonitor.AccountQuota
		sig      string
		sortCnt  int
		exactCnt int
		isLite   bool
		exact    bool
	}
	var fleet []taggedAccount
	hasExactFull := false
	hasExactLite := false
	for _, a := range accounts {
		if !strings.EqualFold(strings.TrimSpace(a.Provider), provName) {
			continue
		}
		if accountIsDisabled(a) {
			continue
		}
		sig, sortCnt, exactCnt, isLite, exact := accountModelPoolMeta(provName, a)
		if exact {
			if isLite {
				hasExactLite = true
			} else {
				hasExactFull = true
			}
		}
		fleet = append(fleet, taggedAccount{
			acc: a, sig: sig, sortCnt: sortCnt, exactCnt: exactCnt, isLite: isLite, exact: exact,
		})
	}
	if len(fleet) == 0 {
		return nil, false
	}

	bySig := make(map[string]*modelPool)
	var tierAttach []taggedAccount
	var unknown []taggedAccount
	var allFleet []quotamonitor.AccountQuota

	for _, item := range fleet {
		allFleet = append(allFleet, item.acc)
		if item.sig == "" {
			unknown = append(unknown, item)
			continue
		}
		// Never create a phantom synthetic "ag:full"/"ag:lite" pool when an exact
		// model-set pool of the same lite/full class already exists in the fleet.
		if !item.exact && provName == "antigravity" && ((item.isLite && hasExactLite) || (!item.isLite && hasExactFull)) {
			tierAttach = append(tierAttach, item)
			continue
		}
		p := bySig[item.sig]
		rank := tierRank(provName, quotamonitor.NormalizePlanType(item.acc.Provider, item.acc.PlanType))
		if p == nil {
			p = &modelPool{
				sig: item.sig, sortModelCount: item.sortCnt, exactModelCount: item.exactCnt,
				isLite: item.isLite, bestRank: rank,
			}
			bySig[item.sig] = p
		} else {
			if item.sortCnt > p.sortModelCount {
				p.sortModelCount = item.sortCnt
			}
			if item.exactCnt > p.exactModelCount {
				p.exactModelCount = item.exactCnt
			}
			if rank < p.bestRank {
				p.bestRank = rank
			}
		}
		p.allAccounts = append(p.allAccounts, item.acc)
		p.accounts = append(p.accounts, item.acc)
	}

	if len(bySig) <= 1 {
		isLite := false
		sortModelCount := 0
		exactModelCount := 0
		sig := ""
		for _, p := range bySig {
			isLite = p.isLite
			sortModelCount = p.sortModelCount
			exactModelCount = p.exactModelCount
			sig = p.sig
		}
		return []modelPool{{
			sig: sig, sortModelCount: sortModelCount, exactModelCount: exactModelCount,
			isLite: isLite, accounts: allFleet, allAccounts: allFleet,
		}}, false
	}

	pools := make([]modelPool, 0, len(bySig))
	for _, p := range bySig {
		pools = append(pools, *p)
	}
	sort.Slice(pools, func(i, j int) bool {
		if provName == "antigravity" && pools[i].isLite != pools[j].isLite {
			return !pools[i].isLite
		}
		if pools[i].sortModelCount != pools[j].sortModelCount {
			return pools[i].sortModelCount > pools[j].sortModelCount
		}
		if pools[i].bestRank != pools[j].bestRank {
			return pools[i].bestRank < pools[j].bestRank
		}
		if len(pools[i].allAccounts) != len(pools[j].allAccounts) {
			return len(pools[i].allAccounts) > len(pools[j].allAccounts)
		}
		return pools[i].sig < pools[j].sig
	})
	for _, item := range tierAttach {
		target := 0
		for idx := range pools {
			if pools[idx].isLite == item.isLite {
				target = idx
				break
			}
		}
		pools[target].allAccounts = append(pools[target].allAccounts, item.acc)
		pools[target].accounts = append(pools[target].accounts, item.acc)
	}
	for _, item := range unknown {
		pools[0].allAccounts = append(pools[0].allAccounts, item.acc)
		pools[0].accounts = append(pools[0].accounts, item.acc)
	}
	return pools, true
}

// AccountPoolKeys maps each account's AccountKey to its canonical provider+pool
// unit key using the exact same non-disabled pool topology as Compute. Two
// accounts placed in the same displayed availability pool always share the same
// unit key (even when one falls back via tierAttach or unknown), while distinct
// model pools get distinct unit keys so each pool can highlight its own active
// account.
func AccountPoolKeys(accounts []quotamonitor.AccountQuota) map[string]string {
	keys := make(map[string]string, len(accounts))
	seenProv := make(map[string]bool)
	for _, a := range accounts {
		prov := strings.ToLower(strings.TrimSpace(a.Provider))
		if prov == "" || seenProv[prov] {
			continue
		}
		seenProv[prov] = true
		pools, split := partitionProviderPools(accounts, prov)
		if !split {
			for _, p := range pools {
				for _, acc := range p.allAccounts {
					if acc.AccountKey != "" {
						keys[acc.AccountKey] = prov
					}
				}
			}
			continue
		}
		for _, p := range pools {
			unitKey := prov
			if p.sig != "" {
				unitKey = prov + ":" + p.sig
			}
			for _, acc := range p.allAccounts {
				if acc.AccountKey != "" {
					keys[acc.AccountKey] = unitKey
				}
			}
		}
	}
	return keys
}

// When colliding Antigravity pools share the same base tier (e.g. own paid
// "AI Ultra" with Claude 5.5 vs non-owner/family "AI Ultra" without Claude),
// distinguish the Gemini-only pool semantically as "<tier> (Gemini)" instead
// of appending cryptic model counts like "(6)" / "(4)".

// Check whether exactModelCount distinguishes colliding pools with the same base tag.
