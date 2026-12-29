import type { PluginHost } from '@sub2api/host'
import AntigravityAccountTab from './AntigravityAccountTab.vue'
import AntigravityAuthForm from './AntigravityAuthForm.vue'
import AntigravityIssueBadge from './AntigravityIssueBadge.vue'
import AntigravityIssueModal from './AntigravityIssueModal.vue'
import AntigravityPlanBadge from './AntigravityPlanBadge.vue'
import AntigravitySettings from './AntigravitySettings.vue'
import { issueCache, subscriptionCache } from './caches'
import { setHost } from './host'
import messages from './messages'
import './antigravity.css'

// Native UI entry of the antigravity plugin (manifest ui.native.entry).
export function register(host: PluginHost) {
  setHost(host)
  host.addMessages(messages)
  host.registerComponent('AntigravitySettings', AntigravitySettings)
  host.registerComponent('AntigravityAuthForm', AntigravityAuthForm)
  host.registerComponent('AntigravityPlanBadge', AntigravityPlanBadge)
  host.registerComponent('AntigravityIssueBadge', AntigravityIssueBadge)
  host.registerComponent('AntigravityIssueModal', AntigravityIssueModal)
  host.registerComponent('AntigravityAccountTab', AntigravityAccountTab)
}

export function unregister() {
  subscriptionCache.invalidate()
  issueCache.invalidate()
  setHost(null)
}
