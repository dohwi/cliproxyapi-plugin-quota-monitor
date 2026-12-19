<p align="center"><img src="logo.png" width="96" alt=""></p>

<p align="center"><a href="README.md">English</a> · <b>한국어</b></p>

<div align="center">
  <h1>cliproxyapi-plugin-quota-monitor</h1>
  <p>CLIProxyAPI를 위한 공급자 계정 쿼터·크레딧 모니터링 및 반응형 대시보드(한국어/영어) 네이티브 Go 플러그인.</p>

  <p>
    <a href="https://go.dev" target="_blank" rel="noreferrer"><img src="https://img.shields.io/badge/Go-1.26.12-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.26.12" /></a>
    <a href="https://github.com/dohwi/cliproxyapi-plugin-quota-monitor/actions/workflows/verify.yml" target="_blank" rel="noreferrer"><img src="https://img.shields.io/github/actions/workflow/status/dohwi/cliproxyapi-plugin-quota-monitor/verify.yml?branch=main&style=flat-square&label=verify" alt="Verification workflow" /></a>
    <a href="LICENSE" target="_blank" rel="noreferrer"><img src="https://img.shields.io/badge/License-MIT-yellow?style=flat-square" alt="MIT License" /></a>
  </p>

  <p><a href="#preview">Preview</a> · <a href="#features">Features</a> · <a href="#getting-started">Getting Started</a> · <a href="#routes">Routes</a> · <a href="#language">Language</a> · <a href="docs/contract.md">Contract</a></p>
</div>

---

## Overview

`cliproxyapi-plugin-quota-monitor`는 CLIProxyAPI 호스트에 직접 로드되는 `c-shared` C ABI 기반 네이티브 Go 플러그인입니다. 등록된 AI 공급자 계정들의 잔여 한도, 리셋 주기, 활성/비활성 상태, 사용 가능한 크레딧 잔액을 주기적으로 안전하게 수집하고, 독립적인 임베디드 반응형 대시보드 및 관리 API를 제공합니다.

## Preview

| Desktop Dashboard | Mobile View |
| :---: | :---: |
| <img src="docs/assets/quota-desktop.ko.png" alt="계정 쿼터: 상태 요약, 계정별 한도와 초기화 시각" width="100%" /> | <img src="docs/assets/quota-mobile.ko.png" alt="모바일 계정 쿼터와 터치용 필터" width="280" /> |

## Features

- **계정별 쿼터 및 크레딧 추적**: Claude, Codex, Antigravity, Mistral Vibe(mistral-bridge 플러그인 연동: 월간 한도·워크스페이스 API 예산) 계정의 윈도우별 잔여 퍼센트, 리셋 예정 시각, 크레딧 잔액 모니터링.
- **Antigravity 구독 배지**: AI Ultra, AI Ultra Lite, AI Pro, AI Plus, Standard, Free를 표시합니다. `loadCodeAssist`의 유료 등급을 현재 등급보다 우선합니다. 유료 등급이 미등록 상태면 모델 풀이 제한적이어도 배지를 비워 둡니다.
- **엔드포인트 자동 분류**: CLIProxyAPI auth 디렉터리의 계정별 `proxy_url`을 읽기 전용으로 읽어 프록시 호스트명을 엔드포인트로 표시합니다(예: `direct`, `warp1`, `my-proxy`). 이름은 데이터에서 자동으로 찾으므로 별도 설정이 필요 없고, 계정들이 둘 이상의 엔드포인트를 쓸 때만 엔드포인트 필터와 카드 라벨이 나타납니다. 단어 하나짜리 호스트명만 표시하며, IP·점이 있는 도메인·인증 정보가 든 URL처럼 이름을 붙일 수 없는 엔드포인트는 `direct`로 표시합니다. 플러그인은 라우팅을 바꾸지 않으며, 프록시 적용은 CLIProxyAPI가 담당합니다.
- **최근 사용 계정 강조**: 프록시를 통해 최근 실제로 트래픽을 처리한 계정을 시각적으로 구분 표시.
- **제약적 수집기 (Bounded Collection)**: 계정별 조회 일정, 단일 백그라운드 수집 워커, 타임아웃 및 동시성 제어로 공급자 API 과부하 방지.
- **갱신 일관성 보호 (Refresh Consistency)**: 오래된 비동기 조회가 최신 갱신 데이터를 덮어쓰지 않도록 세대 기반 캐시 관리.
- **자립형 반응형 대시보드**: 외부 CDN이나 무거운 차트 라이브러리 없이 순수 HTML/CSS/JS 및 자체 호스팅 WOFF2 글꼴(SUIT, Manrope)로 렌더링.
- **한국어/영어/중국어(간체) UI**: 기본으로 CLIProxyAPI 콘솔 언어를 따르며, 대시보드 헤더의 언어 메뉴에서 바꿀 수 있습니다([Language](#language) 참고).
- **인증된 데이터, 정적 셸**: 인증 없는 `/v0/resource` 경로에는 페이지와 글꼴만 두고, 쿼터 데이터와 명시적 갱신(30초 전역 쿨다운)은 관리 키가 있어야 합니다([보안](SECURITY.md) 참고).

## Tech Stack

| Domain | Technology / Specification |
|---|---|
| Runtime & ABI | Go 1.26.12, cgo, C shared library (`.so` / `.dylib` / `.dll`) |
| Host Integration | CLIProxyAPI Plugin C ABI (`v0` management/resource routes) |
| Embedded UI | HTML5, Vanilla JavaScript, CSS Grid/Flexbox |
| Bundled Typography | SUIT Regular/SemiBold, Manrope Variable (self-hosted WOFF2) |
| Verification | Go race/vet, Node 레이아웃·i18n·인증 게이트 테스트, 모든 플랫폼의 Native C smoke test (`dlopen` / `LoadLibrary`) |

## Getting Started

플러그인은 CGO `c-shared` 라이브러리이므로 대상 플랫폼(Linux, macOS, Windows · amd64/arm64)에서 C 컴파일러(gcc 또는 clang)로 직접 빌드해야 합니다.

[mise](https://mise.jdx.dev)를 통해 로컬 런타임을 간편하게 부트스트랩할 수 있습니다:

```bash
# Managed runtimes
mise trust
mise install

# 네이티브 빌드 도구: Ubuntu/Debian
sudo apt-get update && sudo apt-get install -y build-essential
# macOS: xcode-select --install      Windows: mingw-w64 gcc(x64는 MSYS2 UCRT64, arm64는 CLANGARM64)와 Git Bash

# 테스트와 네이티브 ABI 스모크 테스트 (make가 없는 환경에서도 스크립트로 실행 가능)
make verify
scripts/build-native.sh
```

### Build

```bash
make build
```

빌드 결과물은 `artifacts/quota-monitor.so`(macOS는 `.dylib`, Windows는 `.dll`)와 해당 헤더 파일로 생성됩니다.

## Install

[CLIProxyAPI Plugins Store](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store)에 등록되면 호스트의 플러그인 페이지에서 `quota-monitor`를 설치할 수 있습니다. 수동 설치는 [최신 릴리스](https://github.com/dohwi/cliproxyapi-plugin-quota-monitor/releases/latest)에서 `quota-monitor_<version>_<os>_<arch>.zip`과 `checksums.txt`를 받아 `sha256sum -c checksums.txt`(macOS는 `shasum -a 256 -c`)로 확인한 뒤, 라이브러리를 호스트의 플러그인 디렉터리에 풉니다.

모든 릴리스는 스토어가 요구하는 6개 플랫폼을 함께 게시합니다. Release 워크플로는 6개가 모두 빌드되고 네이티브 스모크 테스트를 통과해야만 게시합니다.

| 플랫폼 | 에셋 | 라이브러리 |
|---|---|---|
| Linux x64 | `quota-monitor_<version>_linux_amd64.zip` | `quota-monitor.so` |
| Linux arm64 | `quota-monitor_<version>_linux_arm64.zip` | `quota-monitor.so` |
| macOS Intel | `quota-monitor_<version>_darwin_amd64.zip` | `quota-monitor.dylib` |
| macOS Apple silicon | `quota-monitor_<version>_darwin_arm64.zip` | `quota-monitor.dylib` |
| Windows x64 | `quota-monitor_<version>_windows_amd64.zip` | `quota-monitor.dll` |
| Windows arm64 | `quota-monitor_<version>_windows_arm64.zip` | `quota-monitor.dll` |

Linux 빌드는 glibc 2.36 이하(공식 Debian bookworm 이미지)가 필요합니다.

### 설정

**별도 설정이 필요 없습니다.** 플러그인을 설치하고 대시보드를 열어 CLIProxyAPI 관리 키(관리 페이지에 쓰는 것과 같은 키)로 로그인하세요. 플러그인은 인증된 요청에서 키를 받아 **메모리에만** 두고 백그라운드 수집을 시작합니다. 키를 디스크에 쓰지 않으므로, 호스트를 재시작하면 대시보드를 다시 열 때까지(또는 `QUOTA_MONITOR_MGMT_KEY`를 지정할 때까지) 백그라운드 수집이 멈춥니다.

| 항목 | 기본값 | 변경 방법 |
|---|---|---|
| 관리 키 | 대시보드 로그인에서 자동 취득 | 새 키로 다시 로그인하거나, 호스트 프로세스에 `QUOTA_MONITOR_MGMT_KEY` 지정(항상 우선) |
| 인증 디렉터리 | 호스트 `auth-dir` → `/root/.cli-proxy-api` | 플러그인 설정의 `auth_dir` 또는 `QUOTA_MONITOR_AUTH_DIR` |
| 백그라운드 수집 끄기 | 꺼짐 | `QUOTA_MONITOR_DISABLE_BACKGROUND=1` |

서버에는 키를 어디에도 저장하지 않습니다. 0.6.2 이전 버전은 암호화한 키를 `<user-config-dir>/cliproxyapi/quota-monitor/` 또는 `QUOTA_MONITOR_DATA_DIR`에 `mgmt-key.enc`, `master.key`로 저장했는데, 0.6.2부터는 플러그인이 로드될 때 이 두 파일을 지웁니다.

로그인했는데도 대시보드가 "관리 키를 확인하는 중입니다"에 머물거나 연결 오류가 나면, 호스트가 기본 포트 `8317`이 아닌 다른 포트를 쓰는 경우입니다. `config.yaml`의 `plugins.configs.quota-monitor`에 `management_url: http://127.0.0.1:<포트>/v0`를 지정하세요(또는 `QUOTA_MONITOR_MGMT_URL`).

키를 알기 전에는 대시보드에 "관리 키를 확인하는 중입니다" 안내가 표시됩니다.

### 릴리스

`internal/plugin/plugin.go`의 `pluginVersion`을 올려 `main`에 푸시하면 끝입니다. 릴리스 워크플로가 버전을 읽고, `vX.Y.Z`가 이미 있으면 건너뜁니다. 없으면 테스트 후 플랫폼별 네이티브 러너에서 빌드해 `<id>_<version>_<os>_<arch>.zip`으로 패키징하고, `checksums.txt`와 함께 태그와 GitHub 릴리스를 만듭니다. CLIProxyAPI 플러그인 스토어가 최신 릴리스를 읽으므로 플러그인 페이지에 업데이트가 표시됩니다.

같은 버전의 `vX.Y.Z` 태그를 직접 푸시하거나 워크플로를 수동 실행해도 됩니다. 버전은 점 구분 숫자(`vX.Y.Z`)여야 합니다.

## Language

대시보드는 영어, 한국어, 중국어 간체(`en`, `ko`, `zh-CN`)를 지원합니다. 헤더(관리 키 입력 화면 포함)의 번역 아이콘 버튼을 누르면 언어 메뉴가 열립니다. 항목은 **CLIProxyAPI 설정 따르기**(기본값, 현재 콘솔 언어가 옆에 회색으로 표시됨), English, 한국어, 简体中文 순입니다.

- **기본은 콘솔 언어 따르기**: CLIProxyAPI 콘솔 안에서는 콘솔 언어를 따르고, 콘솔 언어를 바꾸면 열린 페이지도 바로 바뀝니다. 한국어 콘솔은 한국어, 중국어 콘솔(`zh-CN`, `zh-TW`, `zh-HK` 등)은 중국어 간체, 그 밖의 언어는 영어로 표시합니다. 번체 사전은 없으므로 `zh-TW` 콘솔에서도 간체로 표시됩니다.
- **언어 고정**: 메뉴에서 English, 한국어, 简体中文 중 하나를 고르면 콘솔 언어와 관계없이 그 언어로 유지되며, 새로고침 후에도 유지됩니다. 다시 콘솔을 따르려면 **CLIProxyAPI 설정 따르기**를 고릅니다.
- **선택 순서**(CLIProxyAPI 설정 따르기): 콘솔 언어(같은 origin의 콘솔 페이지, 없으면 저장된 `cli-proxy-language`) → 브라우저 언어 → 영어.
- **공유 설정**: 선택값은 브라우저의 `cpa_plugin_language` 키(`auto`, `en`, `ko`, `zh-CN`)에 저장되며, 같은 origin에서 제공되는 다른 dohwi CLIProxyAPI 플러그인 페이지([usage-audit](https://github.com/dohwi/cliproxyapi-plugin-usage-audit) 등)와 공유합니다. 한쪽에서 바꾸면 열려 있는 다른 페이지도 따라갑니다. 이전 버전의 `cpa_plugin_lang`, `cpa_plugin_lang_host` 키는 읽지 않으므로 모든 페이지가 'CLIProxyAPI 설정 따르기'로 다시 시작합니다.
- **개인정보**: 페이지가 `localStorage`에 쓰는 것은 언어와 테마 모드(시스템/라이트/다크) 설정뿐입니다. 콘솔의 `cli-proxy-language` 항목은 읽기만 하고 쓰거나 지우지 않습니다. 관리 키는 현재 탭의 `sessionStorage`에만 보관되며 `localStorage`, 쿠키, URL에는 쓰이지 않습니다. 편의를 위해 관리 센터가 같은 origin에 이미 저장해 둔 키와 테마를 읽기 전용으로 사용할 수 있습니다(관리 센터의 "비밀번호 기억"이 꺼져 있거나 저장된 주소가 다른 origin이면 사용하지 않습니다).
- **번역되지 않는 항목**: 호스트 메뉴의 플러그인 이름과 사이드바 툴팁은 로드 시 한 번 일반 문자열로 등록됩니다. 그래서 이름은 플러그인 스토어 이름("Quota Monitor")으로 고정되고, 툴팁에는 영어와 한국어가 함께 표시됩니다(중국어는 표시되지 않음).
- **글꼴**: 내장 글꼴 Manrope와 SUIT는 라틴 문자와 한글만 다룹니다. 중국어는 시스템의 중국어 글꼴(PingFang SC, Microsoft YaHei, Noto Sans CJK SC 등)로 표시하며, 글꼴을 추가로 내려받지 않습니다.

## Routes

CLIProxyAPI 호스트 로드 후 아래 경로로 접근할 수 있습니다. 인증 없이 열리는 것은 정적 셸뿐이며 모든 데이터는 관리 키가 필요합니다:

| Method | Route | Description |
|---|---|---|
| `GET` | `/v0/resource/plugins/quota-monitor/dashboard` | 반응형 대시보드 페이지 (정적 셸, 데이터 없음) |
| `GET` | `/v0/management/plugins/quota-monitor/data/accounts` | 대시보드용 계정 쿼터 스냅샷 (조회 유발 없음) |
| `POST` | `/v0/management/plugins/quota-monitor/data/refresh?confirm=1` | 전체 또는 `account_key` 하나의 명시적 갱신 (30초 쿨다운) |
| `GET` | `/v0/management/plugins/quota-monitor/accounts` | 전체 계정 스냅샷 (관리 API) |
| `POST` | `/v0/management/plugins/quota-monitor/refresh` | 강제 갱신 |
| `GET` | `/v0/management/plugins/quota-monitor/status` | 수집기 상태 및 통계 |
| `GET` | `/v0/management/plugins/quota-monitor/dashboard` | 관리 경로의 동일 대시보드 페이지 |

## Project Structure

```text
cliproxyapi-plugin-quota-monitor/
├── main.go                 # c-shared C ABI 엔트리포인트 (plugin.register, management routes)
├── internal/
│   ├── quota/              # 공급자별 쿼터 클라이언트, 파서 및 도메인 모델
│   ├── plugin/             # 플러그인 수명주기, 수집 스케줄러, 스냅샷, 핸들러
│   ├── authdir/            # CLIProxyAPI auth-dir 파서
│   ├── availability/       # 카드용 공급자/모델 풀 묶음
│   └── dashboard/          # 내장 대시보드: dashboard.html, style.css, app.js, 폰트 에셋
├── docs/                   # 프로토콜 계약, 관리 명세 및 이미지
├── scripts/                # 릴리스 패키징, 네이티브 빌드, 대시보드 검증 스크립트
├── verification/           # 크로스 플랫폼 네이티브 C ABI 스모크 테스트 (dlopen / LoadLibrary)
├── Makefile                # 빌드, 검증, 스모크 테스트 타겟
└── THIRD_PARTY_NOTICES.md  # 번들 폰트 라이선스 고지
```

대시보드 소스는 `internal/dashboard/`의 일반 파일 3개이며, `go:embed`로 포함되어 시작 시 단일 자립형 페이지로 조립됩니다.

## Documentation

- [Plugin Contract](docs/contract.md): C ABI, 리소스 및 릴리스 계약
- [Management Contract](docs/management.md): 설정 및 관리 라우트 상세
- [Remaining API](docs/remaining-api.md): 스냅샷 및 갱신 API 명세
- [Collection Contract](docs/collection-contract.md): 백그라운드 수집 및 보안 정책

## License

[MIT](LICENSE) — 저작권 및 라이선스 고지를 유지하면 상업적 이용을 포함해 자유롭게 사용·수정·배포할 수 있습니다.

## Security & Attribution

- 키, OAuth 토큰, 실제 계정 자격증명은 저장소에 커밋하지 않습니다.
- 내장 대시보드 번들 폰트 출처 및 라이선스는 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)를 참고하세요.
