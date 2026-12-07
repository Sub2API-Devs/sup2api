<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted } from 'vue'
import { SAlert, SGrid, SSpinner, SStatCard } from '@sub2api/ui'
import StatusLine from './overview/StatusLine.vue'
import AttentionUsers from './overview/AttentionUsers.vue'
import TodayCostCard from './overview/TodayCostCard.vue'
import PerformanceCard from './overview/PerformanceCard.vue'
import CategoriesCard from './overview/CategoriesCard.vue'
import FunnelCard from './overview/FunnelCard.vue'
import TrendCard from './overview/TrendCard.vue'
import HealthCard from './overview/HealthCard.vue'
import QueueCard from './overview/QueueCard.vue'
import CostCard from './overview/CostCard.vue'
import { provideOverviewTick } from './overview/tick'
import { useCatalog } from './catalog'
import { num } from './format'
import { useModHost } from './host'
import { useStatus, watchNew } from './status'
import type { SectionKey } from './nav'

// Overview (new-api content-moderation overview): running state (0.16.0:
// the master switch, the schemes by how they moderate and their similarity
// block), today's KPIs (moderated, suspicious, blocked, similarity matches
// in shadow, watch list; the suspicious count says how many were replayed
// cached hits), the users most in need of attention, AI review, cost, performance,
// categories, funnel, trend, health and queues. GET /status (shared with the
// page header) feeds the page; cards with their own query reload on the
// shared tick. Refreshes every minute while the tab is shown.
const props = defineProps<{ active: boolean }>()
const emit = defineEmits<{
  (e: 'open-watch', userId: number): void
  (e: 'go-tab', tab: SectionKey): void
}>()
const t = useModHost().t
const catalog = useCatalog()
const status = useStatus()
const bump = provideOverviewTick()

async function reload() {
  bump()
  await Promise.all([status.reload(), catalog.refresh()])
}
defineExpose({ reload })
onMounted(status.reload)

const REFRESH_MS = 60_000
const timer = setInterval(() => props.active && document.visibilityState === 'visible' && reload(), REFRESH_MS)
onBeforeUnmount(() => clearInterval(timer))

const kpis = computed(() => {
  const s = status.data.value
  if (!s) return []
  const fresh = watchNew(s.watch)
  const d = s.today
  // the hit kinds of 0.16.0 (exact / similar / auditor), when the plugin counts them
  const kinds = d.exact_hits !== undefined || d.sim_blocked !== undefined
  const blockedSub = kinds
    ? `${t('kpi.blockedSub')} · ${t('kpi.blockedKinds', { exact: num(d.exact_hits ?? 0), similar: num(d.sim_blocked ?? 0) })}`
    : t('kpi.blockedSub')
  return [
    { key: 'audited', icon: 'eyeglass', tone: 'primary' as const, value: num(d.audited), sub: t('kpi.auditedSub') },
    { key: 'suspicious', icon: 'warning', tone: 'warning' as const, value: num(d.suspicious), sub: d.replayed ? `${t('kpi.suspiciousSub')} · ${t('kpi.replayedSub', { n: num(d.replayed) })}` : t('kpi.suspiciousSub') },
    { key: 'blocked', icon: 'x', tone: 'danger' as const, value: num(d.blocked), sub: blockedSub },
    { key: 'simShadow', icon: 'filter', tone: 'accent' as const, value: d.sim_shadow === undefined ? '—' : num(d.sim_shadow), sub: d.sim_shadow === undefined ? t('kpi.simPending') : t('kpi.simShadowSub') },
    { key: 'watching', icon: 'eye', tone: 'info' as const, value: num(s.watch.watching), sub: t('kpi.withNewSub', { n: num(fresh.watching) }) }
  ]
})
const goTab = (tab: SectionKey) => emit('go-tab', tab)
</script>

<template>
  <div>
    <SAlert v-if="status.error.value" tone="danger" class="mod-block">{{ status.error.value }}</SAlert>
    <SSpinner v-if="!status.data.value && status.loading.value" block />
    <template v-if="status.data.value">
      <StatusLine :status="status.data.value" @go-tab="goTab" />
      <SGrid variant="stats" md-template="repeat(auto-fit, minmax(170px, 1fr))">
        <SStatCard v-for="k in kpis" :key="k.key" :label="t(`kpi.${k.key}`)" :value="k.value" :sub="k.sub" :icon="k.icon" :tone="k.tone" />
      </SGrid>
    </template>

    <AttentionUsers class="mod-section" @open-watch="emit('open-watch', $event)" @go-tab="goTab" />
    <TodayCostCard v-if="status.data.value" :costs="status.data.value.costs" class="mod-section" />
    <PerformanceCard class="mod-section" />
    <SGrid template="repeat(auto-fit, minmax(min(360px, 100%), 1fr))" class="mod-section">
      <CategoriesCard />
      <FunnelCard :funnels="status.data.value?.funnels || []" @go-tab="goTab" />
    </SGrid>
    <TrendCard :alert-percent="status.data.value?.error_rate_alert_percent ?? 5" class="mod-section" />
    <template v-if="status.data.value">
      <HealthCard :status="status.data.value" class="mod-section" @go-tab="goTab" />
      <QueueCard :queue="status.data.value.queue" :runtime="status.data.value.runtime" class="mod-section" />
    </template>
    <CostCard class="mod-section" />
  </div>
</template>
