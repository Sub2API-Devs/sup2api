import { beforeEach } from 'vitest'
import { setLocale } from '@/composables/usePreferences'

// happy-dom reports an English browser; specs assert the Chinese copy unless they switch.
beforeEach(() => {
  setLocale('zh')
})
