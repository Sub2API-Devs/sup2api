# Grok Build 插件与 `sub2api-grok-cli` 传输桥

本插件（目录 `next/plugins/grok-build`，清单键 `grok_build`，版本 `0.1.0`，`hostCompat: ">=0.1.321 <0.2.0"`，需带 `groktransport` 的核心，CONTRACTS §144）配合独立 Rust 传输工具 `sub2api-grok-cli`（`next/grok-cli`）与核心共享传输桥 `next/server/internal/clitransport`（薄封装 `internal/groktransport`），在 `sub2api-next` 中完整对齐官方 [`xai-org/grok-build`](https://github.com/xai-org/grok-build) v`1.0.45` 的协议、传输栈、认证与多媒体能力。

## 1. 账号类型与授权方式

全部账号类型归属 `creationGroup: "grok_build"`，共用原生表单 `GrokBuildAuthForm`：

| 类型 ID | 授权方式 | 默认上游 | 说明 |
|---|---|---|---|
| `grok_oauth` | 浏览器 OAuth 2.0 PKCE | `https://cli-chat-proxy.grok.com/v1` | `https://auth.x.ai`，Client ID `b1a00492-073a-47ea-816f-4c329264a828`，`referrer=grok-build` |
| `grok_device` | RFC 8628 设备码登录 | `https://cli-chat-proxy.grok.com/v1` | `POST /oauth2/device/code`（附带 `x-grok-client-surface`）+ 轮询 `/oauth2/token` |
| `grok_sso` | Web SSO 一次性转换 | `https://cli-chat-proxy.grok.com/v1` | 经 `accounts.x.ai` + 设备码审批换取 OAuth 令牌；SSO Cookie 永不落库 |
| `grok_apikey` | 标准 xAI API Key | `https://api.x.ai/v1` | 支持区域端点（`us-east-1` / `us-west-2` / `eu-west-1`） |

## 2. 服务端点与平台

- **内置 `openai` 平台**：
  - `POST /v1/responses`（`openai.responses`）
  - `POST /v1/chat/completions`（`openai.chat`）
  - `POST /v1/images/generations`（`openai.images`）
  - `POST /v1/images/edits`（`openai.images_edit`）
- **插件自有 `grok_media` 平台**：
  - `POST /grok/v1/videos/generations` → `/v1/videos/generations`
  - `POST /grok/v1/videos/edits` → `/v1/videos/edits`
  - `POST /grok/v1/videos/extensions` → `/v1/videos/extensions`
  - `GET /grok/v1/videos/:id` → `/v1/videos/:id`
  - `POST /grok/v1/tts` → `/v1/tts`
  - `POST /grok/v1/stt` → `/v1/stt`
- **管理路由（`grok_build:manage`）**：
  - `POST /auth/oauth/start`、`POST /auth/oauth/exchange`
  - `POST /auth/device/start`、`POST /auth/device/poll`
  - `POST /auth/sso/convert`
  - `POST /billing/probe`（查询 `/v1/billing?format=credits` 与 `/v1/billing` 合并周/月额度与 SuperGrok 套餐）

## 3. 官方 `1.0.45` 传输与身份头对齐

- **传输栈（`sub2api-grok-cli`）**：固定使用 `reqwest 0.12.28` + `rustls 0.23`（webpki + OS 根证书 + `GROK_EXTRA_CA_BUNDLE` / `SSL_CERT_FILE` / `SSL_CERT_DIR`），HTTP/2 `pool_max_idle_per_host(2)`、90 秒空闲池、15 秒/5 秒 HTTP/2 keepalive，遇到 HTTP/2 传输错误按 `(origin, proxy)` 自动回退 HTTP/1.1；按 `cookie_scope: "account:<id>"` 严格隔离连接池与 `grok.com`/`x.ai` Cookie。
- **请求体压缩**：发往 `cli-chat-proxy.grok.com` 且大于等于 1 KiB 的 JSON POST 请求体默认由核心按 Zstandard level 3 压缩并设置 `Content-Encoding: zstd`。
- **身份头**：默认版本 `1.0.45`、`x-grok-client-identifier: grok-shell`、`User-Agent: grok-shell/1.0.45 (<os>; <arch>)`、`X-XAI-Token-Auth: xai-grok-cli`、`x-grok-client-mode: cli`；支持账号级与插件设置级覆盖。

## 4. 独立 CLI 用法（`sub2api-grok-cli`）

```sh
sub2api-grok-cli version --verbose
sub2api-grok-cli login                     # 浏览器 OAuth PKCE（127.0.0.1:56121/callback）
sub2api-grok-cli login --device-auth       # RFC 8628 设备码登录
sub2api-grok-cli login --sso-token <sso>   # Web SSO 一次性转 OAuth
sub2api-grok-cli login --api-key <key>     # 保存 xAI API Key
sub2api-grok-cli status --json
sub2api-grok-cli billing --json
sub2api-grok-cli test --json
sub2api-grok-cli responses --model grok-4.6 --prompt "hello"
sub2api-grok-cli gateway --bind 127.0.0.1:8788
```

本地凭证保存在 `~/.sub2api-grok/auth.json`，并兼容读取官方 `~/.grok/auth.json`（按 scope key 映射格式）。
