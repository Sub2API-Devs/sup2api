/**
 * Copy shared by every Hub console. {hubName}, {platform}, {adminKeyPrefix} and {accountKeyPrefix} are filled in from
 * the Hub's brand; a Hub adds its own keys and overrides these with mergeMessages.
 */
const zh = {
  app: {
    brandName: '{hubName}',
    brandSub: '账号会话管理',
    serviceBadge: '{hubName}',
    consoleFallback: '控制台',
    footerNote: '账号会话相互隔离',
    langToggleLabel: 'EN',
    langToggleTip: '切换语言为 English',
    themeToDark: '切换为深色主题',
    themeToLight: '切换为浅色主题',
    autoRefreshOff: '自动刷新：关',
    autoRefresh10s: '每 10 秒',
    autoRefresh30s: '每 30 秒',
    refreshNowTip: '立即刷新当前页面数据',
    logout: '退出',
    loggedOutToast: '已退出登录',
    autoRefreshLabel: '自动刷新间隔'
  },
  nav: {
    login: '管理员登录',
    accounts: '账号状态大盘',
    apiKeys: '管理 API Key',
    settings: '全局设置'
  },
  common: {
    cancel: '取消',
    close: '关闭',
    save: '保存配置',
    copy: '复制',
    open: '打开',
    clear: '清空',
    search: '查询',
    more: '更多',
    direct: '直连',
    directUnset: '直连（未配置代理）',
    followGlobal: '跟随全局',
    custom: '自定义',
    on: '开启',
    off: '关闭',
    unknown: '未知',
    unissued: '未签发',
    unnamedAccount: '未命名账号',
    unnamedKey: '未命名密钥',
    copied: '已复制 {label}',
    copyEmpty: '暂无可复制的 {label}',
    copyFailed: '复制 {label} 失败，请手动选中复制',
    defaultContentLabel: '内容',
    networkErrorWithDetail: '网络请求异常：{detail}',
    networkError: '网络连接异常',
    sessionExpired: '登录状态已过期，请重新登录',
    requestFailedHttp: '请求失败 (HTTP {status})',
    invalidConfigPrefix: '配置参数无效：',
    clauseSeparator: '；',
    copiedCloseBtn: '我已复制，关闭',
    unsafeLink: '链接无效或不安全，已拦截'
  },
  quotaBar: {
    used: '已用 {percent}%',
    remaining: '剩余 {percent}%',
    unknown: '额度未知',
    resetIn: '{time} 后重置',
    resetSoon: '即将重置'
  },
  device: {
    failed: '设备码授权失败'
  },
  status: {
    all: '全部状态',
    active: '正常',
    rateLimited: '限流中',
    authExpired: '凭证失效',
    error: '异常'
  },
  login: {
    subtitle: '独立账号会话服务',
    usernameLabel: '管理员用户名',
    usernamePlaceholder: '请输入管理员用户名',
    usernameRequired: '请输入管理员账号',
    passwordLabel: '管理员密码',
    passwordPlaceholder: '请输入登录密码',
    passwordRequired: '请输入登录密码',
    submitButton: '登录管理控制台',
    invalidTokenToast: '服务端未返回有效登录令牌',
    successToast: '登录成功'
  },
  apiKeys: {
    title: '管理 API Key',
    subtitle: '签发全局管理密钥（{adminKeyPrefix}...），供 sup2api {platform} 插件授权建号、账号同步与配额汇总',
    createBtn: '创建管理 API Key',
    guideHeader: '如何接入 sup2api {platform} 插件（双层密钥隔离）',
    guideStep1: '1. 配置 Hub 服务地址',
    copyOriginBtn: '复制地址',
    originCopyLabel: 'Hub 服务地址',
    guideStep2: '2. 填入全局管理 Key',
    guideStep2DescPrefix: '在 ',
    guideStep2DescMid1: ' 控制台 → 插件 → ',
    guideStep2DescBold: '{platform} 插件设置',
    guideStep2DescMid2: ' 中填入本页创建的 ',
    guideStep2DescMid3: ' 密钥；单个账号调用与网关转发则使用「账号状态大盘」中各号专属的 ',
    guideStep2DescSuffix: '。',
    emptyText: '暂无全局管理 API Key，请点击右上角「创建管理 API Key」',
    colName: '密钥名称 / 用途',
    colPrefix: '密钥前缀 ({adminKeyPrefix}...)',
    colStatus: '状态',
    colLastUsed: '最近使用',
    colCreatedAt: '创建时间',
    colActions: '操作',
    statusActive: '生效中',
    revokeBtn: '吊销',
    keyCopyLabel: '管理 API Key',
    dialogTitleIssued: '管理 API Key 已创建',
    dialogTitleCreate: '创建管理 API Key',
    issuedNotice: '请立即复制并妥善保存完整管理密钥（关闭后列表中仅展示前缀）：',
    copyKeyBtn: '复制密钥',
    nameFormLabel: '密钥名称（建议标注所属集群或节点用途）',
    nameFormPlaceholder: '例如 sup2api-main-cluster',
    nameRequiredWarn: '请输入管理 API Key 名称（例如 sup2api-prod）',
    issueNowBtn: '立即签发',
    issuedToast: '管理 API Key 已签发',
    revokeConfirmBody: '吊销管理密钥「{name}」({masked}) 后，使用该密钥的 sup2api 节点将无法调用建号与汇总管理接口。确定吊销？',
    revokeConfirmTitle: '吊销管理 API Key',
    revokeConfirmOk: '确认吊销',
    revokedToast: '管理 API Key 已吊销'
  },
  accountKey: {
    resultReauthTitle: '账号重新授权成功（单号 API Key 保持不变）',
    resultCreateTitle: '账号授权并入库成功',
    accountKeyBoxLabel: '单账号调用 API Key（绑定 sup2api 账号使用）',
    copyAccountKeyBtn: '复制单号 Key',
    copyAccountKeyToastLabel: '单号 API Key',
    accountKeyTipPrefix: '请复制上方 ',
    accountKeyTipMid: ' 密钥并粘贴至 ',
    accountKeyTipSuffix: ' {platform} 账号凭证。OAuth Token 与代理地址仅加密保存在 {hubName}。',
  },
  proxyTest: {
    button: '测试代理',
    testing: '正在测试...',
    noProxy: '请先填写代理地址，或为账号保存代理',
    hint: '由 {hubName} 经该代理实际访问上游，不会改动账号',
    reachable: '代理可用：已连通上游',
    edgeBlocked: '代理已连通，但出口 IP 被 Cloudflare / WAF 质询拦截（HTML {status}）',
    edgeBlockedAdvice: '该出口 IP 无法正常使用，请更换代理。',
    proxyError: '代理不可用：无法连接、认证失败（407）、证书异常，或被认证门户页面拦截',
    upstreamError: '代理已连通，但上游没有返回有效响应',
    invalidProxy: '代理地址无效',
    notRun: '代理测试未能执行',
    helper: '执行程序',
    target: '上游地址',
    proxy: '代理',
    statusCode: '状态码',
    latency: '耗时',
    errorCode: '错误码'
  }
}

export type BaseMessages = typeof zh

const en: BaseMessages = {
  app: {
    brandName: '{hubName}',
    brandSub: 'Account Session Hub',
    serviceBadge: '{hubName}',
    consoleFallback: 'Console',
    footerNote: 'Sessions isolated per account',
    langToggleLabel: '中文',
    langToggleTip: 'Switch language to 简体中文',
    themeToDark: 'Switch to dark theme',
    themeToLight: 'Switch to light theme',
    autoRefreshOff: 'Auto Refresh: Off',
    autoRefresh10s: 'Every 10s',
    autoRefresh30s: 'Every 30s',
    refreshNowTip: 'Refresh current page now',
    logout: 'Sign Out',
    loggedOutToast: 'Signed out',
    autoRefreshLabel: 'Auto-refresh interval'
  },
  nav: {
    login: 'Admin Sign In',
    accounts: 'Accounts Dashboard',
    apiKeys: 'Management API Keys',
    settings: 'Global Settings'
  },
  common: {
    cancel: 'Cancel',
    close: 'Close',
    save: 'Save Changes',
    copy: 'Copy',
    open: 'Open',
    clear: 'Clear',
    search: 'Search',
    more: 'More',
    direct: 'Direct',
    directUnset: 'Direct (no proxy configured)',
    followGlobal: 'Follow Global',
    custom: 'Custom',
    on: 'On',
    off: 'Off',
    unknown: 'Unknown',
    unissued: 'Not issued',
    unnamedAccount: 'Unnamed Account',
    unnamedKey: 'Unnamed Key',
    copied: 'Copied {label}',
    copyEmpty: 'No {label} available to copy',
    copyFailed: 'Failed to copy {label}; please copy it manually',
    defaultContentLabel: 'content',
    networkErrorWithDetail: 'Network request failed: {detail}',
    networkError: 'Network connection error',
    sessionExpired: 'Session expired, please sign in again',
    requestFailedHttp: 'Request failed (HTTP {status})',
    invalidConfigPrefix: 'Invalid configuration: ',
    clauseSeparator: '; ',
    copiedCloseBtn: 'Copied, Close',
    unsafeLink: 'Invalid or unsafe link, blocked'
  },
  quotaBar: {
    used: '{percent}% used',
    remaining: '{percent}% left',
    unknown: 'Quota unknown',
    resetIn: 'resets in {time}',
    resetSoon: 'resets soon'
  },
  device: {
    failed: 'Device code authorization failed'
  },
  status: {
    all: 'All Statuses',
    active: 'Normal',
    rateLimited: 'Rate Limited',
    authExpired: 'Auth Expired',
    error: 'Error'
  },
  login: {
    subtitle: 'Standalone account session service',
    usernameLabel: 'Admin Username',
    usernamePlaceholder: 'Enter admin username',
    usernameRequired: 'Please enter admin username',
    passwordLabel: 'Admin Password',
    passwordPlaceholder: 'Enter password',
    passwordRequired: 'Please enter password',
    submitButton: 'Sign In to Console',
    invalidTokenToast: 'Server did not return a valid session token',
    successToast: 'Signed in successfully'
  },
  apiKeys: {
    title: 'Management API Keys',
    subtitle: 'Issue global management keys ({adminKeyPrefix}...) for the sup2api {platform} plugin to authorize accounts, sync accounts, and fetch quota summaries',
    createBtn: 'Create Management API Key',
    guideHeader: 'How to Connect the sup2api {platform} Plugin (Two-Tier Key Isolation)',
    guideStep1: '1. Configure the Hub Service URL',
    copyOriginBtn: 'Copy URL',
    originCopyLabel: 'Hub service URL',
    guideStep2: '2. Enter the Global Management Key',
    guideStep2DescPrefix: 'Open ',
    guideStep2DescMid1: ' Console → Plugins → ',
    guideStep2DescBold: '{platform} Plugin Settings',
    guideStep2DescMid2: ' and paste a ',
    guideStep2DescMid3: ' key created here; per-account forwarding uses each account’s dedicated ',
    guideStep2DescSuffix: ' from the Accounts Dashboard.',
    emptyText: 'No management API keys yet. Click "Create Management API Key" above.',
    colName: 'Key Name / Purpose',
    colPrefix: 'Key Prefix ({adminKeyPrefix}...)',
    colStatus: 'Status',
    colLastUsed: 'Last Used',
    colCreatedAt: 'Created At',
    colActions: 'Actions',
    statusActive: 'Active',
    revokeBtn: 'Revoke',
    keyCopyLabel: 'management API key',
    dialogTitleIssued: 'Management API Key Created',
    dialogTitleCreate: 'Create Management API Key',
    issuedNotice: 'Copy and store the full management key now (only its prefix is shown afterwards):',
    copyKeyBtn: 'Copy Key',
    nameFormLabel: 'Key Name (recommended: cluster or node label)',
    nameFormPlaceholder: 'e.g. sup2api-main-cluster',
    nameRequiredWarn: 'Please enter a management API key name (e.g. sup2api-prod)',
    issueNowBtn: 'Issue Key',
    issuedToast: 'Management API key issued',
    revokeConfirmBody: 'Revoking management key "{name}" ({masked}) prevents sup2api nodes using it from calling account provisioning and summary endpoints. Continue?',
    revokeConfirmTitle: 'Revoke Management API Key',
    revokeConfirmOk: 'Revoke',
    revokedToast: 'Management API key revoked'
  },
  accountKey: {
    resultReauthTitle: 'Account Re-authorized (Per-Account API Key Unchanged)',
    resultCreateTitle: 'Account Authorized & Saved',
    accountKeyBoxLabel: 'Per-Account API Key (bind in sup2api account credentials)',
    copyAccountKeyBtn: 'Copy Account Key',
    copyAccountKeyToastLabel: 'per-account API key',
    accountKeyTipPrefix: 'Copy the ',
    accountKeyTipMid: ' key above and paste it into your ',
    accountKeyTipSuffix: ' {platform} account credentials. OAuth tokens and proxy addresses are stored encrypted in {hubName} only.',
  },
  proxyTest: {
    button: 'Test Proxy',
    testing: 'Testing...',
    noProxy: 'Enter a proxy address, or save one for the account first',
    hint: '{hubName} reaches the real upstream through this proxy; the account is not changed',
    reachable: 'Proxy works: the upstream was reached',
    edgeBlocked: 'The proxy connects, but a Cloudflare / WAF challenge blocks its exit IP (HTML {status})',
    edgeBlockedAdvice: 'This exit IP cannot be used; choose another proxy.',
    proxyError: 'Proxy unavailable: unreachable, sign-in refused (407), bad certificate, or a captive portal answered',
    upstreamError: 'The proxy connects, but the upstream gave no usable answer',
    invalidProxy: 'Invalid proxy address',
    notRun: 'The proxy test could not run',
    helper: 'Run by',
    target: 'Upstream',
    proxy: 'Proxy',
    statusCode: 'Status',
    latency: 'Latency',
    errorCode: 'Error code'
  }
}

export interface MessageTree {
  [key: string]: string | MessageTree
}

export interface MessageCatalog<S> {
  zh: S
  en: S
}

export const baseMessages: MessageCatalog<BaseMessages> = { zh, en }

type Overrides<T> = { [K in keyof T]?: T[K] extends string ? string : Overrides<T[K]> }

function mergeTree(base: MessageTree, extra: MessageTree): MessageTree {
  const out: MessageTree = { ...base }
  for (const [key, value] of Object.entries(extra)) {
    const current = out[key]
    out[key] = typeof value === 'object' && typeof current === 'object' ? mergeTree(current, value) : value
  }
  return out
}

/** Returns the shared copy with a Hub's own messages added; a key present in both takes the Hub's text. */
export function mergeMessages<E extends MessageTree & Overrides<BaseMessages>>(
  extra: MessageCatalog<E>
): MessageCatalog<BaseMessages & E> {
  return {
    zh: mergeTree(baseMessages.zh, extra.zh) as BaseMessages & E,
    en: mergeTree(baseMessages.en, extra.en) as BaseMessages & E
  }
}
