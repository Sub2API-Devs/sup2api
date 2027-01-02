import { expect, it } from 'vitest'
import { HOST_UI_VERSION } from '@sub2api/host'
import { HOST_UI_VERSION as PRESET_VERSION } from '../vite-preset/index.js'
import host from '../host/package.json'
import preset from '../vite-preset/package.json'
import ui from '../ui/package.json'

// The version of @sub2api/sdk itself is the core's: build.mjs writes it, check-release.sh checks it.
it('the sources of the SDK agree on HOST_UI_VERSION', () => {
  expect([PRESET_VERSION, ui.version, host.version, preset.version]).toEqual(Array(4).fill(HOST_UI_VERSION))
})
