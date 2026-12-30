import { fileURLToPath, URL } from 'node:url'
import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'

const path = (relative: string) => fileURLToPath(new URL(relative, import.meta.url))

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
    port: 5175,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:8090',
        changeOrigin: true
      },
      '/v1': {
        target: 'http://127.0.0.1:8090',
        changeOrigin: true,
        ws: true
      }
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
  },
  test: {
    environment: 'happy-dom',
    include: ['src/**/*.spec.ts'],
    server: { deps: { inline: ['element-plus'] } },
    setupFiles: ['./src/testing/setup.ts'],
    restoreMocks: true
  }
})
