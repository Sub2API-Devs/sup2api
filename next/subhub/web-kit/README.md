# web-kit

Shared console of the standalone Hubs (Vue 3 + Element Plus): language and theme, API client and session, page frame,
sign-in page, management key page, theme tokens. A Hub adds its own accounts and settings pages.

It is imported as source and never published. In the Hub's console:

```ts
// vite.config.ts
resolve: {
  alias: [
    { find: /^@subhub\/web-kit$/, replacement: r('../../../subhub/web-kit/src/index.ts') },
    { find: /^@subhub\/web-kit\/styles\//, replacement: r('../../../subhub/web-kit/src/styles/') }
  ],
  // The kit's files lie outside the console: they must use the console's packages, not their own.
  dedupe: ['vue', 'vue-router', 'element-plus', '@element-plus/icons-vue']
}
```

```jsonc
// tsconfig.json: the same for the type checker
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
  storageKeys: { localeKey: 'ach.locale', themeKey: 'ach.theme', autoRefreshKey: 'ach.refresh', tokenStorageKey: 'ach.token', userStorageKey: 'ach.user' },
  messages: mergeMessages({ zh, en }) // the Hub's own copy; the same key overrides the shared text
})

// src/main.ts
import 'element-plus/dist/index.css'
import 'element-plus/theme-chalk/dark/css-vars.css'
import '@subhub/web-kit/styles/hub-theme.css'
kit.preferences.initPreferences()
createApp(HubApp).use(ElementPlus).use(kit).use(createHubRouter({ kit, accountsView, settingsView })).mount('#app')
```

Storage keys of a deployed console must stay as they are, or every administrator is signed out. All `--cxh-*` theme
tokens and `cxh-` class names are the shared design tokens; the prefix has no meaning beyond that.

Shared page logic: `createAccountsList` (list, filters, submitted search), `useHubSettings` (settings form that cannot be
edited before it is loaded or while it is saved), `useDevicePolling`, `useProbeRun` (model tests) and `runPool`; components
`StatCards`, `QuotaBar` (`mode="used"` or `"remaining"`) and `ExternalLink`, the only way to open an address a Hub reported.

Checks: `npm ci && npm run typecheck && npm test`. `bilingual.ts`, `externalUrl.ts` and `agentId.ts` have copies in
`../plugin-ui`; `src/copies.spec.ts` keeps them the same.
