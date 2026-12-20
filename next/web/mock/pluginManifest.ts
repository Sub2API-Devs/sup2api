import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

/** The manifest of plugins/<key>, so a mock follows the plugin it stands in for. */
export function pluginManifest(key: string): any {
  return JSON.parse(readFileSync(fileURLToPath(new URL(`../../plugins/${key}/manifest.json`, import.meta.url)), 'utf8'))
}

/** The version fields of /ui/plugins for plugin `key`, read from its manifest. */
export function uiPluginVersion(key: string) {
  const { version, hostUICompat } = pluginManifest(key)
  return { version, asset_base: `/plugin-ui/${key}/${version}-dev`, host_ui_compat: hostUICompat }
}
