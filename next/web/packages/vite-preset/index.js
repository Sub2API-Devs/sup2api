// Vite preset for sub2api native plugin UIs.
//
//   // vite.config.ts
//   import { defineConfig } from 'vite'
//   import { sub2apiPlugin } from '@sub2api/sdk/vite-preset'
//   export default defineConfig(sub2apiPlugin({ entry: 'src/entry.ts' }))
//
// Output: dist/entry.js (ES module exporting register/unregister), optional
// dist/entry.css (linked automatically by entry.js), dist/chunks/*.
// The shared modules below are provided by the console through an import map
// and must never be bundled into a plugin.

import vue from '@vitejs/plugin-vue'

export const SHARED_MODULES = ['vue', 'vue-router', 'pinia', 'vue-i18n', '@sub2api/ui', '@sub2api/host']

/** Host UI contract version the preset targets (manifest hostUICompat). */
export const HOST_UI_VERSION = '4.6.0'

// The npm package @sub2api/sdk carries the two console packages as
// @sub2api/sdk/ui and @sub2api/sdk/host. The import map only knows the names
// without "sdk/", so a built plugin imports those, on any console.
const runtimeName = id => id.replace(/^@sub2api\/sdk\/(ui|host)(?=\/|$)/, '@sub2api/$1')

function isShared(id) {
  const name = runtimeName(id)
  return SHARED_MODULES.some(m => name === m || name.startsWith(m + '/'))
}

const VUE_FLAGS = {
  __VUE_OPTIONS_API__: 'true',
  __VUE_PROD_DEVTOOLS__: 'false',
  __VUE_PROD_HYDRATION_MISMATCH_DETAILS__: 'false'
}

// Makes entry.js add <link rel="stylesheet"> for the extracted CSS, relative
// to its own URL (same origin as the console, so CSP needs no changes).
function cssLink() {
  return {
    name: 'sub2api:css-link',
    apply: 'build',
    enforce: 'post',
    generateBundle(_, bundle) {
      const css = Object.values(bundle).filter(f => f.type === 'asset' && f.fileName.endsWith('.css'))
      const entry = Object.values(bundle).find(f => f.type === 'chunk' && f.isEntry)
      if (!entry || css.length === 0) return
      const loader =
        `(function(){if(typeof document==='undefined')return;` +
        css
          .map(
            c =>
              `{var h=new URL(${JSON.stringify('./' + c.fileName)},import.meta.url).href;` +
              `if(!document.querySelector('link[href="'+h+'"]')){var l=document.createElement('link');l.rel='stylesheet';l.href=h;document.head.appendChild(l);}}`
          )
          .join('') +
        `})();\n`
      entry.code = loader + entry.code
    }
  }
}

/**
 * @param {import('./index').Sub2apiPluginOptions} [options]
 * @returns {import('vite').UserConfig}
 */
export function sub2apiPlugin(options = {}) {
  const { entry = 'src/entry.ts', outDir = 'dist', vue: vueOptions, minify = true } = options
  return {
    plugins: [vue(vueOptions), cssLink()],
    define: {
      'process.env.NODE_ENV': JSON.stringify('production'),
      ...VUE_FLAGS
    },
    build: {
      outDir,
      emptyOutDir: true,
      target: 'es2022',
      minify,
      cssCodeSplit: false,
      lib: {
        entry,
        formats: ['es'],
        fileName: () => 'entry.js',
        cssFileName: 'entry'
      },
      rollupOptions: {
        external: isShared,
        output: {
          paths: runtimeName,
          chunkFileNames: 'chunks/[name]-[hash].js',
          assetFileNames: info => {
            const name = (info.names && info.names[0]) || info.name || ''
            return name.endsWith('.css') ? 'entry.css' : 'assets/[name]-[hash][extname]'
          }
        }
      }
    }
  }
}

/**
 * Vitest config of a plugin project that installs @sub2api/sdk. Code written
 * with the names @sub2api/ui and @sub2api/host gets the same modules as code
 * importing @sub2api/sdk/ui and @sub2api/sdk/host. Projects inside the
 * sup2api repository use web/vitest.config.ts instead.
 * @param {import('./index').Sub2apiVitestOptions} [options]
 * @returns {import('vite').UserConfig}
 */
export function sub2apiVitest(options = {}) {
  return {
    plugins: [vue(options.vue)],
    resolve: {
      alias: [{ find: /^@sub2api\/(ui|host)(?=\/|$)/, replacement: '@sub2api/sdk/$1' }],
      // One copy each, also for sources outside the project directory.
      dedupe: ['vue', 'vue-router', 'vue-i18n', 'pinia', '@vue/test-utils', '@sub2api/sdk']
    },
    define: VUE_FLAGS,
    test: { environment: 'happy-dom', include: ['src/**/*.spec.ts'], restoreMocks: true }
  }
}

export default sub2apiPlugin
