# `@subhub/web-kit`

独立 Hub 管理台（`codex-hub`、`grok-hub`、`antigravity-hub`）共用的前端底座（Vue 3 + Element Plus）：多语言与亮暗主题、API 客户端与会话管理、页面框架、登录页、管理密钥页、通用业务组件与设计变量。每个 Hub 只需补充各自的账号列表页与全局设置页。

本包按源码直接引用，不发布到 npm。在各 Hub 的 `web/` 中配置路径别名与依赖去重：

```ts
// vite.config.ts
resolve: {
  alias: [
    { find: /^@subhub\/web-kit$/, replacement: r('../../../subhub/web-kit/src/index.ts') },
    { find: /^@subhub\/web-kit\/styles\//, replacement: r('../../../subhub/web-kit/src/styles/') }
  ],
  // web-kit 源码位于控制台目录之外，必须强制复用控制台自身的依赖实例。
  dedupe: ['vue', 'vue-router', 'element-plus', '@element-plus/icons-vue']
}
```

```jsonc
// tsconfig.json：供类型检查器做同样的路径映射
"paths": {
  "@subhub/web-kit": ["../../../subhub/web-kit/src/index.ts"],
  "vue": ["./node_modules/vue"],
  "vue-router": ["./node_modules/vue-router"],
  "element-plus": ["./node_modules/element-plus"],
  "element-plus/*": ["./node_modules/element-plus/*"],
  "@element-plus/icons-vue": ["./node_modules/@element-plus/icons-vue"]
}
```

```ts
// src/kit.ts
export const kit = createHubKit({
  brand: { logoText: 'AH', hubName: 'Acme Hub', platform: 'Acme' },
  keyPrefixes: { admin: 'ach_adm_', account: 'ach_ak_' },
  storageKeys: {
    localeKey: 'ach.locale',
    themeKey: 'ach.theme',
    autoRefreshKey: 'ach.refresh',
    tokenStorageKey: 'ach.token',
    userStorageKey: 'ach.user'
  },
  messages: mergeMessages({ zh, en }) // Hub 自有文案；同名键覆盖共享文案
})

// src/main.ts
import 'element-plus/dist/index.css'
import 'element-plus/theme-chalk/dark/css-vars.css'
import '@subhub/web-kit/styles/hub-theme.css'
kit.preferences.initPreferences()
createApp(HubApp).use(ElementPlus).use(kit).use(createHubRouter({ kit, accountsView, settingsView })).mount('#app')
```

已部署管理台的 `storageKeys` 不能随意更改，否则线上已登录的管理员会话会全部失效。所有 `--cxh-*` 主题变量与 `cxh-` 类名均为跨 Hub 共用的设计令牌，前缀本身不再绑定特定平台。

## 导出清单（`src/index.ts`）

- **核心装配与路由**：`createHubKit`、`useHubKit`（及类型 `HubBrand`、`HubKit`、`HubKitOptions`、`HubStorageKeys`、`NavItem`）、`createHubRouter`
- **API 客户端**：`adminApi`、`createClient`、`types`
- **视图与框架组件**：`HubApp`、`AppLayout`、`LoginView`、`ApiKeysView`
- **通用业务组件**：`AccountKeyResultBox`（单号密钥生成与复制框）、`PreferenceToggles`（语言/主题/自动刷新切换）、`ProxyTestBox`（代理连通性实测面板）、`StatCards`（及 `StatCard` 类型）、`QuotaBar`（`mode="used"` 或 `"remaining"`）、`ExternalLink`（打开 Hub 返回外部链接的唯一安全出口）
- **组合式函数（Composables）**：`createAccountsList`（列表、筛选与搜索提交）、`createPreferences`、`useAutoRefresh`、`useDevicePolling`、`useHubSettings`（加载完成前与保存期间防误改的设置表单）、`useProbeRun`（并发模型探活）
- **国际化与工具函数**：`bilingual`、`messages`、`agentId`、`validateCallbackUrl`（`callback.ts`，OAuth 回调地址与 `#fragment` 校验）、`externalUrl`、`format`、`parse`、`runPool`（`pool.ts`）

## 本地检查与跨包同步

在 `next/subhub/web-kit` 下执行：

```sh
npm ci && npm run typecheck && npm test -- --run
```

`bilingual.ts`、`externalUrl.ts` 与 `agentId.ts` 在 `../plugin-ui` 中保留完全一致的副本（Hub 镜像只打入 `web-kit`，薄插件只打入 `plugin-ui`），由 `src/copies.spec.ts` 自动校验两处字节一致。
