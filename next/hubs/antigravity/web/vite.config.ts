import { fileURLToPath, URL } from 'node:url'
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

const path = (relative: string) => fileURLToPath(new URL(relative, import.meta.url))

const HUB = { target: 'http://127.0.0.1:18920', changeOrigin: true }

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: [
      { find: /^@\//, replacement: path('./src/') },
      { find: /^@subhub\/web-kit$/, replacement: path('../../../subhub/web-kit/src/index.ts') },
      { find: /^@subhub\/web-kit\/styles\//, replacement: path('../../../subhub/web-kit/src/styles/') }
    ],
    // The kit's sources lie outside this project: they must use the packages installed here, not their own.
    dedupe: ['vue', 'vue-router', 'element-plus', '@element-plus/icons-vue']
  },
  server: {
    port: 5176,
    // Regular expressions, so that '/v1' does not also claim '/v1beta' or page paths starting alike.
    proxy: {
      '^/api/': HUB,
      '^/v1/': HUB,
      '^/v1beta/': HUB,
      '^/healthz$': HUB
    }
  },
  build: {
    outDir: '../internal/webui/dist',
    emptyOutDir: true,
    chunkSizeWarningLimit: 1200,
    rollupOptions: {
      output: {
        manualChunks: {
          'vue-vendor': ['vue', 'vue-router'],
          'element-plus': ['element-plus', '@element-plus/icons-vue']
        }
      }
    }
  }
})
