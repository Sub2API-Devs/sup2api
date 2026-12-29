import type { PluginHost } from '@sub2api/host'
import GrokBuildAuthForm from './GrokBuildAuthForm.vue'
import GrokBuildBillingTab from './GrokBuildBillingTab.vue'
import GrokBuildIssueBadge from './GrokBuildIssueBadge.vue'
import GrokBuildSettings from './GrokBuildSettings.vue'
import messages from './messages'
import { accountIssues, setHost } from './host'
import './grok-build.css'

export function register(host: PluginHost) {
  setHost(host)
  host.addMessages(messages)
  host.registerComponent('GrokBuildAuthForm', GrokBuildAuthForm)
  host.registerComponent('GrokBuildSettings', GrokBuildSettings)
  host.registerComponent('GrokBuildBillingTab', GrokBuildBillingTab)
  host.registerComponent('GrokBuildIssueBadge', GrokBuildIssueBadge)
}

export function unregister() {
  accountIssues.clear()
  setHost(null)
}
