# Grok Build 插件与 `sub2api-grok-cli` 传输桥

本插件（目录 `next/plugins/grok-build`，清单键 `grok_build`，版本 `0.1.0`，发布者 `sub2api`，`hostCompat: ">=0.1.321 <0.2.0"`，CONTRACTS §144）随 `.s2plugin` 包附带并自托管独立 Rust 传输工具 `sub2api-grok-cli`（`next/grok-cli`，通过极高风险宿主权限 `exec` + `net.direct` 与 `sdk/pluginsdk/clibridge` 向核心通用 `clitransport.Router` 注册私有 Unix socket 传输桥——`net.direct` 无 `scope`，与 `exec` 均由持有 `plugin:grant:critical` 权限的用户批准，放开内核 `seccomp` 外部套接字封锁以允许随包 CLI 直接建立外部连接并自动应用核心下发的账号代理，原生支持 `http` / `https` / `socks5` / `socks5h`，核心零 Grok 专属传输代码），在 `sub2api-next` 中完整对齐官方 [`xai-org/grok-build`](https://github.com/xai-org/grok-build) v`1.0.45` 的协议、传输栈、认证与多媒体能力。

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

## 3. 官方 `1.0.45` 传输、身份头与错误分类对齐

- **传输栈（`sub2api-grok-cli`）**：固定使用 `reqwest 0.12.28` + `rustls 0.23`（`ring` 密码提供方——全平台免 CMake/NASM 构建，与官方非 Windows ARM64 默认 `aws-lc-rs` 存在后量子密钥交换/P-521 曲线差异；webpki + OS 根证书 + 进程级 `OnceLock` 缓存 `GROK_EXTRA_CA_BUNDLE`：显式设为空串时禁用 `SSL_CERT_FILE` 回退、文件大小上限 1 MiB、单块损坏 PEM 仅告警跳过且按 `custom_ca_hash` 完整保留 HTTP/2 连接池复用；不额外注入 `Accept-Encoding: gzip`），HTTP/2 `pool_max_idle_per_host(2)`、90 秒空闲池、15 秒/5 秒 HTTP/2 keepalive，遇到 HTTP/2 传输错误仅对当次请求临时回退 HTTP/1.1 重试，下次请求自动恢复 HTTP/2；按 `cookie_scope: "account:<id>"` 严格隔离连接池与 `grok.com`/`x.ai` Cookie。
- **请求体压缩**：发往 `cli-chat-proxy.grok.com` 且大于等于 64 KiB（`MIN_COMPRESS_BYTES = 65536`）的 JSON POST 请求体默认按流式 Zstandard level 3（解码窗口上限 2 MiB，`WithWindowSize(2 << 20)` / `Window_Descriptor = 0x58`）压缩并设置 `Content-Encoding: zstd`。
- **身份头与载荷默认值**：默认版本 `1.0.45`、`x-grok-client-identifier: grok-shell`、`User-Agent: grok-shell/1.0.45 (<os>; <arch>)`、`x-grok-client-mode: interactive`；仅在目标主机为 `cli-chat-proxy.grok.com` 时发送 `x-authenticateresponse: authenticate-response` 与 `X-XAI-Token-Auth: xai-grok-cli`（OAuth 账号显式配置 `api.x.ai` 时绝不发送）；对话、`/responses` 与账号测试请求附加确定性 `x-grok-{conv,session,agent,req}-id`（`cli-chat-proxy.grok.com` 另附 `x-grok-model-override`），仅流式请求发送 `Accept: text/event-stream`，并默认补齐 `/responses` 的 `store: false`（ZDR 合规）/ `include: ["reasoning.encrypted_content"]` 与流式 `/chat/completions` 的 `stream_options.include_usage: true`；`/v1/billing` 探针额外附带 `x-userid` 并解析 proto3 `Cent` 对象（`{"val": N}` 与零值 `{}`）。
- **错误分类与授权细节**：403 仅在明确返回账号封禁/停用码时禁用账号，内容安全或 ZDR 策略拒绝原样回传客户端而不禁用账号；426（客户端版本过旧）自动冷却并故障转移；429 区分额度/消费上限耗尽（含提取 `[WKE=...]` 错误码）与常规限流（遵循 `Retry-After`）；OAuth Team 授权附带 `principal_type=Team` 与 `nonce`，设备码两阶段请求统一携带 `x-grok-client-surface` 并在 `slow_down` 时持久化递增间隔，刷新令牌保留 `principal_type`/`principal_id`。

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

本地凭证默认保存在 `~/.sub2api-grok/auth.json`（本地浏览器回调内置 `accounts.x.ai` CORS 与 `Access-Control-Allow-Private-Network: true` 预检支持）；未创建自有文件时兼容回退读取官方 `~/.grok/auth.json`（自动刷新写入 `~/.sub2api-grok/auth.json`；若显式指定官方 scope-keyed `auth.json` 路径则原地保留多 scope 结构与兄弟条目，绝不扁平覆盖）。
