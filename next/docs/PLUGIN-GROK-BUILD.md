# Grok Build 插件与 `sub2api-grok-cli` 传输桥

本插件（目录 `next/plugins/grok-build`，清单键 `grok_build`，版本 `0.3.2`，发布者 `sub2api`，`hostCompat: ">=0.3.5 <0.4.0"`（0.3.2 起用到核心 0.3.5 的 `QuotaResult.automatic_state`，见第 6 节；0.3.0、0.3.1 是 `>=0.3.0 <0.4.0`（插件协议 4）；0.2.x 是 `>=0.2.0 <0.3.0`（插件协议 3，CONTRACTS §112.10）；0.1.2 及之前是 `>=0.1.321 <0.2.0`），CONTRACTS §144）随 `.s2plugin` 包附带并自托管独立 Rust 传输工具 `sub2api-grok-cli`（`next/grok-cli`，通过极高风险宿主权限 `exec` + `net.direct` 与 `sdk/pluginsdk/clibridge` 向核心通用 `clitransport.Router` 注册私有 Unix socket 传输桥——`net.direct` 无 `scope`，与 `exec` 均由持有 `plugin:grant:critical` 权限的用户批准，放开内核 `seccomp` 外部套接字封锁以允许随包 CLI 直接建立外部连接并自动应用核心下发的账号代理，原生支持 `http` / `https` / `socks5` / `socks5h`，核心零 Grok 专属传输代码），在 `sub2api-next` 中完整对齐官方 [`xai-org/grok-build`](https://github.com/xai-org/grok-build) v`1.0.45` 的协议、传输栈、认证与多媒体能力。

## 1. 账号类型与授权方式

仅提供官方 Grok Build 订阅的三种授权方式（`0.1.1` 起移除多余的 `grok_apikey` 方式），全部归属 `creationGroup: "grok_build"`，共用原生表单 `GrokBuildAuthForm`：

| 类型 ID | 授权方式 | 默认上游 | 说明 |
|---|---|---|---|
| `grok_oauth` | 浏览器 OAuth 2.0 PKCE | `https://cli-chat-proxy.grok.com/v1` | `https://auth.x.ai`，Client ID `b1a00492-073a-47ea-816f-4c329264a828`，`referrer=grok-build`，校验本机回环 `redirect_uri` |
| `grok_device` | RFC 8628 设备码登录 | `https://cli-chat-proxy.grok.com/v1` | `POST /oauth2/device/code` + 轮询 `/oauth2/token`（两阶段均附带 `x-grok-client-surface: cli`） |
| `grok_sso` | Web SSO 一次性转换 | `https://cli-chat-proxy.grok.com/v1` | 经 `accounts.x.ai`（纯浏览器头访问与审批）+ 设备码轮询换取 OAuth 令牌；SSO Cookie 永不落库 |

新建账号打开 `GrokBuildAuthForm` 时，前端立即预生成随机 UUID v4 填入专属设备标识 `Agent ID`（`agent_id`），支持手动修改或点击“重新生成 / Regenerate”，并在完成 OAuth / 设备码 / SSO 转换及后端保存时原样保留该 `agent_id`。

## 2. 服务端点与平台

- **内置 `openai` 平台**（默认模型含 `grok-voice`）：
  - `POST /v1/responses`（`openai.responses`）
  - `POST /v1/chat/completions`（`openai.chat`）
  - `POST /v1/images/generations`（`openai.images`，流式时自动附加 `Accept: text/event-stream`）
  - `POST /v1/images/edits`（也是 `openai.images`，0.3.0 起按核心给的上游端点 `meta.upstream_endpoint` 区分生图与改图，CONTRACTS §156；流式时自动附加 `Accept: text/event-stream`）
- **插件自有 `grok_media` 平台**：
  - `POST /grok/v1/videos/generations` → `/v1/videos/generations`
  - `POST /grok/v1/videos/edits` → `/v1/videos/edits`
  - `POST /grok/v1/videos/extensions` → `/v1/videos/extensions`
  - `GET /grok/v1/videos/:id` → `/v1/videos/:id`
  - `POST /grok/v1/tts` → `/v1/tts`（`modelSource: "plugin"`，不强制要求请求体携带顶层 `model`，统一按 `grok-voice` 计费解析）
  - `POST /grok/v1/stt` → `/v1/stt`（`modelSource: "plugin"`，统一按 `grok-voice` 计费解析）
- **管理路由（`grok_build:manage`）**：
  - `POST /auth/oauth/start`、`POST /auth/oauth/exchange`
  - `POST /auth/device/start`、`POST /auth/device/poll`
  - `POST /auth/sso/convert`（校验登录管理员身份与无控制字符 `sso_token`，支持整串多 Cookie 自动提取 `sso`，`accounts.x.ai` 步骤不发 CLI `x-grok-client-*` 头并检查未登录重定向，令牌换取支持有界 `authorization_pending`/`slow_down` 重试）
  - `POST /billing/probe`（查询 `/v1/billing?format=credits` 与 `/v1/billing`，仅合并 2xx 响应，忽略 `null` 周周期字段以回退月周期，解析 proto3 `Cent`；0.3.2 起成功时顺带记下 `currentPeriod.end`，供第 6 节的暂停使用，不写额度快照）

## 3. 官方 `1.0.45` 传输、账号反关联身份头与错误分类对齐

- **传输栈（`sub2api-grok-cli`）**：固定使用 `reqwest 0.12.28` + `rustls 0.23`（`ring` 密码提供方——全平台免 CMake/NASM 构建，与官方非 Windows ARM64 默认 `aws-lc-rs` 存在后量子密钥交换/P-521 曲线差异；webpki + OS 根证书 + 进程级 `OnceLock` 缓存 `GROK_EXTRA_CA_BUNDLE`：显式设为空串时禁用 `SSL_CERT_FILE` 回退、文件大小上限 1 MiB、单块损坏 PEM 仅告警跳过且按 `custom_ca_hash` 完整保留 HTTP/2 连接池复用；不额外注入 `Accept-Encoding: gzip`），严格 HTTP/2（`pool_max_idle_per_host(2)`、90 秒空闲池、15 秒/5 秒 HTTP/2 keepalive，**零自动 HTTP/1.1 降级回退**）；按 `(cookie_scope, proxy_fingerprint, user_id_fingerprint)` 及目标域名严格隔离连接池与受信任 HTTPS `grok.com`/`x.ai` Cookie，切换代理或重新授权不同用户时绝不串用旧 Cloudflare Cookie。
- **请求体压缩**：发往 `cli-chat-proxy.grok.com` 且大于等于 64 KiB（`MIN_COMPRESS_BYTES = 65536`）的 JSON POST 请求体默认按流式 Zstandard level 3（解码窗口上限 2 MiB，`WithWindowSize(2 << 20)` / `Window_Descriptor = 0x58`）压缩并设置 `Content-Encoding: zstd`。
- **账号级反关联身份头与载荷默认值**：
  - 默认版本 `1.0.45`、`x-grok-client-identifier: grok-shell`、`User-Agent: grok-shell/1.0.45 (<os>; <arch>)`（自定义 `client_identifier` 不为 `grok-shell` 时按官方格式拼接 `<ident>/<ver> grok-shell/<ver> (<os>; <arch>)`）、`x-grok-client-mode: interactive`。
  - 仅在目标主机为 `cli-chat-proxy.grok.com` 时发送 `x-authenticateresponse: authenticate-response` 与 `x-xai-token-auth: xai-grok-cli`（自定义 `api.x.ai` `base_url` 时绝不发送）。
  - 严格按 Grok 账号隔离，并采用与 `codex` 一致的「核心 / 插件本体 / Rust CLI」三层职责划分（`0.1.2`）：
    - **核心**：零 Grok 专属代码，只负责调度、计费与透明 `clitransport` Unix socket 转发；
    - **Go 插件本体**：只做协议与凭证解码、固定每账号 `x-grok-agent-id`、派生逻辑 `x-grok-conv-id` / `x-grok-req-id`，并通过内部桥接头 `x-sub2api-grok-pool-size` / `x-sub2api-grok-pool-ttl-min` 透传插件设置（`session_pool_size` 默认 `4`，`0..64`；`session_ttl_minutes` 默认 `240`，`5..1440`），不再在 Go 进程上持有 `bootNonce` 会话生命周期状态；
    - **随包 Rust CLI（`next/grok-cli/src/session_pool.rs`）**：在发出前一律剥离 `x-sub2api-grok-*` 内部配置头，并使用 `mini-moka`（`time_to_idle` 懒过期，无后台定时线程）为每个账号维护有界 `x-grok-conv-id` 对话槽位池（溢出复用 LRU 活跃槽位、空闲超 `TTL` 自动换签新 UUIDv4）以及每账号单槽 `x-grok-session-id` 滑动 TTL 生命周期；`x-grok-agent-id` 仍对每账号 1 对 1 固定不变。
  - 仅在流式请求（含流式 `/v1/images/*`）发送 `Accept: text/event-stream`，并默认补齐 `/responses` 的 `store: false`（ZDR 合规）/ `include: ["reasoning.encrypted_content"]` 与流式 `/chat/completions` 的 `stream_options.include_usage: true`；`/v1/billing` 探针额外附带 `x-userid`（`ValidateCredentials` 拒绝控制字符）。
- **错误分类与授权细节**：403 区分账号封禁禁用、额度/消费上限阻断（如 `personal-team-blocked:spending-limit` 或 `[WKE=...]`，换号故障转移，并按第 6 节暂停到本期结束）与单次内容安全/ZDR 策略拒绝（原样回传客户端）；426（客户端版本过旧）自动冷却并故障转移；429 区分额度/消费上限耗尽（含提取 `[WKE=...]` 错误码，按第 6 节暂停）与常规限流（遵循 `Retry-After`）；OAuth Team 授权附带 `principal_type=Team` 与 `nonce`，设备码两阶段与 SSO 换码统一携带 `x-grok-client-surface: cli` 并在 `slow_down` 时持久化递增间隔，刷新令牌保留 `principal_type`/`principal_id` 并固化旧账号 `agent_id`。

## 4. 独立 CLI 用法（`sub2api-grok-cli`）

```sh
sub2api-grok-cli version --verbose
sub2api-grok-cli login                     # 浏览器 OAuth PKCE（127.0.0.1:56121/callback）
sub2api-grok-cli login --device-auth       # RFC 8628 设备码登录
sub2api-grok-cli login --sso-token <sso>   # Web SSO 一次性转 OAuth
sub2api-grok-cli status --json
sub2api-grok-cli billing --json
sub2api-grok-cli test --json
sub2api-grok-cli responses --model grok-4.6 --prompt "hello"
sub2api-grok-cli gateway --bind 127.0.0.1:8788
```

本地凭证默认保存在 `~/.sub2api-grok/auth.json`（本地浏览器回调内置 `accounts.x.ai` CORS 与 `Access-Control-Allow-Private-Network: true` 预检支持）；未创建自有文件时兼容回退读取官方 `~/.grok/auth.json`（自动刷新写入 `~/.sub2api-grok/auth.json`；若显式指定官方 scope-keyed `auth.json` 路径则原地保留多 scope 结构与兄弟条目，绝不扁平覆盖）。

## 5. 0.3.x 的其它变化

0.3.0 改按核心给的上游端点区分生图与改图（插件协议 4）；0.3.1 调整建议协议（CHANGELOG 核心 0.3.4 一节）。

## 6. 0.3.2：额度显示与快照，用满时暂停到本期结束（2026-12-07，讨论串 #32，用户决定；需核心 ≥0.3.5；无迁移，可滚动；核心一侧见 CONTRACTS §159.8）

### 6.1 问题

0.3.1 的清单没有 `quota`，账号列表没有额度格；用量只在账号详情的“额度与套餐”页实时查询，不进快照。余额用完时（402、403 spending-limit、429 余额不足）只冷却 15 分钟，之后每 15 分钟拿一个真实请求去试，直到周期结束。

### 6.2 额度查询（`quota.go`）

- **清单**：三种类型都加 `"quota": {"query": true, "windows": [...]}`，不加 `autoRefresh`：不定时查，只在控制台点“刷新用量”（`GET /accounts/:id/quota?force=true`）或插件调用 `RefreshAccountQuota` 时查。
- **请求**：`GET <base_url>/billing?format=credits`（默认 `https://cli-chat-proxy.grok.com/v1`），头与账单页探针相同：账号的身份头（`user-agent`、`authorization`、`x-grok-client-*`，发往 cli-chat-proxy 时加 `x-xai-token-auth`、`x-authenticateresponse`）、`accept: application/json`、`x-userid`。插件只描述请求，核心经账号出口发出；插件声明了 `exec` + `net.direct`，出口被 `clitransport.Router` 包装成传输桥（CONTRACTS §143.1、§159.6），所以由 `sub2api-grok-cli` 发出（rustls、HTTP/2、账号代理、Cookie 隔离），核心 Go 传输不直连，桥不可用时 fail-closed。
- **解析**：
  - 一个窗口：`config.creditUsagePercent` 为用量（数字、数字字符串、proto3 `Cent` 都认；缺失或无效为 `utilization_unknown`；大于 100 原样记录），`config.currentPeriod.end` 为重置时刻（RFC 3339；`YYYY-MM-DD` 取当天 0 点 UTC；Unix 秒，大于 1e11 视为毫秒；缺失、`null`、空串为未知）。
  - 窗口 key 按 `config.currentPeriod.type`（大小写不限，也认 `PERIOD_TYPE_WEEKLY` 这种写法）：`weekly`（周额度）、`monthly`（月额度）、`daily`（日额度），其它或缺失为 `period`（本期额度）。中英文标签都在清单里。月账单（`/billing` 的 `used` / `monthlyLimit`）要另发一次请求，额度查询只能描述一个请求，所以不进快照，仍在账单页显示。
  - 401/403 → `AUTH_REJECTED`；状态 0、其它非 2xx、不是 JSON、没有 `config` 对象 → `TRANSIENT`；消息里的令牌替换成 `[redacted]`。失败只记在快照上，不冷却、不禁用、不改账号状态。
  - 快照按 key 合并（CONTRACTS §44.1），周期类型变了（如 weekly 变 monthly）旧 key 会留着旧值（可能是 100%）。所以每次成功查询对其余三个周期 key 报占位窗口（只有 `utilization_unknown`，其它字段全空）。核心对占位只替换快照里已有的 key、不新增（CONTRACTS §159.7），于是旧值被替换成未知，账号从没有过的 key 不会多出空格。曾考虑在插件 KV 记下报过的 key 再只对它们报未知，核心有了这条规则后不需要，省掉了 KV 读写和 KV 丢失时的残留。
  - 成功时把晚于现在的 `currentPeriod.end` 记进插件 KV（命名空间 `period_end`，键为账号 id，存到该时刻，最多 31 天），账单页 `/billing/probe` 的周额度应答成功时也记。

### 6.3 用满时暂停到本期结束（`classify.go`）

- “用满”：402；403 且错误码或消息表示 spending-limit / 余额不足（`isBillingExhausted`），并且不是封禁（`isAccountDisabled403`）；429 且余额不足。其它 403（封禁 → 停用，内容策略 → 回给客户端）、普通 429（按 `Retry-After` 冷却）、426、401、5xx 不变。
- 暂停到什么时候，依次取第一个晚于现在的时间：
  1. 错误响应体里的重置时间：`reset_at`、`resets_at`、`resetAt`、`resetsAt`、`period_end`、`periodEnd`、`currentPeriod.end`（顶层或 `error` 下，格式同 6.2）；
  2. KV 里最近一次额度查询或账单页查询记下的 `currentPeriod.end`（晚于现在才用）；
  3. 响应头 `Retry-After`（秒数或 HTTP 日期）。它往往只有几十秒，所以排在周期结束之后，只在不知道周期结束时用，不会把暂停缩短。
  超过 31 天按 31 天算。有时间时回 `automatic_state` DISABLE（`until_unix`，核心到时自动恢复，CONTRACTS §69），并冷却到同一时刻（账号不能被停用时生效），原因 `Grok usage limit reached until <时间> (<来源>, <状态码>) [<错误码>]: <消息>`。三者都没有时退回 0.3.1 的做法：冷却 15 分钟，原因 `Grok usage limit reached (<状态码>); billing period end unknown, retrying in 15m …`。
- 所有用满原因都以 `Grok usage limit reached` 开头（`usageLimitReason`），其它原因都不以它开头。原因去掉非法 UTF-8，截到 1000 字节以内（上游错误码不受策略的 200 字节截断，可能很长）。
- 判“余额不足”只认明确的码和词：码含 `spending-limit` / `spending_limit`，或为 `insufficient_quota`、`out_of_credits`、`billing_hard_limit_reached`；消息含 spending-limit / spending limit、ran out of credits、out of credits、exhausted your credits、insufficient credits。0.3.2 去掉了 0.3.1 过宽的 “exhausted your”：“You have exhausted your rate limit” 这类普通限流不再被当成余额用完停几周。`personal-team-blocked` 开头的 403 码含 `spending-limit` 或 `spending_limit` 时都按消费上限处理，不按封禁停用。
- **发布了故障策略时**（CONTRACTS §69）：核心仍执行插件的 `automatic_state` DISABLE（受全局自动禁用开关和账号自己的 `auto_disable` 约束）；其余由策略决定，插件给的 `cooldown_until_unix` 不采用。所以账号不允许停用（策略关了自动禁用或账号关了 `auto_disable`）时，不会暂停到本期结束，冷却、重试、换号都按故障策略走。没有故障策略时，账号不能停用就按插件给的同一时刻冷却。
- **周期结束时间从哪来**：不开 `autoRefresh`，插件不会定时查额度，KV 里的周期结束时间只来自管理员手动刷新用量（或插件调用 `RefreshAccountQuota`）和账单页查询。KV 条目到周期结束时过期；进入新周期后要再刷新一次（或打开一次账单页），下次用满才能暂停到新的周期结束，否则退回 `Retry-After` / 15 分钟。

### 6.4 回落后自动解除；中途充值

- 手动刷新查到 `creditUsagePercent < 100` 时，结果带 `automatic_state = {ACTION_CLEAR, clear_reason_prefix: "Grok usage limit reached"}`（CONTRACTS §159.5）。核心写完快照后才应用，只解除原因以这个前缀开头的自动停用和冷却；管理员停用、封禁、令牌失效等其它原因不动。用量未知、`>= 100`、查询失败都不带，不动账号。
- **中途充值后恢复**：管理员在账号列表点该账号的“刷新用量”（强制刷新），查到用量回到 100% 以下就自动解除暂停；不刷新也会在本期结束时由核心自动恢复。账号详情的“额度与套餐”页加了这段说明。

### 6.5 测试

- `quota_test.go`：`TestBuildQuotaRequest`（三种类型、头、`api.x.ai` 不带 cli-chat-proxy 头、缺令牌与未知类型报错）；`TestParseQuotaResponse`（周期类型到 key、RFC 3339 / 日期 / 毫秒 / `null` 结束时间、`Cent` 编码、百分比 > 100 与等于 100 不解除、缺字段为未知、过去的结束时间不记、各种失败与令牌脱敏、失败不记 KV）；`TestClassifyUsageLimitUntilPeriodEnd`（三种用满在没有信息时冷却 15 分钟、KV 的周期结束、响应体优先、KV 的周期结束优先于很短的 `Retry-After`、没有周期结束时用 `Retry-After`、过去的时间被忽略、31 天上限、普通 429 / 封禁 / 策略 403 不受影响）；`TestUsageLimitClearPrefixMatchesOnlyItsReasons`（CLEAR 的前缀覆盖每种用满原因，不覆盖 401、封禁、426、普通 429、5xx 的原因）；`TestQuotaReaderThroughSDK`；`TestParseQuotaResponseClearsStalePeriodWindows`（每次成功查询对其余三个 key 报纯占位、失败不报）；`TestClassifyUsageLimitMatching`（“exhausted your rate limit” 的 429 按普通限流、“exhausted your credits” 按用满、`spending_limit` 下划线写法不按封禁）；`TestClassifyReasonBoundedAndValid`（原因 ≤1000 字节、合法 UTF-8）；`TestBillingProbeStoresPeriodEnd`（账单页探针成功时记下周期结束，之后的用满按它暂停而不按很短的 `Retry-After`；周额度应答失败时不记）。
- `manifest_test.go`：三种类型 `query` 有、`autoRefresh` 无、四个窗口带中英文标签、`hostCompat` `>=0.3.5 <0.4.0`。
- `GrokBuildBillingTab.spec.ts`：说明文字。
- 核心一侧的 CLEAR 前缀、结果上的 `automatic_state`、经桥发送沿用 CONTRACTS §159.4–§159.6 的测试；没有 grok 专用的端到端测试。
