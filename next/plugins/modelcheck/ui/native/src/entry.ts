import type { PluginHost } from '@sub2api/host'
import { lazyPage } from '@sub2api/ui'
import ModelCheckAccountBadge from './ModelCheckAccountBadge.vue'
import ModelCheckMismatchChip from './ModelCheckMismatchChip.vue'
import messages from './messages'
import { setHost } from './host'
import './modelcheck.css'

// Native UI entry of the modelcheck plugin (manifest ui.native.entry). The
// component names match manifest ui.pages[].component and ui.slots[].component
// (CONTRACTS §164.6). The page and the account detail tab are lazy (loaded
// when first shown); the account list slots are small and bundled with the entry.
export function register(host: PluginHost) {
  setHost(host)
  host.addMessages(messages)
  host.registerComponent('ModelCheckDashboard', lazyPage(() => import('./ModelCheckDashboard.vue')))
  host.registerComponent('ModelCheckMismatchChip', ModelCheckMismatchChip)
  host.registerComponent('ModelCheckAccountBadge', ModelCheckAccountBadge)
  host.registerComponent('ModelCheckAccountTab', lazyPage(() => import('./ModelCheckAccountTab.vue')))
  host.registerComponent('ModelCheckModal', lazyPage(() => import('./ModelCheckModal.vue')))
}

export function unregister() {
  setHost(null)
}
