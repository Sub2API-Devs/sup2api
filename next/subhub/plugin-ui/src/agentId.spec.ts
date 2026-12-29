import { afterEach, describe, expect, it, vi } from 'vitest'
import { generateAgentUuidV5, uuidV5 } from './agentId'

describe('agent ids', () => {
  afterEach(() => vi.unstubAllGlobals())

  // Reference values of Python's uuid.uuid5(uuid.NAMESPACE_OID, name); the lengths cross the block borders of SHA-1.
  it.each([
    ['', '0a68eb57-c88a-5f34-9e9d-27f85e68af4f'],
    ['example', '5c9ef7cb-8c94-5df0-8168-aaa47e3d5da2'],
    ['代理', 'fbec0e00-3f0c-5560-a336-a68df6cf9570'],
    ['a'.repeat(39), 'f1174096-d32f-59b7-923f-13108e6b8840'],
    ['a'.repeat(40), '4c47ad2e-5862-579b-92b9-6cd177de2a7a'],
    ['a'.repeat(47), 'feef1ce5-4cc5-5581-a37f-3c12cbe540f7'],
    ['a'.repeat(48), 'e0c791fb-9e10-5a2b-8ddb-eeda3783c45a'],
    ['a'.repeat(64), '93c2c47d-e454-5994-9ab9-0f2f7dfe244c'],
    ['a'.repeat(200), '42120d79-f4ed-549a-8bc2-2963aa30cd8c']
  ])('makes the UUID v5 of a name (%#)', (name, want) => {
    expect(uuidV5(name)).toBe(want)
  })

  it('makes a new v5 each time, also without crypto.randomUUID and crypto.subtle of secure pages', () => {
    const getRandomValues = crypto.getRandomValues.bind(crypto)
    vi.stubGlobal('crypto', { getRandomValues })
    const ids = Array.from({ length: 50 }, generateAgentUuidV5)
    expect(new Set(ids).size).toBe(50)
    expect(ids.filter((id) => id[14] !== '5' || !'89ab'.includes(id[19]))).toEqual([])
  })
})
