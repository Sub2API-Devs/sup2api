import { defineConfig, mergeConfig } from 'vitest/config'
import viteConfig from './vite.config'

export default mergeConfig(
  viteConfig,
  defineConfig({
    test: {
      environment: 'happy-dom',
      include: ['src/**/*.spec.ts'],
      server: { deps: { inline: ['element-plus'] } },
      setupFiles: ['./src/testing/setup.ts'],
      restoreMocks: true
    }
  })
)
