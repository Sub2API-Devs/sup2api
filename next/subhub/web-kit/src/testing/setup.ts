import { beforeEach } from 'vitest'
import { kit } from './kit'

// happy-dom reports an English browser; specs assert the Chinese copy unless they switch.
beforeEach(() => {
  kit.preferences.setLocale('zh')
})
