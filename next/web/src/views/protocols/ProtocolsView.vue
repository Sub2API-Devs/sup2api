<script setup lang="ts">
// Protocols and conversion (design #25 §UB.2): who converts each protocol
// and which accounts open it. GET /protocols gives everything at once (a
// few dozen protocols), so searching and filtering happen here. The list
// goes by what a protocol carries (its domain: chat, images, embeddings,
// count_tokens, other), then in the server's order. A protocol's
// detail is a drawer the address names (?protocol=<id>&tab=<tab>), so other
// pages can link to it. The search, filters and view are in the address too.
import { computed, onMounted, ref, toRefs, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { api, urlEnum, useUrlState } from '@sub2api/host'
import { SAlert, SBadge, SButton, SCheckbox, SEmpty, SHint, SInput, SLink, SPageHeader, SSegmented, SSelect, STable, toast, useViewport, type TableColumn } from '@sub2api/ui'
import type { ProtocolEvent, ProtocolInfo } from '@/api/types'
import ProblemIcon from '@/components/ProblemIcon.vue'
import PlatformBadge from '@/components/platform/PlatformBadge.vue'
import { useOptionalT } from '@/composables/optionalText'
import { useAuthStore } from '@/stores/auth'
import { notifyError } from '@/utils/errors'
import { byDomain, useDomainName } from '@/views/accounts/protocols/protocolDomains'
import { learnProtocolLabels, useProtocolLabels } from '@/views/accounts/protocols/protocolLabels'
import ConversionMatrix from './ConversionMatrix.vue'
import ProtocolDrawer from './ProtocolDrawer.vue'
import { REVERT_WINDOW_MS, activatable, drawerTab, inactiveCount, matches, needsAttention, openingAccounts, pluginServes, reverts, type DrawerTab } from './protocols'
import { useProviderNames } from './providerNames'

const { t } = useI18n()
const { compact } = useViewport()
const tr = useOptionalT()
const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const { protocolName, platformLabel } = useProtocolLabels()
const names = useProviderNames()
const domainName = useDomainName()

const items = ref<ProtocolInfo[]>([])
const loading = ref(false)
/** A load answered: what the address names can be looked up. */
const loaded = ref(false)
const failed = ref<unknown>(null)
// The search, the filters and the view follow the URL beside the drawer's ?protocol=&tab=.
const { q, platform, domain, attention, view } = toRefs(
  useUrlState(
    { q: '', platform: '' as string | null, domain: '' as string | null, attention: false, view: 'list' as 'list' | 'matrix' },
    { parse: (raw) => ({ view: urlEnum(raw.view, ['list', 'matrix'] as const) }) }
  )
)
const matrix = ref<InstanceType<typeof ConversionMatrix>>()

const nameOf = (p: ProtocolInfo) => protocolName(p.protocol, p.label)
const rows = computed(() =>
  byDomain(
    items.value.filter((p) => matches(p, nameOf(p), q.value, platform.value) && (!domain.value || p.domain === domain.value) && (!attention.value || needsAttention(p))),
    (p) => p.domain
  ).flatMap((g) => g.items)
)
const domainOptions = computed(() => byDomain(items.value, (p) => p.domain).map((g) => ({ value: g.domain, label: domainName(g.domain) })))
const platformOptions = computed(() => [...new Set(items.value.map((p) => p.platform).filter(Boolean))].map((id) => ({ value: id, label: platformLabel(id) })))
const viewOptions = computed(() => [
  { value: 'list', label: t('protocols.views.list') },
  { value: 'matrix', label: t('protocols.views.matrix') }
])
const columns = computed<TableColumn[]>(() => [
  { key: 'protocol', label: t('protocols.columns.protocol'), mobile: 'title' },
  { key: 'owner', label: t('protocols.columns.owner'), mobile: 'meta' },
  { key: 'inbound', label: t('protocols.columns.inbound'), mobile: 'meta', mobileSpan: 2 },
  { key: 'outbound', label: t('protocols.columns.outbound'), mobile: 'meta', mobileSpan: 2 },
  { key: 'accounts', label: t('protocols.columns.accounts'), mobile: 'meta', mobileSpan: 2 }
])
/** What is wrong with a protocol, a line each: the console's wording of a code it knows, else the server's. */
const warningText = (p: ProtocolInfo) => p.warnings.map((w) => tr(`protocols.warnings.${w.code}`, undefined, w.message || w.code)).join('\n')

async function load() {
  loading.value = true
  failed.value = null
  try {
    items.value = (await api.get<{ protocols: ProtocolInfo[] }>('/protocols')).protocols ?? []
    learnProtocolLabels(items.value)
    loaded.value = true
  } catch (e) {
    // The rows of the last load stay.
    failed.value = e
    notifyError(e)
  } finally {
    loading.value = false
  }
}

// ---- the drawer, named by the address
const selected = computed(() => items.value.find((p) => p.protocol === route.query.protocol) ?? null)
const tab = computed(() => drawerTab(route.query.tab))
function show(protocol: string | undefined, to: DrawerTab = 'converters') {
  const rest = Object.fromEntries(Object.entries(route.query).filter(([k]) => k !== 'protocol' && k !== 'tab'))
  void router.replace({ query: protocol ? { ...rest, protocol, tab: to } : rest })
}
// An address naming a protocol the server does not list (it went with its plugin, say): told once, then dropped.
watch(
  [() => route.query.protocol, loaded],
  ([protocol, ready]) => {
    if (!ready || !protocol || selected.value) return
    toast(t('protocols.drawer.notFound'), 'warning')
    show(undefined)
  },
  { immediate: true }
)

// ---- the banner of the automatic reverts of the last days
const SEEN_KEY = 's2a.protocols.revertSeen'
const reverted = ref<ProtocolEvent[]>([])
const seen = ref(Number(localStorage.getItem(SEEN_KEY)) || 0)
/** Shown until dismissed; a later revert shows it again. */
const banner = computed(() => (reverted.value.length && reverted.value[0].id > seen.value ? reverted.value : []))
async function loadReverts() {
  try {
    const since = new Date(Date.now() - REVERT_WINDOW_MS).toISOString()
    reverted.value = reverts((await api.get<{ items: ProtocolEvent[] }>('/protocols/events', { since })).items ?? [])
  } catch {
    // The banner is an extra: the page works without it.
    reverted.value = []
  }
}
function dismiss() {
  seen.value = reverted.value[0]?.id ?? seen.value
  localStorage.setItem(SEEN_KEY, String(seen.value))
}

/** The refresh button; also after a switch (or a refused one: the server's view differs), which changes the list, the matrix and the history. */
const refresh = () => Promise.all([load(), loadReverts(), matrix.value?.reload()])
onMounted(() => Promise.all([load(), loadReverts()]))
</script>

<template>
  <div>
    <SPageHeader :title="t('protocols.title')" :description="t('protocols.description')" :filters-active-count="(platform ? 1 : 0) + (domain ? 1 : 0) + (attention ? 1 : 0)">
      <template #actions>
        <SSegmented v-if="!compact" v-model="view" :options="viewOptions" size="sm" :aria-label="t('protocols.views.label')" data-testid="protocols-view" />
        <SButton :loading="loading" icon="refresh" data-testid="protocols-refresh" @click="refresh">{{ t('common.refresh') }}</SButton>
      </template>
      <template v-if="view === 'list'" #filters>
        <SInput v-model="q" class="w-64" :placeholder="t('protocols.filters.search')" :aria-label="t('protocols.filters.search')" data-testid="protocols-search" />
        <div class="w-48">
          <SSelect v-model="platform" :options="platformOptions" :placeholder="t('protocols.filters.allPlatforms')" :aria-label="t('protocols.filters.platform')" />
        </div>
        <div class="w-40">
          <SSelect v-model="domain" :options="domainOptions" :placeholder="t('protocols.filters.allDomains')" :aria-label="t('protocols.filters.domain')" data-testid="protocols-domain" />
        </div>
        <SCheckbox v-model="attention" :label="t('protocols.filters.attention')" data-testid="protocols-attention" />
      </template>
    </SPageHeader>
    <!-- On a phone the view switch takes a row of its own: among the actions it left the Filters button no room. -->
    <SSegmented v-if="compact" v-model="view" :options="viewOptions" size="sm" class="mb-3" :aria-label="t('protocols.views.label')" data-testid="protocols-view" />

    <SAlert v-if="banner.length" tone="warning" dismissible class="mb-4" data-testid="protocols-reverted" @dismiss="dismiss">
      {{ t('protocols.reverted.banner', { n: banner.length }) }}
      <SLink as="button" class="ml-2" data-testid="protocols-reverted-view" @click="show(banner[0].protocol, 'events')">{{ t('protocols.reverted.view') }}</SLink>
    </SAlert>

    <ConversionMatrix v-if="view === 'matrix'" ref="matrix" />
    <STable v-else :columns="columns" :rows="rows" :loading="loading" :error="failed" row-key="protocol" clickable :row-attrs="(p: ProtocolInfo) => ({ 'data-protocol': p.protocol })" @row-click="show($event.protocol)">
      <template #empty>
        <SEmpty icon="code" :text="t(items.length ? 'protocols.empty.filtered' : 'protocols.empty.none')" />
      </template>
      <template #cell-protocol="{ row }">
        <div class="flex items-center gap-2">
          <ProblemIcon v-if="row.warnings.length" :text="warningText(row)" data-testid="protocol-warnings" />
          <div class="min-w-0">
            <div class="flex flex-wrap items-center gap-2">
              <span class="font-medium">{{ nameOf(row) }}</span>
              <PlatformBadge v-if="row.platform" :id="row.platform" />
              <SBadge size="xs" data-testid="protocol-domain">{{ domainName(row.domain) }}</SBadge>
            </div>
            <div class="font-mono text-xs text-fg-subtle">{{ row.protocol }}</div>
          </div>
        </div>
      </template>
      <template #cell-owner="{ row }">
        <SLink v-if="names.pluginPath(row.owner)" :to="names.pluginPath(row.owner)" @click.stop>{{ names.ownerName(row.owner) }}</SLink>
        <template v-else>{{ row.owner ? names.ownerName(row.owner) : '—' }}</template>
      </template>
      <template #cell-inbound="{ row }">
        <div class="flex flex-col items-start gap-0.5" data-testid="protocol-inbound">
          <span v-if="row.inbound.active" class="flex flex-wrap items-center gap-2">
            {{ names.versioned(row.inbound.active) }}
            <SBadge v-if="row.inbound.active.state === 'replaced'" tone="warning" size="xs">{{ t('protocols.state.replaced') }}</SBadge>
          </span>
          <SBadge v-else tone="danger" size="xs">{{ t(activatable(row) ? 'protocols.state.activatable' : 'protocols.state.none') }}</SBadge>
          <SHint v-if="inactiveCount(row.inbound)" size="xs">{{ t('protocols.inactiveCount', { n: inactiveCount(row.inbound) }) }}</SHint>
          <SHint v-if="pluginServes(row) && row.health.failures_1h > 0" size="xs" tone="warning" data-testid="protocol-health">{{ t('protocols.health.failures', { n: row.health.failures_1h }) }}</SHint>
        </div>
      </template>
      <template #cell-outbound="{ row }">
        <div class="flex flex-col items-start gap-0.5">
          <span v-if="row.outbound.active">{{ names.versioned(row.outbound.active) }}</span>
          <!-- Only an inbound side (openai.images, gemini.embed): requests of it are never sent upstream as it. -->
          <SHint v-else inline size="xs" data-testid="protocol-outbound-none">{{ t('protocols.state.notProvided') }}</SHint>
          <SHint v-if="row.outbound.candidates.length" size="xs">{{ t('protocols.outboundInactive', { n: row.outbound.candidates.length }) }}</SHint>
        </div>
      </template>
      <template #cell-accounts="{ row }">
        <component
          :is="auth.has('account:read') && openingAccounts(row) + row.accounts.stale ? SLink : 'span'"
          as="button"
          class="flex flex-col items-start gap-0.5 text-left"
          :aria-label="t('protocols.accounts.open', { protocol: nameOf(row) })"
          data-testid="protocol-accounts-cell"
          @click.stop="auth.has('account:read') && show(row.protocol, 'accounts')"
        >
          <span v-if="openingAccounts(row)">
            {{ [row.accounts.extra && t('protocols.accounts.extra', { n: row.accounts.extra }), row.accounts.model_rule && t('protocols.accounts.modelRule', { n: row.accounts.model_rule })].filter(Boolean).join(' · ') }}
          </span>
          <span v-else-if="!row.accounts.stale">—</span>
          <SHint v-if="row.accounts.stale" size="xs" tone="warning">{{ t('protocols.accounts.stale', { n: row.accounts.stale }) }}</SHint>
        </component>
      </template>
    </STable>

    <ProtocolDrawer :protocol="selected" :tab="tab" @close="show(undefined)" @update:tab="show(selected?.protocol, $event)" @changed="refresh" />
  </div>
</template>
