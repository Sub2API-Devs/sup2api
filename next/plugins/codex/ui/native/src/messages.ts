// Codex UI messages, registered under plugin.codex.* via host.addMessages.
// vue-i18n syntax: avoid the special characters @ | { } in plain text.
const zh = {
  // tabs.CodexResetTab is the account detail tab's label (plugin.codex.tabs.<component>).
  tabs: { CodexResetTab: '官方重置' },
  intro: {
    device: '在任意设备的浏览器里打开 OpenAI 验证页并输入验证码，授权后自动完成。与 Codex CLI 设备码登录相同。',
    oauth: '与 Codex CLI 的浏览器登录相同。在浏览器里登录 ChatGPT 并同意后，把跳转后的网址粘回这里。'
  },
  current: {
    title: '当前授权',
    email: '邮箱',
    expires: '令牌过期',
    expired: '已过期（会自动刷新）',
    accountId: 'ChatGPT 账号 ID',
    unknown: '—',
    reauth: '重新授权',
    cancelReauth: '取消重新授权',
    reauthHint: '重新授权成功后保存账号才会替换令牌；未完成时保存，保留原有凭证。',
    kept: '未重新授权，保存时保留原有凭证。'
  },
  agent: {
    title: '客户端标识',
    uaOs: '内置 Linux 环境',
    uaVersion: '系统版本与架构',
    uaShell: '终端与 Shell',
    uaShellCustomOption: '自定义终端 / Shell…',
    uaShellCustom: '自定义终端与 Shell',
    uaRandom: '随机组合',
    uaModeDefault: '默认（跟随插件设置 / 宿主环境）',
    uaModeCustom: '自定义 User-Agent',
    userAgent: 'User-Agent',
    userAgentHint: '这个账号发往 OpenAI 的全部请求（授权、上游、测试、令牌刷新、用量重置）使用的 User-Agent，可直接从上方选择常见 Linux 发行版、版本与终端组合，也可手动编辑（括号里的系统必须是 Linux）；授权时使用当前填的值。官方形状（codex-tui / codex_cli_rs）的 User-Agent 里的版本号发送时总是换成插件当前对齐的官方版本。留空沿用插件设置，插件设置也留空时为官方交互 TUI 的 codex-tui/0.178.0 (…) … (codex-tui; 0.178.0)（自动读取宿主真实系统版本与架构）。',
    originator: 'originator',
    originatorHint: '同上，originator 请求头。留空沿用插件设置，插件设置也留空时为 codex-tui。',
    installationId: 'Installation ID',
    regenerateInstallationId: '重新生成',
    installationIdHint: '新建账号时已自动生成专属的 Codex installation_id（UUID v4），可直接手动修改、粘贴本地 Codex CLI 的 installation_id 或点“重新生成”；授权完成时保留当前值。旧版未固化的账号留空时按账号派生固定值并在首次刷新时自动固化。',
    invalid: '不能包含制表符以外的控制字符',
    invalidUuid: '必须是合法的 UUID v4 格式（例如 550e8400-e29b-41d4-a716-446655440000）',
    notLinux: 'User-Agent 括号里的系统必须是 Linux 或 Linux 发行版，例如 (Ubuntu 24.4.0; x86_64)：插件的 TLS 指纹固定为官方 Linux 版，macOS/Windows（或无法识别的）系统会与之矛盾'
  },
  settings: {
    uaPreset: '内置 Linux 环境预设',
    uaPresetHint: '快速选择常见 Linux 发行版、版本与终端组合填充下方全局默认 User-Agent（插件的 TLS 指纹是官方 Linux 版，只能用 Linux 的 User-Agent）；选回“默认”则恢复读取宿主真实系统版本与架构。',
    userAgent: 'User-Agent',
    userAgentHint: '未自定义 User-Agent 的账号发往 OpenAI 的全部请求（授权、上游、账号测试、令牌刷新、用量重置）使用的 User-Agent 请求头，括号里的系统必须是 Linux；授权时账号表单里填了值就用表单的值。留空使用内置的官方交互 TUI 身份 codex-tui/0.178.0 (…) … (codex-tui; 0.178.0)（自动读取宿主真实系统版本与架构）。',
    originator: 'originator',
    originatorHint: '未自定义 originator 的账号在上述请求中使用的 originator 请求头。留空使用内置的 codex-tui。',
    sessionPoolSize: '每账号会话槽位数',
    sessionPoolSizeHint: '由随包 Rust CLI 对每个账号维护的懒过期会话槽位数量（默认 4，0 表示禁用收敛直接透传；范围 0-64）。当并发逻辑会话超过上限时，复用最近最少使用的活跃槽位并仅保留逻辑 thread_id 隔离轮次状态。',
    sessionTtlMinutes: '会话空闲 TTL（分钟）',
    sessionTtlMinutesHint: 'Rust 会话槽位的滑动空闲过期时间（默认 240 分钟，范围 5-1440 分钟）。每次命中请求自动续期；有空槽位或槽位空闲超时过期后，新请求自动生成新的 UUIDv7 会话 ID。',
    turnPoolSize: '每账号根轮次槽位数',
    turnPoolSizeHint: '由随包 Rust CLI 对每个账号维护的固定窗口 root_turn_id 配额槽位数（默认 5 对应上游 10 分钟 5 个根轮次限额，0 表示禁用收敛；范围 0-64）。配额内的真实根用户轮次保持官方 root_turn_id == turn_id，仅在固定窗口内超额突发时借用活跃槽位且不延长窗口。',
    turnTtlMinutes: '根轮次窗口时长（分钟）',
    turnTtlMinutesHint: 'Rust 根轮次槽位的固定配额窗口时长（默认 10 分钟，范围 1-1440 分钟）。槽位按首次分配起的固定窗口到期轮换（突发借用不续期），有空槽位或窗口到期后自动放行新的真实根用户轮次。',
    nativeWebSocket: '原生 WebSocket',
    nativeWebSocketHint: '开启（默认）时，WebSocket /v1/responses 由随包 Rust CLI 直接连到 ChatGPT 的 WebSocket，握手、帧与消息都对齐官方 Codex CLI。关闭后改由核心的 HTTP 桥服务（只有勾选了 WebSocket 转换的账号能接）。需要核心 0.3.2 起。',
    wsMaxConnections: '每账号 WebSocket 连接上限',
    wsMaxConnectionsHint: '每个账号同时连到上游的 WebSocket 连接数上限（默认 8，范围 1-1024），由随包 Rust CLI 执行。'
  },
  done: {
    title: '已授权',
    titleReauth: '已重新授权，保存账号后生效',
    detail: '{email} · {plan}',
    noEmail: '已获取令牌',
    again: '重新授权'
  },
  notice: {
    title: '仅限本人使用',
    body: '这里接入的是你自己的 ChatGPT 订阅，只能给你本人和你自己的应用使用。请不要共享给他人、对外分发，或包装成 API 转售。这类用法违反 OpenAI 的使用条款，账号可能被限制或封停。',
    links: { terms: 'OpenAI 使用条款', sharing: 'OpenAI 账号共享政策' }
  },
  device: {
    start: '开始',
    step1: '打开验证页面',
    step2: '输入验证码',
    codeLabel: '验证码',
    copyCode: '复制验证码',
    waiting: '等待授权…',
    expiresIn: '{time} 后过期',
    expired: '验证码已过期，请重新开始。',
    failed: '授权失败',
    retry: '重新开始',
    cancel: '取消',
    copyLink: '复制链接',
    guideTitle: '先在 ChatGPT 开启设备代码登录',
    guidePath: '打开 ChatGPT 设置 → 账户安全与登录 → 应用安全，打开“为 Codex、Excel、PowerPoint 和 Word 启用设备代码登录”。企业工作区需管理员允许。',
    guideOpen: '打开 ChatGPT 安全设置'
  },
  oauth: {
    generate: '生成授权链接',
    regenerate: '重新生成链接',
    linkLabel: '授权链接',
    copyLink: '复制链接',
    openLink: '在新窗口打开',
    step1: '在浏览器中打开授权链接，登录 ChatGPT 并同意授权',
    step2: '粘贴跳转后的完整网址',
    redirectNote: '同意后浏览器会跳到一个 127.0.0.1:1455 开头、打不开的页面，这是正常的。把地址栏里的完整网址复制下来，粘到下面。',
    callbackLabel: '回调网址',
    callbackPlaceholder: 'http://127.0.0.1:1455/auth/callback?code=…',
    complete: '完成授权',
    shape: {
      invalid: '无法解析这段内容（含有非法的 % 转义或分号），请粘贴地址栏里的完整网址。',
      denied: '这个网址带有 error 参数：授权被拒绝或失败，请重新生成链接再试。',
      no_code: '网址里没有 code 参数，请确认复制的是同意授权后跳转到的地址。'
    },
    failed: '授权失败'
  },
  plan: {
    free: 'Free',
    go: 'Go',
    plus: 'Plus',
    pro: 'Pro',
    team: 'Team',
    business: 'Business',
    enterprise: 'Enterprise',
    edu: 'Edu'
  },
  validate: {
    required: '请先完成授权，拿到令牌后再保存。',
    inProgress: '授权还没完成：完成后再保存。'
  },
  reset: {
    available: '次官方重置可用',
    useNext: '使用一次重置',
    use: '使用',
    hint: 'OpenAI 发给你账号的 Codex 用量重置次数：用一次立即清零当前的 5 小时与周用量，账号马上恢复可用；过期作废。只能手动使用。',
    fullHint: '当前用量已用满，账号被暂停到窗口重置；使用一次重置可立即恢复。',
    window5h: '5 小时',
    window7d: '周',
    resetsAt: '重置于',
    noUsage: '还没有用量数据',
    usageAwaiting: '用量会在账号下一次请求后更新',
    usageRefreshFailed: '用量刷新失败（{error}），会在账号下一次请求后更新',
    expires: '过期于',
    noExpiry: '不过期',
    granted: '发放于',
    defaultTitle: '完整重置',
    defaultDescription: '清零当前的用量限制',
    status: { available: '可用', redeeming: '使用中', redeemed: '已使用' },
    emptyTitle: '还没有重置卡',
    emptyText: 'OpenAI 会在推荐好友成功等活动中发放重置次数，发放后会显示在这里。',
    loadFailed: '读取重置次数失败',
    needsUpdate: '查看和使用重置次数需要修改该账号的权限（account:update）。',
    confirm: {
      title: '使用一次官方重置？',
      body: '将消耗账号 {name} 的 1 次重置次数（{title}），立即清零当前用量窗口。',
      usage: '当前用量：{usage}',
      notFull: '当前用量还没用满：OpenAI 可能回复“无需重置”且不扣次数。',
      final: '次数用掉后不能撤回。'
    },
    done: '已重置 {n} 个用量窗口，账号已恢复可用。',
    doneNotRestored: '重置已生效，但账号仍处于停用：可能还有窗口用满，或因其它原因（如令牌失效、管理员停用）停用。请在账号列表查看停用原因。',
    failed: '使用重置失败',
    badge: '重置 ×{n}',
    badgeTitle: '官方重置次数 {n}，点开查看明细',
    modalTitle: '官方重置 · {name}'
  },
  actionFailed: '操作失败'
}

type Messages = typeof zh

const en: Messages = {
  tabs: { CodexResetTab: 'Official resets' },
  intro: {
    device: 'Open the OpenAI verification page in a browser on any device and enter the code; this form finishes by itself once you approve. Same as the Codex CLI device code login.',
    oauth: "Same as the Codex CLI's browser sign-in. Sign in to ChatGPT and consent in your browser, then paste the address you land on back here."
  },
  current: {
    title: 'Current authorization',
    email: 'Email',
    expires: 'Token expires',
    expired: 'Expired (refreshed automatically)',
    accountId: 'Account ID',
    unknown: '—',
    reauth: 'Re-authorize',
    cancelReauth: 'Cancel re-authorization',
    reauthHint: 'The tokens are replaced when you save the account after re-authorizing; saving before that keeps the current credentials.',
    kept: 'Not re-authorized: saving keeps the current credentials.'
  },
  agent: {
    title: 'Client identification',
    uaOs: 'Built-in Linux environment',
    uaVersion: 'OS version & arch',
    uaShell: 'Terminal & shell',
    uaShellCustomOption: 'Custom terminal / shell…',
    uaShellCustom: 'Custom terminal & shell',
    uaRandom: 'Random preset',
    uaModeDefault: 'Default (plugin settings / host OS)',
    uaModeCustom: 'Custom User-Agent',
    userAgent: 'User-Agent',
    userAgentHint: "The User-Agent of every request of this account to OpenAI (authorization, upstream, test, token refresh, usage resets); pick a built-in Linux distribution, version and terminal preset above or edit directly (the system in the parentheses must be Linux). The version in an official-shape User-Agent (codex-tui / codex_cli_rs) is always sent as the official version the plugin aligns with. Leave empty for the plugin settings' value, or the official interactive TUI's codex-tui/0.178.0 (…) … (codex-tui; 0.178.0) (with real host OS and architecture) when that is empty too.",
    originator: 'originator',
    originatorHint: "The same for the originator header. Leave empty for the plugin settings' value, or codex-tui when that is empty too.",
    installationId: 'Installation ID',
    regenerateInstallationId: 'Regenerate',
    installationIdHint: "A dedicated Codex installation_id (UUID v4) is pre-generated when creating an account; edit it directly, paste one from a local Codex CLI, or click Regenerate — authorization keeps the current value. Legacy accounts without one derive a fixed per-account UUID v4 until solidified on first refresh.",
    invalid: 'Must not contain control characters other than tab',
    invalidUuid: 'Must be a valid UUID v4 (e.g. 550e8400-e29b-41d4-a716-446655440000)',
    notLinux: "The system in the User-Agent's parentheses must be Linux or a Linux distribution, e.g. (Ubuntu 24.4.0; x86_64): the plugin's TLS fingerprint is the official Linux build's, a macOS/Windows (or unrecognized) system would contradict it"
  },
  settings: {
    uaPreset: 'Built-in Linux environment preset',
    uaPresetHint: 'Pick a built-in Linux distribution, version and terminal preset to populate the default User-Agent below (the TLS fingerprint is the official Linux build\'s, so only Linux User-Agents are allowed), or select Default to use the real host OS and architecture.',
    userAgent: 'User-Agent',
    userAgentHint: "The User-Agent header of every request to OpenAI (authorization, upstream, account test, token refresh, usage resets) of the accounts that set none of their own, whose system must be Linux; an authorization uses the account form's value when it has one. Leave empty for the built-in identity of the official interactive TUI, codex-tui/0.178.0 (…) … (codex-tui; 0.178.0) (with real host OS and architecture).",
    originator: 'originator',
    originatorHint: 'The originator header of the same requests, for the accounts that set none of their own. Leave empty for the built-in codex-tui.',
    sessionPoolSize: 'Session slots per account',
    sessionPoolSizeHint: 'Maximum lazy-expiring outbound session slots per account maintained by the bundled Rust CLI (default 4, 0 disables pooling; range 0-64). Excess logical conversations share the LRU active slot while turn-state and reasoning caches stay isolated per logical thread.',
    sessionTtlMinutes: 'Session idle TTL (minutes)',
    sessionTtlMinutesHint: 'Sliding idle expiration TTL for Rust session pool slots (default 240 minutes, range 5-1440). Each request hitting a slot resets its idle timer; once a slot is free or expires after idle, a fresh UUIDv7 session ID is minted.',
    turnPoolSize: 'Root-turn slots per account',
    turnPoolSizeHint: 'Fixed-window root_turn_id quota slots per account maintained by the bundled Rust CLI (default 5 matching upstream 10-minute turn rate limit, 0 disables pooling; range 0-64). Genuine root user turns within quota preserve official root_turn_id == turn_id; burst excess turns borrow active slots without extending the fixed window.',
    turnTtlMinutes: 'Root-turn window (minutes)',
    turnTtlMinutesHint: 'Fixed quota window duration for Rust root_turn_id slots (default 10 minutes, range 1-1440). Slots rotate strictly at created_at + window so continuous burst traffic never pins old root turns.',
    nativeWebSocket: 'Native WebSocket',
    nativeWebSocketHint: 'On (the default), WebSocket /v1/responses goes straight to the ChatGPT WebSocket through the bundled Rust CLI, with the handshake, frames and messages of the official Codex CLI. Off, the core serves it through its HTTP bridge (only accounts that opened the WebSocket conversion). Needs core 0.3.2 or later.',
    wsMaxConnections: 'WebSocket connections per account',
    wsMaxConnectionsHint: 'The most upstream WebSocket connections one account keeps open at once (default 8, range 1-1024), enforced by the bundled Rust CLI.'
  },
  done: {
    title: 'Authorized',
    titleReauth: 'Re-authorized: save the account to apply',
    detail: '{email} · {plan}',
    noEmail: 'Tokens received',
    again: 'Authorize again'
  },
  notice: {
    title: 'For your own use only',
    body: "You are connecting your own ChatGPT subscription. Use it only for yourself and your own apps. Do not share it with other people, distribute access, or resell it as an API. That breaks OpenAI's terms of use and can get the account restricted or banned.",
    links: { terms: 'OpenAI Terms of Use', sharing: 'OpenAI account sharing policy' }
  },
  device: {
    start: 'Start',
    step1: 'Open the verification page',
    step2: 'Enter the code',
    codeLabel: 'Code',
    copyCode: 'Copy code',
    waiting: 'Waiting for approval…',
    expiresIn: 'Expires in {time}',
    expired: 'The code has expired. Start again.',
    failed: 'Authorization failed',
    retry: 'Start again',
    cancel: 'Cancel',
    copyLink: 'Copy link',
    guideTitle: 'Turn on device code sign-in in ChatGPT first',
    guidePath: 'Open ChatGPT Settings → Security and login → App security and turn on "Enable device code sign-in for Codex, Excel, PowerPoint, and Word". A workspace admin has to allow it for business workspaces.',
    guideOpen: 'Open ChatGPT security settings'
  },
  oauth: {
    generate: 'Generate sign-in link',
    regenerate: 'Generate a new link',
    linkLabel: 'Sign-in link',
    copyLink: 'Copy link',
    openLink: 'Open in a new window',
    step1: 'Open the link in your browser, sign in to ChatGPT and consent',
    step2: 'Paste the full address you were sent to',
    redirectNote: 'After you consent, the browser goes to a page starting with 127.0.0.1:1455 that does not load. That is expected: copy the full address from the address bar and paste it below.',
    callbackLabel: 'Callback address',
    callbackPlaceholder: 'http://127.0.0.1:1455/auth/callback?code=…',
    complete: 'Complete sign-in',
    shape: {
      invalid: 'This cannot be read (a malformed % escape or a semicolon). Paste the full address from the address bar.',
      denied: 'This address carries an error parameter: consent was refused or failed. Generate a new link and try again.',
      no_code: 'The address has no code parameter. Make sure you copied the address you landed on after consenting.'
    },
    failed: 'Sign-in failed'
  },
  plan: {
    free: 'Free',
    go: 'Go',
    plus: 'Plus',
    pro: 'Pro',
    team: 'Team',
    business: 'Business',
    enterprise: 'Enterprise',
    edu: 'Edu'
  },
  validate: {
    required: 'Finish the authorization first: save once the tokens are in.',
    inProgress: 'The authorization is not finished yet: save once it is.'
  },
  reset: {
    available: 'official resets available',
    useNext: 'Use a reset',
    use: 'Use',
    hint: "OpenAI's Codex usage resets granted to your account: one clears the current 5-hour and weekly usage at once and the account is usable again right away. They expire. Only used when you press the button.",
    fullHint: 'The usage is used up and the account is paused until the window resets; a reset brings it back now.',
    window5h: '5-hour',
    window7d: 'Weekly',
    resetsAt: 'resets',
    noUsage: 'No usage seen yet',
    usageAwaiting: "Usage updates after the account's next request",
    usageRefreshFailed: "Usage could not be refreshed ({error}); it updates after the account's next request",
    expires: 'Expires',
    noExpiry: 'Does not expire',
    granted: 'granted',
    defaultTitle: 'Full reset',
    defaultDescription: 'Reset your current usage limits',
    status: { available: 'Available', redeeming: 'In use', redeemed: 'Used' },
    emptyTitle: 'No resets yet',
    emptyText: 'OpenAI grants resets in promotions such as a successful referral; they show up here once granted.',
    loadFailed: 'Could not read the resets',
    needsUpdate: 'Viewing and using the resets needs the permission to update this account (account:update).',
    confirm: {
      title: 'Use an official reset?',
      body: 'This spends 1 reset of account {name} ({title}) and clears the current usage windows at once.',
      usage: 'Current usage: {usage}',
      notFull: 'The usage is not used up: OpenAI may answer that there is nothing to reset, and then no reset is spent.',
      final: 'A spent reset cannot be taken back.'
    },
    done: '{n} usage window(s) reset; the account is usable again.',
    doneNotRestored: 'The reset took effect, but the account is still disabled: a window may still be used up, or another reason (a revoked token, an administrator) keeps it disabled. See the reason in the account list.',
    failed: 'Could not use the reset',
    badge: 'Resets ×{n}',
    badgeTitle: '{n} official reset(s): open for the details',
    modalTitle: 'Official resets · {name}'
  },
  actionFailed: 'Action failed'
}

export default { zh, en }
