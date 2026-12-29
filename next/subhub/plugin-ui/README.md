# @subhub/plugin-ui

What the console UIs of the Hub plugins share. The source is imported, never published. No platform is named here
(`words.spec.ts`): what differs comes from the plugin.

A plugin UI uses it with two files:

- `vite.config.ts`: `export { default } from '../../../../subhub/plugin-ui/vite.plugin'` (build and vitest)
- `tsconfig.json`: `"extends": "../../../../subhub/plugin-ui/tsconfig.plugin.json"`

and one object, created at module level: `createHubUi(useHost, 'acme')`. The shared components look up

- **messages** in the plugin's catalog: `actionFailed`, `error.*`, `oauth.*`, `device.*`, `auth.*`, `settings.*`, `issue.*`
- **classes** with the plugin's prefix (CONTRACTS §23.4): `acme-stack`, `acme-row`, ...
- **test ids** with the same prefix: `acme-oauth-start`, ...

`hubUiGaps` of `@subhub/plugin-ui/testing` lists the messages and classes a plugin lacks; its `messages.spec.ts` asserts
that there are none.

`bilingual.ts`, `externalUrl.ts` and `agentId.ts` have a copy in `../web-kit`: the images of the Hubs contain only that
package, those of the plugins only this one. `copies.spec.ts` compares them.
