<p align="center"><img src="logo.png" width="96" alt=""></p>

<p align="center"><b>English</b> · <a href="README.ko.md">한국어</a></p>

<div align="center">
  <h1>cliproxyapi-plugin-quota-monitor</h1>
  <p>A native Go plugin for CLIProxyAPI that monitors provider account quotas and credits, with a responsive bilingual (English/Korean) dashboard.</p>

  <p>
    <a href="https://go.dev" target="_blank" rel="noreferrer"><img src="https://img.shields.io/badge/Go-1.26.12-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.26.12" /></a>
    <a href="https://github.com/dohwi/cliproxyapi-plugin-quota-monitor/actions/workflows/verify.yml" target="_blank" rel="noreferrer"><img src="https://img.shields.io/github/actions/workflow/status/dohwi/cliproxyapi-plugin-quota-monitor/verify.yml?branch=main&style=flat-square&label=verify" alt="Verify workflow status" /></a>
    <a href="LICENSE" target="_blank" rel="noreferrer"><img src="https://img.shields.io/badge/License-MIT-yellow?style=flat-square" alt="MIT License" /></a>
  </p>

  <p><a href="#preview">Preview</a> · <a href="#features">Features</a> · <a href="#getting-started">Getting Started</a> · <a href="#routes">Routes</a> · <a href="#language">Language</a> · <a href="docs/contract.md">Contract</a></p>
</div>

---

## Overview

`cliproxyapi-plugin-quota-monitor` is a `c-shared` C ABI native Go plugin that the CLIProxyAPI host loads directly. It periodically and safely collects the remaining quota, reset schedule, active/disabled state and available credit balance of your registered AI provider accounts, and serves them through a self-contained responsive dashboard and a management API.

## Preview

| Desktop Dashboard | Mobile View |
| :---: | :---: |
| <img src="docs/assets/quota-desktop.en.png" alt="Account quota dashboard: status summary, per-account limits and reset times" width="100%" /> | <img src="docs/assets/quota-mobile.en.png" alt="Account quota dashboard on mobile" width="100%" /> |

## Features

- **Per-account quota and credit tracking**: remaining percentage per window, reset time and credit balance for Claude, Codex, Antigravity and Mistral Vibe (monthly allowance and workspace API budget, via the mistral-bridge plugin).
- **Antigravity subscription badges**: AI Ultra, AI Ultra Lite, AI Pro, AI Plus, Standard and Free. `loadCodeAssist` paid tiers take precedence over current tiers. Unknown paid tiers stay unlabeled, even in the limited model pool.
- **Automatic endpoint grouping**: each account's `proxy_url` in the CLIProxyAPI auth directory is read (read-only) and its proxy host name is shown as the account's endpoint, e.g. `direct`, `warp1`, `my-proxy`. Names are discovered from your data, so no configuration is needed; the Endpoint filter and card label only appear when accounts use more than one endpoint. Only single-word host names are shown; accounts whose endpoint cannot be labelled (IP addresses, dotted domains, credentials in the URL, malformed values) are shown as `direct`. The plugin never changes routing: the proxy itself is applied by CLIProxyAPI.
- **Recently used account highlight**: visually marks the account that most recently handled traffic through the proxy.
- **Bounded collection**: per-account probe schedule, a single background worker, timeouts and concurrency limits keep provider APIs from being overloaded.
- **Refresh consistency**: generation-based cache management stops a stale asynchronous probe from overwriting newer data.
- **Self-contained responsive dashboard**: plain HTML/CSS/JS with self-hosted WOFF2 fonts (SUIT, Manrope). No CDN and no chart library.
- **English, Korean and Simplified Chinese UI**: follows the CLIProxyAPI console language by default, with a language menu in the dashboard header (see [Language](#language)).
- **Authenticated data, static shell**: the unauthenticated `/v0/resource` prefix serves only the page and fonts; quota data and the explicit refresh (30-second global cooldown) require the management key (see [Security](SECURITY.md)).

## Tech Stack

| Domain | Technology / Specification |
|---|---|
| Runtime & ABI | Go 1.26.12, cgo, C shared library (`.so` / `.dylib` / `.dll`) |
| Host Integration | CLIProxyAPI Plugin C ABI (`v0` management/resource routes) |
| Embedded UI | HTML5, Vanilla JavaScript, CSS Grid/Flexbox |
| Bundled Typography | SUIT Regular/SemiBold, Manrope Variable (self-hosted WOFF2) |
| Verification | Go race/vet, Node layout, i18n and auth-gate tests, native C smoke test (`dlopen` / `LoadLibrary`) on every platform |

## Getting Started

The plugin is a CGO `c-shared` library, so build it natively on the platform you target (Linux, macOS or Windows; amd64 or arm64) with a C compiler (gcc or clang).

Bootstrap the local runtimes with [mise](https://mise.jdx.dev):

```bash
# Managed runtimes
mise trust
mise install

# Native build tools: Ubuntu/Debian
sudo apt-get update && sudo apt-get install -y build-essential
# macOS: xcode-select --install      Windows: mingw-w64 gcc (MSYS2 UCRT64 on x64, CLANGARM64 on arm64) and Git Bash

# Run tests and the native ABI smoke test (the script also works where make is missing)
make verify
scripts/build-native.sh
```

### Build

```bash
make build
```

The build writes `artifacts/quota-monitor.so` (`.dylib` on macOS, `.dll` on Windows) and the matching header.

## Install

Once listed in the [CLIProxyAPI Plugins Store](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store), install `quota-monitor` from the host's plugin page. To install manually, download `quota-monitor_<version>_<os>_<arch>.zip` and `checksums.txt` from the [latest release](https://github.com/dohwi/cliproxyapi-plugin-quota-monitor/releases/latest), verify with `sha256sum -c checksums.txt` (`shasum -a 256 -c` on macOS), and unzip the library into the host's plugin directory.

Every release publishes all six store platforms; the Release workflow refuses to publish unless all of them built and passed the native smoke test:

| Platform | Asset | Library |
|---|---|---|
| Linux x64 | `quota-monitor_<version>_linux_amd64.zip` | `quota-monitor.so` |
| Linux arm64 | `quota-monitor_<version>_linux_arm64.zip` | `quota-monitor.so` |
| macOS Intel | `quota-monitor_<version>_darwin_amd64.zip` | `quota-monitor.dylib` |
| macOS Apple silicon | `quota-monitor_<version>_darwin_arm64.zip` | `quota-monitor.dylib` |
| Windows x64 | `quota-monitor_<version>_windows_amd64.zip` | `quota-monitor.dll` |
| Windows arm64 | `quota-monitor_<version>_windows_arm64.zip` | `quota-monitor.dll` |

The Linux builds require glibc 2.36 or older (the official Debian bookworm image).

### Configuration

**No setup is required.** Install the plugin, open its dashboard and sign in with your CLIProxyAPI management key (the same one you use for the management page). The plugin learns the key from that authenticated request, keeps it **in memory only** and starts collecting in the background. It never writes the key to disk, so after a host restart background collection waits until you open the dashboard again (or set `QUOTA_MONITOR_MGMT_KEY`).

| Item | Default | How to change |
|---|---|---|
| Management key | learned from the dashboard sign-in | Sign in again with a new key, or set `QUOTA_MONITOR_MGMT_KEY` on the host process (it always wins) |
| Auth directory | host `auth-dir`, then `/root/.cli-proxy-api` | `auth_dir` in the plugin config, or `QUOTA_MONITOR_AUTH_DIR` |
| Disable background collection | off | `QUOTA_MONITOR_DISABLE_BACKGROUND=1` |

The key is not stored anywhere on the server. Versions before 0.6.2 kept an encrypted copy (`mgmt-key.enc` and `master.key` under `<user-config-dir>/cliproxyapi/quota-monitor/` or `QUOTA_MONITOR_DATA_DIR`); 0.6.2 and later delete those two files when the plugin loads.

If the dashboard stays on "Waiting for the management key" or shows a connection error although you signed in, your host probably listens on a port other than the default `8317`. Set `management_url: http://127.0.0.1:<port>/v0` under `plugins.configs.quota-monitor` in `config.yaml` (or `QUOTA_MONITOR_MGMT_URL`).

Until the key is known, the dashboard shows a "Waiting for the management key" notice.

### Releasing

Bump `pluginVersion` in `internal/plugin/plugin.go` and push to `main`. That is all: the Release workflow reads the version, skips if `vX.Y.Z` already exists, otherwise tests it, builds each platform on a native runner, packages `<id>_<version>_<os>_<arch>.zip`, writes `checksums.txt`, and creates the tag and GitHub release. The CLIProxyAPI plugin store reads the latest release, so the plugin page then offers the update.

Pushing a matching `vX.Y.Z` tag by hand, or running the workflow manually, also works. The version must be dotted numeric (`vX.Y.Z`).

## Language

The dashboard ships in English, Korean and Simplified Chinese (`en`, `ko`, `zh-CN`). The translate icon button in the header (and on the management-key screen) opens a language menu: **Follow CLIProxyAPI** (the default; it shows the console's current language as a hint), then English, 한국어 and 简体中文.

- **Follows the console by default**: inside the CLIProxyAPI console the page uses the console's language and switches live when it changes. Korean consoles select Korean, any Chinese console (`zh-CN`, `zh-TW`, `zh-HK`…) selects Simplified Chinese, and every other language selects English. There is no Traditional Chinese dictionary, so `zh-TW` consoles show Simplified Chinese.
- **Pinning a language**: choosing English, 한국어 or 简体中文 in the menu keeps that language regardless of the console, also after a reload. Choose **Follow CLIProxyAPI** to follow the console again.
- **Selection order** (Follow CLIProxyAPI): console language (the same-origin console page, else its stored `cli-proxy-language`), then browser language, then English.
- **Shared setting**: the choice is stored in the browser under `cpa_plugin_language` (`auto`, `en`, `ko` or `zh-CN`), shared with the other dohwi CLIProxyAPI plugin pages ([usage-audit](https://github.com/dohwi/cliproxyapi-plugin-usage-audit) and others) served from the same origin; changing it in one open page updates the others. Older versions' `cpa_plugin_lang` / `cpa_plugin_lang_host` keys are ignored, so every page starts on Follow CLIProxyAPI.
- **Privacy**: the page writes only its language and theme-mode (system/light/dark) preferences to `localStorage`; the console's own `cli-proxy-language` entry is read, never written or removed. The management key is held in `sessionStorage` for the current tab only and is never written to `localStorage`, cookies or a URL. For convenience it may read, never write, the key and theme the host Management Center already stores for the same origin (skipped when the host's "remember password" is off or its saved address is another origin).
- **Not translated**: the page heading and title always match the menu. The plugin name and the sidebar tooltip shown in the host menu are registered once at load time as plain strings, so the name is fixed to the plugin store name ("Quota Monitor") and the tooltip shows English and Korean together (no Chinese text there).
- **Fonts**: the bundled Manrope and SUIT fonts cover Latin and Hangul; Chinese text uses the system's Chinese font (PingFang SC, Microsoft YaHei, Noto Sans CJK SC…). No extra font is downloaded.

## Routes

Once the CLIProxyAPI host has loaded the plugin, these routes are available. Only the static shell is unauthenticated; all data requires the management key:

| Method | Route | Description |
|---|---|---|
| `GET` | `/v0/resource/plugins/quota-monitor/dashboard` | Responsive dashboard page (static shell, no data) |
| `GET` | `/v0/management/plugins/quota-monitor/data/accounts` | Sanitized quota snapshot for the dashboard (never triggers a probe) |
| `POST` | `/v0/management/plugins/quota-monitor/data/refresh?confirm=1` | Explicit refresh of all accounts or one `account_key` (30-second cooldown) |
| `GET` | `/v0/management/plugins/quota-monitor/accounts` | Full account snapshot (management API) |
| `POST` | `/v0/management/plugins/quota-monitor/refresh` | Forced refresh |
| `GET` | `/v0/management/plugins/quota-monitor/status` | Collector status and statistics |
| `GET` | `/v0/management/plugins/quota-monitor/dashboard` | The same dashboard page on the management path |

## Project Structure

```text
cliproxyapi-plugin-quota-monitor/
├── main.go                 # c-shared C ABI entry point (plugin.register, management routes)
├── internal/
│   ├── quota/              # Per-provider quota clients, parsers and domain models
│   ├── plugin/             # Plugin lifecycle, collection scheduler, snapshots, handlers
│   ├── authdir/            # CLIProxyAPI auth-dir parser
│   ├── availability/       # Provider/model-pool grouping for cards
│   └── dashboard/          # Embedded dashboard: dashboard.html, style.css, app.js, font assets
├── docs/                   # Protocol contract, management spec and images
├── scripts/                # Release packaging, native build and dashboard verification scripts
├── verification/           # Cross-platform native C ABI smoke test (dlopen / LoadLibrary)
├── Makefile                # Build, verify and smoke-test targets
└── THIRD_PARTY_NOTICES.md  # Bundled font license notices
```

The dashboard source is three plain files in `internal/dashboard/`. They are embedded with `go:embed` and assembled into one self-contained page at start-up.

## Documentation

- [Plugin Contract](docs/contract.md): C ABI, resource and release contract
- [Management Contract](docs/management.md): configuration and management route details
- [Remaining API](docs/remaining-api.md): snapshot and refresh API specification
- [Collection Contract](docs/collection-contract.md): background collection and security policy

## License

[MIT](LICENSE). You may use, modify, distribute and sell this software, including commercially, as long as the copyright and license notice are kept.

## Security & Attribution

- Keys, OAuth tokens and real account credentials are never committed to this repository.
- Bundled dashboard fonts and their licenses are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
