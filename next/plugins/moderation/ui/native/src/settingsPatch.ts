import { fetchPluginSettings, savePluginSettings } from './host'
import { currentSettings } from './settingsForm'

/**
 * Writes some settings and keeps the others as stored now (the master switch
 * of the schemes page). The stored values are brought to the current keys
 * first (settingsForm.ts currentSettings), as a save of the settings page
 * does; secrets go back masked and are kept.
 */
export async function patchSettings(patch: Record<string, unknown>) {
  const latest = await fetchPluginSettings()
  return savePluginSettings({ ...currentSettings(latest.values || {}), ...patch })
}
