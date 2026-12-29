import { config } from '@vue/test-utils'
import { beforeEach } from 'vitest'
import { kit } from '@/kit'

// The shared components read the kit from the app, as in main.ts.
config.global.plugins.push(kit)

// happy-dom reports an English browser; specs assert the Chinese copy unless they switch.
beforeEach(() => {
  kit.preferences.setLocale('zh')
})
