# Quota remaining overview and account refresh

The quota-monitor plugin serves its cached quota data to the dashboard through
management-authenticated routes (the dashboard asks the operator for the
management key). Snapshot reads remain read-only.

## Snapshot

`GET /v0/management/plugins/quota-monitor/data/accounts`

In addition to the existing account windows, the response includes a server-side
`overview` grouped by provider and model family. It covers all non-disabled
accounts, not just the most recently used account. Antigravity Gemini and Claude
allowances are reported separately. Remaining percentages describe the most
constrained known allowance; percentages across different accounts are never
added. Unknown allowances stay unknown, and stale data is explicitly marked.
Overage billing and code-review allowances are excluded from subscription usage.
For Codex, a reported window duration takes precedence over the `primary` or
`secondary` slot name. Accounts with only a weekly window have no 5-hour row;
their weekly value also contributes to the server-side `availability` summary. The
reset countdown is not used to infer the window duration.
For official Claude accounts, an explicit `null` for `five_hour` or `seven_day`
clears the corresponding cached window. Partial or failed responses do not
clear it. For Antigravity, a reported period takes precedence over the bucket
label. A missing bucket stays visibly unreported in the card, because a partial
provider response does not establish that the account has no such limit.
For all supported providers, the `availability` summary excludes unmeasured windows
and uses a measured weekly quota when no measured 5-hour quota is available.
This is quota utilization, not an estimate of remaining tokens or money.
The dashboard does not draw this pooled summary; it shows remaining quota per
account card. The field stays in the response for other consumers such as the
host tab bar.

## Explicit refresh

- All accounts: `POST /v0/management/plugins/quota-monitor/data/refresh?confirm=1`
- One account: `POST /v0/management/plugins/quota-monitor/data/refresh?confirm=1&account_key=<URL-encoded snapshot key>`
- Management force path: `POST /v0/management/plugins/quota-monitor/refresh?account_key=<key>`

The confirmed refresh is an explicit action and must never be automatically
polled. The key is an existing opaque snapshot identity, not an auth index, token
or upstream URL.

An individual refresh probes only that account and retains every other account's
data. It does not scan the auth directory, refresh account inventory or renew the
whole snapshot's freshness timestamp. A failed probe preserves last-good quota
and marks only the target as stale/error. Use full refresh to discover account
additions or deletions.

Individual refreshes have a 30-second per-account cooldown, including failures.
They share the collection flight with background/full refresh work to prevent
older batches overwriting the account patch. A busy collection returns `409`;
unknown keys return `404`, unsupported/disabled accounts `422`, cooldown `429`,
and an unconfigured plugin `503`. Malformed or unconfirmed requests
return `400`. A completed attempt returns `200` with `refreshed: true|false`;
clients must inspect this field, not just HTTP success. Upstream error details
are not returned.

The dashboard offers both full refresh and per-account buttons, showing progress,
cooldown and result feedback. Overview data stays global when account filters are
changed.
