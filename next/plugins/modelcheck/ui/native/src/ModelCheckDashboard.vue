<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { SButton, SPageHeader, STabs } from '@sub2api/ui'
import StatusTab from './StatusTab.vue'
import ConfigTab from './ConfigTab.vue'
import { useMcHost } from './host'

// Model verification page (CONTRACTS §164): the results and the
// configuration. Tabs are mounted on first visit and synced to ?tab; the
// account pages link here with ?account=<id>, which presets the results'
// account filter and is then dropped from the address.
const host = useMcHost()
const t = host.t

type TabKey = 'status' | 'config'
const tabs = computed(() => (['status', 'config'] as const).map(key => ({ key, label: t(`tabs.${key}`) })))

const query = host.router.currentRoute.value.query
const initialTab: TabKey = query.tab === 'config' ? 'config' : 'status'
const presetAccount = typeof query.account === 'string' && /^\d+$/.test(query.account) ? Number(query.account) : 0
if (presetAccount) {
  void host.router.replace({ query: Object.fromEntries(Object.entries(query).filter(([k]) => k !== 'account')) })
}

const tab = ref<TabKey>(initialTab)
const visited = ref(new Set<TabKey>([tab.value]))

watch(tab, v => {
  if (!visited.value.has(v)) visited.value = new Set([...visited.value, v])
  const route = host.router.currentRoute.value
  if (route.query.tab !== v) void host.router.replace({ query: { ...route.query, tab: v } })
})

// Tabs with reload(), refreshed by the header button.
const refs: Partial<Record<TabKey, { reload?: () => unknown } | null>> = {}
const setRef = (k: TabKey) => (el: unknown) => (refs[k] = el as { reload?: () => unknown } | null)
const refreshing = ref(false)
async function refresh() {
  refreshing.value = true
  try {
    await refs[tab.value]?.reload?.()
  } finally {
    refreshing.value = false
  }
}
</script>

<template>
  <div>
    <SPageHeader :title="t('title')" :description="t('subtitle')" />
    <STabs v-model="tab" :tabs="tabs">
      <template #end>
        <SButton icon="refresh" :loading="refreshing" @click="refresh">{{ t('refresh') }}</SButton>
      </template>
      <StatusTab v-if="visited.has('status')" v-show="tab === 'status'" :ref="setRef('status')" :account-id="presetAccount" />
      <ConfigTab v-if="visited.has('config')" v-show="tab === 'config'" :ref="setRef('config')" />
    </STabs>
  </div>
</template>
