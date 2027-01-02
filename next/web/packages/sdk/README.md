# @sub2api/sdk

开发 [sub2api](https://github.com/touwaeriol/sup2api) 插件原生界面（`ui/native/`）的 npm 包：在任何仓库里 `npm install` 就能写界面、做类型检查、跑测试和打包。

_English: everything a sub2api native plugin UI needs outside the sup2api repository: the component library, the host API and the Vite preset. The console supplies the components at runtime; they are never bundled into a plugin. See the snippets below._

| 入口                                | 内容                                                                                             |
| ----------------------------------- | ------------------------------------------------------------------------------------------------ |
| `@sub2api/sdk/ui`                   | 组件库（`SButton`、`STable`、`SForm`、`usePluginSettings` 等）                                   |
| `@sub2api/sdk/ui/testing`           | 组件与表单的测试辅助，只在 spec 里用                                                             |
| `@sub2api/sdk/host`                 | 宿主 API：带会话的请求、路由、文案、权限、提示（`PluginHost`、`definePluginHost`、`useList` 等） |
| `@sub2api/sdk/vite-preset`          | `sub2apiPlugin()`（构建）、`sub2apiVitest()`（测试）、`HOST_UI_VERSION`                          |
| `@sub2api/sdk/tsconfig.plugin.json` | 插件工程的基础 tsconfig                                                                          |

## 安装

```sh
npm install -D @sub2api/sdk vue@^3.5 vue-router@^4.6 vue-i18n@^11 \
  vite@^7 @vitejs/plugin-vue@^6 typescript@~5.9 vue-tsc@^3 \
  vitest@^5 @vue/test-utils@^2.4 happy-dom@^20
```

除 `vue` 外都是可选的 peer 依赖，按用到的入口装：

| 用到          | 需要                                                                       |
| ------------- | -------------------------------------------------------------------------- |
| `host`        | `vue`、`vue-router`                                                        |
| `ui`          | 上一行，加 `vue-i18n`；测试里真的渲染图表（`SChart`）时再加 `echarts@^5.6` |
| `ui/testing`  | 上一行，加 `vitest`、`@vue/test-utils`、`happy-dom`                        |
| `vite-preset` | `vue`、`vite`、`@vitejs/plugin-vue`                                        |

## 最小工程

`tsconfig.json`：

```json
{
  "extends": "@sub2api/sdk/tsconfig.plugin.json",
  "include": ["src/**/*.ts", "src/**/*.vue"]
}
```

`vite.config.ts`（`src/entry.ts` → `dist/entry.js`）：

```ts
import { defineConfig } from 'vite'
import { sub2apiPlugin } from '@sub2api/sdk/vite-preset'

export default defineConfig(sub2apiPlugin())
```

`vitest.config.ts`：

```ts
import { defineConfig } from 'vitest/config'
import { sub2apiVitest } from '@sub2api/sdk/vite-preset'

export default defineConfig(sub2apiVitest())
```

`package.json` 的脚本：

```json
{
  "type": "module",
  "scripts": {
    "typecheck": "vue-tsc --noEmit",
    "test": "vitest run",
    "build": "vite build"
  }
}
```

`src/entry.ts`：

```ts
import type { PluginHost } from '@sub2api/sdk/host'
import Hello from './Hello.vue'

export function register(host: PluginHost) {
  host.registerComponent('Hello', Hello)
}
```

`src/Hello.vue`：

```vue
<script setup lang="ts">
import { SButton, SCard } from '@sub2api/sdk/ui'
</script>

<template>
  <SCard title="Hello"><SButton variant="primary">OK</SButton></SCard>
</template>
```

把 `dist/` 放到插件包的 `ui/native/`，清单的 `ui.native.entry` 指向 `ui/native/entry.js`，并声明 `hostUICompat`。

## 两种导入写法

`@sub2api/ui`、`@sub2api/host` 是控制台在运行时提供的名字（import map）。源码里两种写法都可以，也可以混用：

- 新写法 `@sub2api/sdk/ui`、`@sub2api/sdk/host`：构建时由 `sub2apiPlugin()` 改写成运行时的名字。
- 旧写法 `@sub2api/ui`、`@sub2api/host`、`@sub2api/ui/testing`：类型由 `tsconfig.plugin.json` 的 `paths` 指到本包，测试由 `sub2apiVitest()` 的别名指到本包，构建时原样保留。从 sup2api 仓库搬出来的插件不用改源码。

两种写法的产物相同，都只导入 `@sub2api/ui` 和 `@sub2api/host`，不需要升级核心。组件、样式和图标由控制台提供，不会打进插件。

工程自己的 tsconfig 要加 `paths` 时，TypeScript 会用它整个替换基础配置里的 `paths`，用旧写法的工程要把这三条重复一遍（路径相对于该 tsconfig）：

```json
{
  "extends": "@sub2api/sdk/tsconfig.plugin.json",
  "compilerOptions": {
    "paths": {
      "@acme/shared": ["../shared/src/index.ts"],
      "@sub2api/ui/testing": ["./node_modules/@sub2api/sdk/dist/types/ui/src/testing/index.d.ts"],
      "@sub2api/ui": ["./node_modules/@sub2api/sdk/dist/types/ui/src/index.d.ts"],
      "@sub2api/host": ["./node_modules/@sub2api/sdk/dist/types/host/src/index.d.ts"]
    }
  }
}
```

几个插件共用一份源码时，把 `node_modules` 装在它们共同的上级目录（例如 npm workspaces 的根），共用的源码才能找到 `vue` 和本包。

`moduleResolution` 必须是 `Bundler`（基础 tsconfig 已设好）。

## 版本

主版本和次版本等于控制台的界面契约 `HOST_UI_VERSION`：`4.6.x` 对应控制台 4.6。插件用到哪个次版本新增的接口，清单的 `hostUICompat` 就写到哪个，例如 `"^4.6"`；只用 4.0 接口的写 `"^4.0"`，可以在更旧的控制台上加载。修订号可以超前，只表示本包自己的修正。

组件用法见 [`packages/ui/README.md`](https://github.com/touwaeriol/sup2api/blob/develop/next/web/packages/ui/README.md)，接口与约定见 [CONTRACTS §23](https://github.com/touwaeriol/sup2api/blob/develop/next/docs/CONTRACTS.md)。

## 许可证

LGPL-3.0-or-later，见 `LICENSE`。源码在 [`next/web/packages`](https://github.com/touwaeriol/sup2api/tree/develop/next/web/packages)。
