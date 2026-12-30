# Grok Build：`grok_build` 插件与独立服务 `grok-hub`

`grok_build`（目录 `next/plugins/grok-build`，发布者 `sub2api`，现为 `0.4.2`，`hostCompat: ">=0.3.34 <0.4.0"`）是薄适配插件：声明账号类型、端点和界面，把请求交给独立部署的 `grok-hub`。`grok-hub`（源码 `next/hubs/grok`）负责 xAI Grok Build 订阅账号的授权、令牌保管与续期、会话、转发和额度查询，并内嵌托管传输 CLI `sub2api-grok-cli`（`next/grok-cli`，对齐 [`xai-org/grok-build`](https://github.com/xai-org/grok-build) `1.0.45`）。

第 1–4 节是现行手册，设计约定见 CONTRACTS §180（共用底座见 §179）。第 5–10 节是 0.3.x 的说明，只作演进参考；其中第 8 节的独立 CLI 用法仍然有效。

## 1. 结构

```
客户端 → sup2api（选号、计费、协议转换）→ grok_build 插件
       → grok-hub（单实例，:18910）→ sub2api-grok-cli → xAI
```

| 归谁管 | 内容 |
|---|---|
| `sup2api` | 账号启用与禁用、调度、计费、账号名称和代理（变更时同步给 `grok-hub`） |
| `grok_build` 插件 | `grok-hub` 的地址和管理密钥；每个账号的单号密钥与 `grok-hub` 账号 ID |
| `grok-hub` | 令牌与续期、`agent_id`、客户端身份、对话槽位、额度记录、全局设置 |

`grok-hub` 没有“禁用”状态。它显示的 `active`、`rate_limited`、`auth_expired`、`error` 是最近一次上游结果，不会拦截请求或模型测试。

## 2. 部署 `grok-hub`

### 2.1 构建

构建上下文是 `next/`，只支持 linux/amd64：

```sh
# 镜像
docker build -f next/hubs/grok/Dockerfile next/ -t grok-hub:latest
# 只导出单个二进制（宿主机直接运行，要求 glibc 不低于 2.36）
docker build -f next/hubs/grok/Dockerfile next/ --target grok-hub-bin --output type=local,dest=out
```

### 2.2 环境变量

必填：

| 变量 | 说明 |
|---|---|
| `DATABASE_URL` | PostgreSQL 连接串 |
| `REDIS_URL` | Valkey 或 Redis，`redis://`、`rediss://`、`unix://` |
| `GROK_HUB_MASTER_KEY` | 加密令牌的主密钥：64 位十六进制、32 字节的 base64，或至少 16 个字符的口令。丢失或更换后已存的令牌无法解密 |
| `GROK_HUB_ADMIN_PASSWORD` | 管理台首个用户的密码，数据库里还没有用户时必填 |

可选：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `GROK_HUB_LISTEN` | `:18910` | 监听地址 |
| `GROK_HUB_SCHEMA` | `grok_hub` | PostgreSQL 模式，不能用 `public` |
| `GROK_HUB_PG_MAX_CONNS` | `15` | 数据库连接数 |
| `GROK_HUB_REDIS_DB` | `1` | Valkey 库号；`-1` 使用 `REDIS_URL` 里的库 |
| `GROK_HUB_REDIS_PREFIX` | `gkhub:` | Valkey 键前缀 |
| `GROK_HUB_ADMIN_USERNAME` | `admin` | 管理台首个用户名 |
| `GROK_HUB_BOOTSTRAP_ADMIN_API_KEY` | 空 | 启动时写入的管理密钥（`gkh_adm_...`）；不设就在管理台创建 |
| `GROK_HUB_STATE_DIR` | 镜像内 `/app/state` | CLI 的解包目录，要能写、能执行；镜像以外的默认位置见 CONTRACTS §180.2 |
| `GROK_HUB_CLI_BIN` | 空 | 改用指定的 `sub2api-grok-cli`；空则用内嵌的 |
| `GROK_HUB_ALLOW_PRIVATE_PROXY` | `false` | 允许账号代理使用内网地址 |
| `GROK_HUB_ALLOW_PRIVATE` | `false` | 允许内网上游并放开 `base_url` 白名单，只用于测试或私有镜像 |
| `GROK_HUB_TRUSTED_PROXIES` | `127.0.0.1,::1` | 可信反向代理的 IP 或 CIDR；`none` 表示都不信任 |
| `GROK_HUB_MAX_BODY_MB` | `320` | 请求体上限（MiB） |
| `GROK_HUB_MAX_INFLIGHT_BODY_MB` | `0` | 全部在途请求体合计的上限（MiB），`0` 不限；超出回 `503`（CONTRACTS §179.1） |
| `GROK_HUB_LOG_LEVEL` | `info` | `debug`、`info`、`warn`、`error` |
| `GROK_HUB_IGNORE_SINGLETON_LEASE` | `false` | 跳过单实例检查，正常不要用 |
| `GROK_EXTRA_CA_BUNDLE` | 空 | 额外的根证书文件，由 `sub2api-grok-cli` 读取 |

`GROK_HUB_AUTH_BASE_URL`、`GROK_HUB_ACCOUNTS_BASE_URL`、`GROK_HUB_CLI_BASE_URL` 可以替换 xAI 的授权、网页登录和 API 地址，只用于测试或私有镜像。

### 2.3 运行

- 只能运行**一个实例**，不要做多副本。所有 `sup2api` 节点连接同一个 `grok-hub`。
- 启动时自动建模式并执行迁移 `0001_init.sql`。
- 健康检查是 `GET /healthz`，数据库、Valkey 或传输 CLI 不正常时返回 503。
- 浏览器打开服务地址就是管理台，可以添加、编辑、测试账号，管理密钥和全局设置，支持中英文与亮暗主题。
- 对话用主密钥加密后保存在 Valkey，重启后保留。每个响应属于谁的记录保留 7 天，请求量大时要给 Valkey 和进程内存留出余量。

## 3. `grok_build` 0.4.x

### 3.1 连接配置

在插件设置里填写：

- **服务地址** `hub_base_url`，如 `http://127.0.0.1:18910`。地址在内网、局域网或本机时，每个 `sup2api` 节点都要设 `SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true`。
- **管理密钥** `hub_api_key`，即 `gkh_adm_...`，不能填单号密钥。

保存后点“测试连接”。连接成功后，同一页可以修改 `grok-hub` 的全局设置：默认 Base URL、客户端版本号、客户端标识、User-Agent、每账号对话槽位数（默认 4，0–64）、对话空闲时间（默认 240 分钟，5–1440）、提前续期令牌，以及 0.4.1 起的强制账号代理和允许 Web SSO 转换（都默认关闭）。这些设置保存在 `grok-hub`，插件不留副本。

“压缩对话请求”（`request_compression_enabled`，默认开）只在 `grok-hub` 管理台的全局设置里。它只影响不小于 64 KiB 的对话请求；怀疑压缩引起上游报错时可以关闭，立即生效。

### 3.2 添加账号

| 方式 | 账号类型 | 做法 |
|---|---|---|
| OAuth | `grok_oauth` | 打开 xAI 登录页，把回调地址 `http://127.0.0.1:<端口>/callback?...` 粘贴回来，端口每次随机，以浏览器地址栏为准；会话 30 分钟有效 |
| 设备码 | `grok_device` | 在浏览器输入验证码确认，页面自动检查结果；会话最长 15 分钟 |
| Web SSO（默认关闭） | `grok_sso` | 先在 `grok-hub` 设置里开启“允许 Web SSO 转换”，再粘贴 Grok 网页的 `sso` Cookie，`grok-hub` 用它完成一次授权，不保存 |
| 导入令牌 | `import`（仅 `grok-hub` 内） | 在 `grok-hub` 管理台粘贴已有令牌 |
| 直接绑定密钥 | 以上三种类型都可以 | `grok-hub` 上已有的账号，填它的 `gkh_ak_...` 即可 |

前四种都会在 `grok-hub` 上得到一个账号和一个单号密钥 `gkh_ak_...`。前三种和直接绑定可以在 `sup2api` 的账号表单里完成；用“导入令牌”建的账号，再到 `sup2api` 绑定它的密钥。

Web SSO 不是官方客户端的登录方式，没有开启时返回 `403 sso_disabled`，`grok-hub` 管理台也不显示这个标签页；建议使用 OAuth 或设备码。已有的 Web SSO 账号不受影响。

在 `sup2api` 授权时使用表单里选的代理。OAuth 和设备码可以选择授权 Team 团队工作区。`agent_id` 每个账号唯一，留空由 `grok-hub` 生成 UUID v5，已有的 UUID v4 继续可用；`base_url` 和客户端身份留空则跟随 `grok-hub` 的全局设置。

在 `sup2api` 删除账号会一并删除 `grok-hub` 上绑定的账号。

### 3.3 端点

| 平台 | `sup2api` 端点 | `grok-hub` 端点 |
|---|---|---|
| `openai` | `POST /v1/responses` | `/v1/responses` |
| | `POST /v1/chat/completions` | `/v1/chat/completions` |
| | `POST /v1/images/generations` | `/v1/images/generations` |
| | `POST /v1/images/edits` | `/v1/images/edits` |
| `grok_media` | `POST /grok/v1/videos/generations`、`/edits`、`/extensions` | `/v1/videos/generations`、`/edits`、`/extensions` |
| | `GET /grok/v1/videos/:id`（免费） | `/v1/videos/:id` |
| | `POST /grok/v1/tts`、`/grok/v1/stt` | `/v1/tts`、`/v1/stt` |

- `/grok/v1/stt` 除 JSON 外也接受 `multipart/form-data` 上传音频文件（核心 0.3.33 起），表单原样送到 xAI。其他端点只收 JSON。
- 语音端点不要求请求体带 `model`，默认按 `grok-voice` 计费。
- 建议开放的协议是 `anthropic.messages` 与 `gemini.generate`，由核心转换。
- `grok-hub` 的视频与语音端点也可以用 `/grok/v1/*` 访问；另有 `GET /v1/models`，供控制台拉取模型列表。
- 没有 WebSocket。

`grok-hub` 发给 xAI 的请求与官方客户端 `1.0.45` 一致，因此会改动请求（细节见 CONTRACTS §180.3、§180.4）：

- `/responses`：缺 `store` 时补 `false`；`prompt_cache_key` 改为该对话的 ID；`include` 补 `reasoning.encrypted_content`，`grok-4.6` 系列另补 `no_inline_citations`。
- 流式 `/chat/completions`：补 `stream_options.include_usage: true`。
- 发往 `cli-chat-proxy.grok.com` 的对话请求去掉官方客户端没有的字段：`user`、`service_tier`、`metadata`、`safety_identifier`、`prompt_cache_retention`、`prompt_cache_options`、`moderation`。
- 每个对话有一个 UUID v7，同时作为 `x-grok-conv-id` 和 `x-grok-session-id`，并派生出 `x-grok-conv-group-id`；模型测试每次用新的 ID。
- 图片、视频和语音默认发往 `https://api.x.ai/v1`，其余发往 `cli-chat-proxy.grok.com`。账号填了 `api.x.ai` 的地址时全部发往该地址。
- 不保存也不发送 Cookie。

### 3.4 管理路由

都在 `/api/v1/p/grok_build` 下。`GET /hub/settings` 与 `POST /issue/summary` 需要 `grok_build:view`，其余需要 `grok_build:manage`。

| 路由 | 用途 |
|---|---|
| `POST /hub/test` | 测试连接 |
| `GET`、`PUT /hub/settings` | 读写 `grok-hub` 的全局设置 |
| `POST /auth/oauth/start`、`/auth/oauth/exchange` | OAuth 授权 |
| `POST /auth/device/start`、`/auth/device/poll` | 设备码授权 |
| `POST /auth/sso/convert` | Web SSO 转换 |
| `POST /auth/key/verify` | 核验要绑定的单号密钥 |
| `POST /account/remote` | 读取账号在 `grok-hub` 上的参数 |
| `POST /account/import-legacy` | 导入一个 0.3.x 账号，返回要保存的新凭证 |
| `POST /issue/summary` | 账号列表的待处理事项徽标：封禁、待验证、代理被拒 |
| `POST /billing/probe` | 账号详情“额度与套餐”页的查询，包括月账单 |

### 3.5 错误与账号处理

`grok-hub` 只用标准 HTTP 错误说明原因，插件据此决定账号怎么处理。完整归类见 CONTRACTS §180.6，常见情况：

| 看到的错误 | 含义 | 账号 | 怎么办 |
|---|---|---|---|
| `502 proxy_error` | 代理连不上，或代理返回拦截页 | 冷却 1 分钟，连续发生逐次延长，最长 30 分钟 | 检查代理 |
| `400 proxy_required` | `grok-hub` 开启了强制账号代理，而账号没有代理，或要清除代理 | 不受影响 | 给账号设置代理，或关闭该设置 |
| 徽标显示“代理未同步” | `grok-hub` 不接受账号绑定的代理（如内网地址） | 停止转发，测试、刷新额度和拉取模型也会被拒绝，直到换成可用的代理 | 修正或更换代理，保存后自动恢复 |
| `400 content_policy_violation` | 内容被 xAI 拒绝 | 不受影响 | 调整请求内容 |
| `401 upstream_auth_rejected` | 登录已失效 | 停用 30 天 | 重新授权，保存后手动启用 |
| `403 account_banned` | 账号被 xAI 封禁 | 停用 365 天 | 向 xAI 申诉或更换账号 |
| `403 verification_required` | xAI 要求验证账号 | 停用 30 天 | 完成验证后手动启用 |
| `429 account_quota_exhausted` | 账号额度用尽 | 停用到额度重置 | 见 3.6 |
| `429 model_quota_exhausted` | 某个模型的额度用尽 | 只停该模型，到时恢复 | 换用其他模型 |
| `429 rate_limited` | 触发速率限制 | 冷却到 `Retry-After`，最长 1 小时；没给时间时 15 秒起，最长 5 分钟 | 无需处理 |

封禁、待验证和代理被拒会在账号列表显示徽标，点开可以看到原因和验证、申诉链接。流式回答中途才出现的错误，同样会立即停用或冷却账号。

重新授权同一个账号时单号密钥不变，插件看不出凭证已更新，所以停用要在账号列表手动启用。换绑到另一个单号密钥时，插件会自动解除旧凭证造成的停用。

### 3.6 额度

- 在账号列表点“刷新用量”查询当前周期的用量，不定时自动查询。每次只请求官方 CLI 也用的 `/v1/billing?format=credits`，月度金额保留上次查到的值。窗口按 xAI 的周期类型显示为周、月、日或本期额度。
- 额度用尽时，账号停用到额度重置，到时自动恢复。
- **中途充值**：刷新用量，查到低于 100% 就解除额度用尽的停用（`ACTION_CLEAR`）。管理员手动停用、封禁和授权失效不受影响。
- 账号详情的“额度与套餐”页显示套餐、月度用量和预付余额，不改变账号状态。只有在这一页点查询，或在 `grok-hub` 管理台点“更多 → 查询月账单”，才会另外请求月账单 `/v1/billing`。

### 3.7 代理

- 账号没有代理就直连；有代理时全部请求都走它，连不上就报错，不会改为直连。
- **代理协议按配置原样使用**：`socks5://` 与 `socks5h://` 不互相改写。`socks5h://` 由代理解析 xAI 域名，`socks5://` 由 `sub2api-grok-cli` 在本机解析并检查地址；0.4.0 及以前会把 `socks5://` 当成 `socks5h://`，希望继续由代理解析时，请把代理改成 `socks5h://`。
- **测试代理**：`sup2api` 的账号弹窗和 `grok-hub` 管理台的账号弹窗都有“测试代理”，由 `sub2api-grok-cli` 经该代理访问 xAI，不发送任何令牌。结果分为：可达、出口 IP 被 Cloudflare 或 WAF 拦截、代理不可用、上游异常、地址无效。“代理”管理页的测试只检查当前网关节点的通用出网能力。
- **强制账号代理** `require_proxy`（默认关闭）：开启后没有代理的账号不能授权、转发或查询额度，也不能清除账号代理或导入没有代理的账号。
- 测试内网代理需要 `GROK_HUB_ALLOW_PRIVATE_PROXY=true`。

## 4. 从 0.3.x 升级

1. 部署 `grok-hub`（第 2 节），确认 `/healthz` 返回 200，取得管理密钥。
2. 把**所有** `sup2api` 节点先升级到核心 0.3.34（`grok_build` 0.4.0 只要 0.3.33），再升级到 `grok_build` 0.4.2。升级后，0.3.x 的账号在导入前不转发请求，建议安排在低峰。
3. 在插件设置里填写服务地址和管理密钥，测试连接。0.3.x 的客户端身份、槽位数等旧设置不会自动带过去，需要时在同一页重新填写。
4. 在设置页点“**一键同步至 Grok Hub**”。它逐个导入旧账号，保存新的单号密钥，并列出失败的账号和原因。也可以编辑单个账号，点“一键导入至 Grok Hub”后保存；不导入直接保存会被拒绝，并提示先一键导入或重新授权。
5. 对账号做一次模型测试。

注意：

- 同步可以重复执行：已导入的账号会跳过，失败的可以再试，不会重复建号，也不会用旧令牌覆盖 `grok-hub` 已续期的令牌。
- 提示 `409`、`agent_id` 已被占用，说明另一个 xAI 用户的账号在用同一个 `agent_id`。编辑没导入的那个账号，换一个 `agent_id`，再重新授权并保存。
- `agent_id`、名称和代理都会带到 `grok-hub`。
- 同一个 xAI 登录有多个本地账号时，只要 `agent_id` 不同，每个都会得到自己的 Hub 账号和单号密钥，删掉一个不影响另一个。
- 不要在还有节点运行 0.3.x 时导入：旧节点会继续续期同一个令牌，两边可能互相作废。
- 导入后回退到 0.3.x 时，账号里已没有旧令牌，需要重新授权。
- 导入失败并提示代理信息不完整时，先修正账号绑定的代理。
- **内网代理**：账号绑定的代理在内网、局域网或本机时，先给 `grok-hub` 设置 `GROK_HUB_ALLOW_PRIVATE_PROXY=true` 再导入。没有设置时 `grok-hub` 以 400 拒绝该代理；导入后才改绑内网代理的，账号会停止转发并显示“代理未同步”，换成 `grok-hub` 接受的代理后自动恢复。
- **默认值不再固定**：旧账号保存的 Base URL、客户端版本号、客户端标识等于官方默认值时，按未设置导入，以后跟随 `grok-hub` 的全局设置；自定义的值照常保留。
- **停用状态**：导入并保存后，0.3.x 因额度用尽（`Grok usage limit reached`）造成的停用自动解除，由下一次请求重新判断。0.3.x 因封禁或 401 造成的停用保留，确认账号可用（例如模型测试通过）后手动启用。管理员手动停用的账号不受影响。
- 令牌已失效的账号也能导入，但要重新授权才能使用。

与 0.3.x 不同的行为：

- **账号的 `header_override` 不再生效**：`grok-hub` 自己生成发往 xAI 的全部请求头，插件和客户端带来的头不会透传。`param_override`（请求体）和 `model_mapping` 照常有效。需要改客户端身份时，用账号的客户端版本号、标识和 User-Agent。
- **上游状态码经过归一化**：按 xAI 原状态码写的故障策略要改成右侧的状态码和错误码。

  | xAI 返回 | `grok-hub` 返回 |
  |---|---|
  | 402，或消费上限的 403、429 | `429 account_quota_exhausted` |
  | 403：HTML 或其他非 JSON | `502 proxy_error` |
  | 403：授权失效 | `401 upstream_auth_rejected`（先续期重发一次） |
  | 403：封禁、待验证 | `403 account_banned`、`403 verification_required` |
  | 403：其他 JSON | `400 content_policy_violation`，消息里带 xAI 的原始错误码 |
  | 407 | `502 proxy_error` |
  | 426 | `502 upstream_bad_gateway`，`Retry-After: 300` |
  | 429：单个模型额度、其他 | `429 model_quota_exhausted`、`429 rate_limited` |
  | 500、502 等 | `502 upstream_bad_gateway` |
  | 503、504 | `503 upstream_unavailable` |
  | 529 | `529 server_is_overloaded` |
  | 其他 4xx | 原状态码，`invalid_request` |

- **语音识别 `/grok/v1/stt`** 可以用 `multipart/form-data` 直接上传音频文件，也可以继续发 JSON（如 `{"url": "..."}`）。0.3.x 只能发 JSON。

---

**以下第 5–10 节是 0.3.x 的说明，不再适用于 0.4.x**（第 8 节的独立 CLI 用法除外）。

本插件（目录 `next/plugins/grok-build`，清单键 `grok_build`，版本 `0.3.2`，发布者 `sub2api`，`hostCompat: ">=0.3.5 <0.4.0"`（0.3.2 起用到核心 0.3.5 的 `QuotaResult.automatic_state`，见第 10 节；0.3.0、0.3.1 是 `>=0.3.0 <0.4.0`（插件协议 4）；0.2.x 是 `>=0.2.0 <0.3.0`（插件协议 3，CONTRACTS §112.10）；0.1.2 及之前是 `>=0.1.321 <0.2.0`），CONTRACTS §144）随 `.s2plugin` 包附带并自托管独立 Rust 传输工具 `sub2api-grok-cli`（`next/grok-cli`，通过极高风险宿主权限 `exec` + `net.direct` 与 `sdk/pluginsdk/clibridge` 向核心通用 `clitransport.Router` 注册私有 Unix socket 传输桥——`net.direct` 无 `scope`，与 `exec` 均由持有 `plugin:grant:critical` 权限的用户批准，放开内核 `seccomp` 外部套接字封锁以允许随包 CLI 直接建立外部连接并自动应用核心下发的账号代理，原生支持 `http` / `https` / `socks5` / `socks5h`，核心零 Grok 专属传输代码），在 `sub2api-next` 中完整对齐官方 [`xai-org/grok-build`](https://github.com/xai-org/grok-build) v`1.0.45` 的协议、传输栈、认证与多媒体能力。

## 5. [0.3.x] 账号类型与授权方式

仅提供官方 Grok Build 订阅的三种授权方式（`0.1.1` 起移除多余的 `grok_apikey` 方式），全部归属 `creationGroup: "grok_build"`，共用原生表单 `GrokBuildAuthForm`：

| 类型 ID | 授权方式 | 默认上游 | 说明 |
|---|---|---|---|
| `grok_oauth` | 浏览器 OAuth 2.0 PKCE | `https://cli-chat-proxy.grok.com/v1` | `https://auth.x.ai`，Client ID `b1a00492-073a-47ea-816f-4c329264a828`，`referrer=grok-build`，校验本机回环 `redirect_uri` |
| `grok_device` | RFC 8628 设备码登录 | `https://cli-chat-proxy.grok.com/v1` | `POST /oauth2/device/code` + 轮询 `/oauth2/token`（两阶段均附带 `x-grok-client-surface: cli`） |
| `grok_sso` | Web SSO 一次性转换 | `https://cli-chat-proxy.grok.com/v1` | 经 `accounts.x.ai`（纯浏览器头访问与审批）+ 设备码轮询换取 OAuth 令牌；SSO Cookie 永不落库 |

新建账号打开 `GrokBuildAuthForm` 时，前端立即预生成随机 UUID v4 填入专属设备标识 `Agent ID`（`agent_id`），支持手动修改或点击“重新生成 / Regenerate”，并在完成 OAuth / 设备码 / SSO 转换及后端保存时原样保留该 `agent_id`。

## 6. [0.3.x] 服务端点与平台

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
  - `POST /billing/probe`（查询 `/v1/billing?format=credits` 与 `/v1/billing`，仅合并 2xx 响应，忽略 `null` 周周期字段以回退月周期，解析 proto3 `Cent`；0.3.2 起成功时顺带记下 `currentPeriod.end`，供第 10 节的暂停使用，不写额度快照）

## 7. [0.3.x] 官方 `1.0.45` 传输、账号反关联身份头与错误分类对齐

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
- **错误分类与授权细节**：403 区分账号封禁禁用、额度/消费上限阻断（如 `personal-team-blocked:spending-limit` 或 `[WKE=...]`，换号故障转移，并按第 10 节暂停到本期结束）与单次内容安全/ZDR 策略拒绝（原样回传客户端）；426（客户端版本过旧）自动冷却并故障转移；429 区分额度/消费上限耗尽（含提取 `[WKE=...]` 错误码，按第 10 节暂停）与常规限流（遵循 `Retry-After`）；OAuth Team 授权附带 `principal_type=Team` 与 `nonce`，设备码两阶段与 SSO 换码统一携带 `x-grok-client-surface: cli` 并在 `slow_down` 时持久化递增间隔，刷新令牌保留 `principal_type`/`principal_id` 并固化旧账号 `agent_id`。

## 8. 独立 CLI 用法（`sub2api-grok-cli`）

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

## 9. 0.3.x 的其它变化

0.3.0 改按核心给的上游端点区分生图与改图（插件协议 4）；0.3.1 调整建议协议（CHANGELOG 核心 0.3.4 一节）。

## 10. 0.3.2：额度显示与快照，用满时暂停到本期结束（2026-12-07，讨论串 #32，用户决定；需核心 ≥0.3.5；无迁移，可滚动；核心一侧见 CONTRACTS §159.8）

### 10.1 问题

0.3.1 的清单没有 `quota`，账号列表没有额度格；用量只在账号详情的“额度与套餐”页实时查询，不进快照。余额用完时（402、403 spending-limit、429 余额不足）只冷却 15 分钟，之后每 15 分钟拿一个真实请求去试，直到周期结束。

### 10.2 额度查询（`quota.go`）

- **清单**：三种类型都加 `"quota": {"query": true, "windows": [...]}`，不加 `autoRefresh`：不定时查，只在控制台点“刷新用量”（`GET /accounts/:id/quota?force=true`）或插件调用 `RefreshAccountQuota` 时查。
- **请求**：`GET <base_url>/billing?format=credits`（默认 `https://cli-chat-proxy.grok.com/v1`），头与账单页探针相同：账号的身份头（`user-agent`、`authorization`、`x-grok-client-*`，发往 cli-chat-proxy 时加 `x-xai-token-auth`、`x-authenticateresponse`）、`accept: application/json`、`x-userid`。插件只描述请求，核心经账号出口发出；插件声明了 `exec` + `net.direct`，出口被 `clitransport.Router` 包装成传输桥（CONTRACTS §143.1、§159.6），所以由 `sub2api-grok-cli` 发出（rustls、HTTP/2、账号代理、Cookie 隔离），核心 Go 传输不直连，桥不可用时 fail-closed。
- **解析**：
  - 一个窗口：`config.creditUsagePercent` 为用量（数字、数字字符串、proto3 `Cent` 都认；缺失或无效为 `utilization_unknown`；大于 100 原样记录），`config.currentPeriod.end` 为重置时刻（RFC 3339；`YYYY-MM-DD` 取当天 0 点 UTC；Unix 秒，大于 1e11 视为毫秒；缺失、`null`、空串为未知）。
  - 窗口 key 按 `config.currentPeriod.type`（大小写不限，也认 `PERIOD_TYPE_WEEKLY` 这种写法）：`weekly`（周额度）、`monthly`（月额度）、`daily`（日额度），其它或缺失为 `period`（本期额度）。中英文标签都在清单里。月账单（`/billing` 的 `used` / `monthlyLimit`）要另发一次请求，额度查询只能描述一个请求，所以不进快照，仍在账单页显示。
  - 401/403 → `AUTH_REJECTED`；状态 0、其它非 2xx、不是 JSON、没有 `config` 对象 → `TRANSIENT`；消息里的令牌替换成 `[redacted]`。失败只记在快照上，不冷却、不禁用、不改账号状态。
  - 快照按 key 合并（CONTRACTS §44.1），周期类型变了（如 weekly 变 monthly）旧 key 会留着旧值（可能是 100%）。所以每次成功查询对其余三个周期 key 报占位窗口（只有 `utilization_unknown`，其它字段全空）。核心对占位只替换快照里已有的 key、不新增（CONTRACTS §159.7），于是旧值被替换成未知，账号从没有过的 key 不会多出空格。曾考虑在插件 KV 记下报过的 key 再只对它们报未知，核心有了这条规则后不需要，省掉了 KV 读写和 KV 丢失时的残留。
  - 成功时把晚于现在的 `currentPeriod.end` 记进插件 KV（命名空间 `period_end`，键为账号 id，存到该时刻，最多 31 天），账单页 `/billing/probe` 的周额度应答成功时也记。

### 10.3 用满时暂停到本期结束（`classify.go`）

- “用满”：402；403 且错误码或消息表示 spending-limit / 余额不足（`isBillingExhausted`），并且不是封禁（`isAccountDisabled403`）；429 且余额不足。其它 403（封禁 → 停用，内容策略 → 回给客户端）、普通 429（按 `Retry-After` 冷却）、426、401、5xx 不变。
- 暂停到什么时候，依次取第一个晚于现在的时间：
  1. 错误响应体里的重置时间：`reset_at`、`resets_at`、`resetAt`、`resetsAt`、`period_end`、`periodEnd`、`currentPeriod.end`（顶层或 `error` 下，格式同 10.2）；
  2. KV 里最近一次额度查询或账单页查询记下的 `currentPeriod.end`（晚于现在才用）；
  3. 响应头 `Retry-After`（秒数或 HTTP 日期）。它往往只有几十秒，所以排在周期结束之后，只在不知道周期结束时用，不会把暂停缩短。
  超过 31 天按 31 天算。有时间时回 `automatic_state` DISABLE（`until_unix`，核心到时自动恢复，CONTRACTS §69），并冷却到同一时刻（账号不能被停用时生效），原因 `Grok usage limit reached until <时间> (<来源>, <状态码>) [<错误码>]: <消息>`。三者都没有时退回 0.3.1 的做法：冷却 15 分钟，原因 `Grok usage limit reached (<状态码>); billing period end unknown, retrying in 15m …`。
- 所有用满原因都以 `Grok usage limit reached` 开头（`usageLimitReason`），其它原因都不以它开头。原因去掉非法 UTF-8，截到 1000 字节以内（上游错误码不受策略的 200 字节截断，可能很长）。
- 判“余额不足”只认明确的码和词：码含 `spending-limit` / `spending_limit`，或为 `insufficient_quota`、`out_of_credits`、`billing_hard_limit_reached`；消息含 spending-limit / spending limit、ran out of credits、out of credits、exhausted your credits、insufficient credits。0.3.2 去掉了 0.3.1 过宽的 “exhausted your”：“You have exhausted your rate limit” 这类普通限流不再被当成余额用完停几周。`personal-team-blocked` 开头的 403 码含 `spending-limit` 或 `spending_limit` 时都按消费上限处理，不按封禁停用。
- **发布了故障策略时**（CONTRACTS §69）：核心仍执行插件的 `automatic_state` DISABLE（受全局自动禁用开关和账号自己的 `auto_disable` 约束）；其余由策略决定，插件给的 `cooldown_until_unix` 不采用。所以账号不允许停用（策略关了自动禁用或账号关了 `auto_disable`）时，不会暂停到本期结束，冷却、重试、换号都按故障策略走。没有故障策略时，账号不能停用就按插件给的同一时刻冷却。
- **周期结束时间从哪来**：不开 `autoRefresh`，插件不会定时查额度，KV 里的周期结束时间只来自管理员手动刷新用量（或插件调用 `RefreshAccountQuota`）和账单页查询。KV 条目到周期结束时过期；进入新周期后要再刷新一次（或打开一次账单页），下次用满才能暂停到新的周期结束，否则退回 `Retry-After` / 15 分钟。

### 10.4 回落后自动解除；中途充值

- 手动刷新查到 `creditUsagePercent < 100` 时，结果带 `automatic_state = {ACTION_CLEAR, clear_reason_prefix: "Grok usage limit reached"}`（CONTRACTS §159.5）。核心写完快照后才应用，只解除原因以这个前缀开头的自动停用和冷却；管理员停用、封禁、令牌失效等其它原因不动。用量未知、`>= 100`、查询失败都不带，不动账号。
- **中途充值后恢复**：管理员在账号列表点该账号的“刷新用量”（强制刷新），查到用量回到 100% 以下就自动解除暂停；不刷新也会在本期结束时由核心自动恢复。账号详情的“额度与套餐”页加了这段说明。

### 10.5 测试

- `quota_test.go`：`TestBuildQuotaRequest`（三种类型、头、`api.x.ai` 不带 cli-chat-proxy 头、缺令牌与未知类型报错）；`TestParseQuotaResponse`（周期类型到 key、RFC 3339 / 日期 / 毫秒 / `null` 结束时间、`Cent` 编码、百分比 > 100 与等于 100 不解除、缺字段为未知、过去的结束时间不记、各种失败与令牌脱敏、失败不记 KV）；`TestClassifyUsageLimitUntilPeriodEnd`（三种用满在没有信息时冷却 15 分钟、KV 的周期结束、响应体优先、KV 的周期结束优先于很短的 `Retry-After`、没有周期结束时用 `Retry-After`、过去的时间被忽略、31 天上限、普通 429 / 封禁 / 策略 403 不受影响）；`TestUsageLimitClearPrefixMatchesOnlyItsReasons`（CLEAR 的前缀覆盖每种用满原因，不覆盖 401、封禁、426、普通 429、5xx 的原因）；`TestQuotaReaderThroughSDK`；`TestParseQuotaResponseClearsStalePeriodWindows`（每次成功查询对其余三个 key 报纯占位、失败不报）；`TestClassifyUsageLimitMatching`（“exhausted your rate limit” 的 429 按普通限流、“exhausted your credits” 按用满、`spending_limit` 下划线写法不按封禁）；`TestClassifyReasonBoundedAndValid`（原因 ≤1000 字节、合法 UTF-8）；`TestBillingProbeStoresPeriodEnd`（账单页探针成功时记下周期结束，之后的用满按它暂停而不按很短的 `Retry-After`；周额度应答失败时不记）。
- `manifest_test.go`：三种类型 `query` 有、`autoRefresh` 无、四个窗口带中英文标签、`hostCompat` `>=0.3.5 <0.4.0`。
- `GrokBuildBillingTab.spec.ts`：说明文字。
- 核心一侧的 CLEAR 前缀、结果上的 `automatic_state`、经桥发送沿用 CONTRACTS §159.4–§159.6 的测试；没有 grok 专用的端到端测试。
