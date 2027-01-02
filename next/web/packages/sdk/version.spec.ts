import { expect, it } from 'vitest'
import { HOST_UI_VERSION } from '@sub2api/host'
import { HOST_UI_VERSION as PRESET_VERSION } from '../vite-preset/index.js'
import host from '../host/package.json'
import preset from '../vite-preset/package.json'
import ui from '../ui/package.json'
import sdk from './package.json'

// @sub2api/sdk 4.6.x describes the host UI contract 4.6: same major and minor.
// Its patch may run ahead, for a fix of the package alone (npm never takes a
// version twice).
it('the package versions follow HOST_UI_VERSION', () => {
  expect([PRESET_VERSION, ui.version, host.version, preset.version]).toEqual(Array(4).fill(HOST_UI_VERSION))
  const [major, minor, patch] = HOST_UI_VERSION.split('.').map(Number)
  const released = sdk.version.split('-')[0].split('.').map(Number)
  expect(released.slice(0, 2)).toEqual([major, minor])
  expect(released[2]).toBeGreaterThanOrEqual(patch)
})
