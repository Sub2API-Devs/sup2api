<script setup lang="ts">
// The detail of a protocol (design #25 §UB.2.3): its converters, the
// accounts opening it and the history of its inbound converter. The tab is
// the page's to keep (in the address), so a link can open any of them.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SDrawer, SLink, STabs, type TabItem } from '@sub2api/ui'
import type { ProtocolInfo } from '@/api/types'
import PlatformBadge from '@/components/platform/PlatformBadge.vue'
import { useAuthStore } from '@/stores/auth'
import { useDomainName } from '@/views/accounts/protocols/protocolDomains'
import { useProtocolLabels } from '@/views/accounts/protocols/protocolLabels'
import ProtocolAccounts from './ProtocolAccounts.vue'
import ProtocolConverters from './ProtocolConverters.vue'
import ProtocolEvents from './ProtocolEvents.vue'
import { openingAccounts, type DrawerTab } from './protocols'
import { useProviderNames } from './providerNames'

const props = defineProps<{ protocol: ProtocolInfo | null; tab: DrawerTab }>()
const emit = defineEmits<{ (e: 'close'): void; (e: 'update:tab', tab: DrawerTab): void; (e: 'changed'): void }>()
const { t } = useI18n()
const auth = useAuthStore()
const { protocolName } = useProtocolLabels()
const names = useProviderNames()
const domainName = useDomainName()

const name = computed(() => (props.protocol ? protocolName(props.protocol.protocol, props.protocol.label) : ''))
const tabs = computed<TabItem[]>(() => {
  const p = props.protocol
  if (!p) return []
  return [
    { key: 'converters', label: t('protocols.drawer.tabs.converters') },
    // Listing accounts takes its own permission; without it the tab is not there.
    ...(auth.has('account:read') ? [{ key: 'accounts', label: `${t('protocols.drawer.tabs.accounts')} ${openingAccounts(p)}` }] : []),
    { key: 'events', label: t('protocols.drawer.tabs.events') }
  ]
})
/** The tab shown: the address's, unless the viewer may not see it. */
const shown = computed<DrawerTab>(() => (tabs.value.some((x) => x.key === props.tab) ? props.tab : 'converters'))
</script>

<template>
  <SDrawer :open="!!protocol" :title="name" :description="protocol?.protocol" width="lg" @close="emit('close')">
    <div v-if="protocol" class="flex flex-col gap-4" data-testid="protocol-drawer">
      <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm text-fg-muted">
        <PlatformBadge v-if="protocol.platform" :id="protocol.platform" />
        <span data-testid="protocol-owner">
          {{ t('protocols.owner.label') }}
          <SLink v-if="names.pluginPath(protocol.owner)" :to="names.pluginPath(protocol.owner)">{{ names.ownerName(protocol.owner) }}</SLink>
          <template v-else>{{ names.ownerName(protocol.owner) }}</template>
        </span>
        <span v-if="protocol.domain">{{ t('protocols.owner.domain', { domain: domainName(protocol.domain) }) }}</span>
      </div>
      <STabs :tabs="tabs" :model-value="shown" show-single @update:model-value="emit('update:tab', $event as DrawerTab)">
        <ProtocolConverters v-if="shown === 'converters'" :key="protocol.protocol" :protocol="protocol" :name="name" @changed="emit('changed')" />
        <ProtocolAccounts v-else-if="shown === 'accounts'" :protocol="protocol.protocol" />
        <ProtocolEvents v-else :protocol="protocol.protocol" />
      </STabs>
    </div>
  </SDrawer>
</template>
