// Build and test config of the plugin UIs that use this package. A plugin's vite.config.ts is
//   export { default } from '../../../../subhub/plugin-ui/vite.plugin'
// The image build keeps the layout of the repository (deploy/docker/collect-ui.sh), so the paths hold there, too.
// The packages of the console are not resolvable from here by name, hence no import of vite itself.
import { fileURLToPath } from 'node:url'
import { sub2apiPlugin } from '../../web/packages/vite-preset/index.js'
import consoleTests from '../../web/vitest.config'

const r = (path: string) => fileURLToPath(new URL(path, import.meta.url))

const base = process.env.VITEST ? consoleTests : sub2apiPlugin()

export default {
  ...base,
  plugins: [
    ...(base.plugins ?? []),
    {
      name: 'subhub:plugin-ui',
      config: () => ({
        // The specs read the raw code of this package and the plugin's style sheet, which vitest empties by default.
        test: { css: true },
        server: { fs: { allow: [r('../..')] } },
        resolve: {
          alias: [
            { find: /^@subhub\/plugin-ui$/, replacement: r('./src/index.ts') },
            { find: /^@subhub\/plugin-ui\/testing$/, replacement: r('./src/testing.ts') }
          ]
        }
      })
    }
  ]
}
