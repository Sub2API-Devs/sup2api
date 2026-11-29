import type { PluginHost } from '@sub2api/host'
import GrokBuildAuthForm from './GrokBuildAuthForm.vue'
import GrokBuildBillingTab from './GrokBuildBillingTab.vue'
import GrokBuildSettings from './GrokBuildSettings.vue'
import messages from './messages'
import { setHost } from './host'
import './grok-build.css'

export function register(host: PluginHost) {
  setHost(host)
  host.addMessages(messages)
  host.registerComponent('GrokBuildAuthForm', GrokBuildAuthForm)
  host.registerComponent('GrokBuildSettings', GrokBuildSettings)
  host.registerComponent('GrokBuildBillingTab', GrokBuildBillingTab)
}

export function unregister() {
  setHost(null)
}
