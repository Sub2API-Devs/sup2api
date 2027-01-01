# `@subhub/plugin-ui`

薄适配插件（`codex`、`grok_build`、`antigravity`）在 `sup2api` 控制台原生界面共用的前端源码包。按源码直接引用、不发布到 npm；包内不出现任何具体平台名称（由 `words.spec.ts` 守卫），平台差异全部由各插件传入。

## 接入方式

插件前端目录（`ui/native/`）通过两份预设配置接入：

- `vite.config.ts`：`export { default } from '../../../../subhub/plugin-ui/vite.plugin'`（统一构建与 Vitest 配置）
- `tsconfig.json`：`"extends": "../../../../subhub/plugin-ui/tsconfig.plugin.json"`

并在模块顶层创建一次 `createHubUi(useHost, 'acme')`。共享组件与辅助函数自动按前缀查找：

- **国际化文案键**：插件词表中的 `actionFailed`、`error.*`、`oauth.*`、`device.*`、`auth.*`、`settings.*`、`issue.*`
- **样式类名**（遵守 CONTRACTS §23.4 插件类名前缀隔离）：`acme-stack`、`acme-row` 等
- **测试标识（`data-testid`）**：`acme-oauth-start` 等

## 共享组件与能力（`src/index.ts`）

- **组件**：`HubConnectionGroup`、`HubRemoteGroups`（插件设置页的 Hub 连接测试与远端全局设置）、`HubOAuthFlow`、`HubDeviceFlow`、`HubKeyVerifyPanel`（账号弹窗的 OAuth / 设备码授权与单号密钥核验）、`HubAccountIssue`、`HubIssueBadge`、`HubIssueAlert`（账号列表异常徽标与详情恢复弹窗）、`HubExternalLink`
- **组合式函数与工具**：`createHubUi`、`useHubPluginSettings`、`useAccountIssue`、`accountIssue`、`issueDescription`、`callbackShape`（`callback.ts`）、`devicePolling`、`proxyTicket`、`summaryCache`、`latest`、`hubMessages`、`hubRules`、`bilingual`、`externalUrl`、`agentId`
- **契约自检（`@subhub/plugin-ui/testing`）**：`hubUiGaps` 列出插件缺失的文案键与样式类，各插件在 `messages.spec.ts` 中断言缺口为空。

## 跨包副本一致性

`bilingual.ts`、`externalUrl.ts` 与 `agentId.ts` 在 `../web-kit` 中有同名副本：Hub 镜像只包含 `web-kit`，薄插件包只包含 `plugin-ui`，两者互不跨目录引用，由 `copies.spec.ts` 校验完全一致。注意本包 `src/` 下的非测试源码计入薄插件的打包 `source_digest`，修改生产源码后若对应薄插件版本已在索引仓库登记，必须同步升级薄插件版本号。
