import { describe, expect, it } from 'vitest'
import { watchNew } from './status'

describe('watchNew', () => {
  it('counts the entries with new hits', () => {
    expect(watchNew({ watching: 4, watching_with_new: 0 })).toEqual({ watching: 0, total: 0 })
    expect(watchNew({ watching: 4, watching_with_new: 2 })).toEqual({ watching: 2, total: 2 })
  })
})
