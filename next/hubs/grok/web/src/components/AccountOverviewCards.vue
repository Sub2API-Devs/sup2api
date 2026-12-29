<script setup lang="ts">
import { computed } from 'vue'
import { CircleCheck, CircleClose, Connection, DataAnalysis, Lock, Timer } from '@element-plus/icons-vue'
import type { OverviewStats } from '@/api/types'
import { t } from '@/kit'

const props = defineProps<{
  stats: OverviewStats
  loading?: boolean
}>()

const attention = (count: number): string => (count > 0 ? 'amber' : 'slate')

const cards = computed(() => [
  { key: 'total', icon: DataAnalysis, tone: 'slate', label: t('overview.total'), hint: t('overview.totalHint'), value: props.stats.total_accounts },
  { key: 'active', icon: CircleCheck, tone: 'green', label: t('status.active'), hint: t('overview.activeHint'), value: props.stats.active },
  { key: 'active_sessions', icon: Connection, tone: 'blue', label: t('overview.activeSessions'), hint: t('overview.activeSessionsHint'), value: props.stats.active_sessions },
  { key: 'rate_limited', icon: Timer, tone: attention(props.stats.rate_limited), label: t('status.rateLimited'), hint: t('overview.rateLimitedHint'), value: props.stats.rate_limited },
  { key: 'auth_expired', icon: Lock, tone: attention(props.stats.auth_expired), label: t('status.authExpired'), hint: t('overview.authExpiredHint'), value: props.stats.auth_expired },
  { key: 'error', icon: CircleClose, tone: attention(props.stats.error), label: t('status.error'), hint: t('overview.errorHint'), value: props.stats.error }
])
</script>

<template>
  <div class="cxh-overview-grid">
    <div v-for="card in cards" :key="card.key" class="cxh-stat-card" :class="`is-${card.tone}`" :data-testid="`stat-${card.key}`">
      <div class="cxh-stat-icon">
        <el-icon :size="18"><component :is="card.icon" /></el-icon>
      </div>
      <div class="cxh-stat-body">
        <div class="cxh-stat-label">{{ card.label }}</div>
        <div class="cxh-stat-value">{{ loading ? '—' : card.value }}</div>
        <div class="cxh-stat-sub">{{ card.hint }}</div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-overview-grid { display: grid; grid-template-columns: repeat(6, minmax(0, 1fr)); gap: 12px; margin-bottom: 16px; }
@media (max-width: 1500px) { .cxh-overview-grid { grid-template-columns: repeat(3, minmax(0, 1fr)); } }
@media (max-width: 760px) { .cxh-overview-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
.cxh-stat-card {
  --stat-bg: var(--cxh-stat-slate-bg);
  --stat-fg: var(--cxh-stat-slate-fg);
  background: var(--cxh-surface);
  border: 1px solid var(--cxh-border);
  border-radius: 10px;
  padding: 14px 16px;
  display: flex;
  align-items: flex-start;
  gap: 12px;
}
.cxh-stat-card.is-green { --stat-bg: var(--cxh-stat-green-bg); --stat-fg: var(--cxh-stat-green-fg); }
.cxh-stat-card.is-blue { --stat-bg: var(--cxh-stat-blue-bg); --stat-fg: var(--cxh-stat-blue-fg); }
.cxh-stat-card.is-amber { --stat-bg: var(--cxh-stat-amber-bg); --stat-fg: var(--cxh-stat-amber-fg); }
.cxh-stat-icon {
  width: 36px;
  height: 36px;
  border-radius: 9px;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  background: var(--stat-bg);
  color: var(--stat-fg);
}
.cxh-stat-body { min-width: 0; }
.cxh-stat-label { font-size: 12.5px; color: var(--cxh-muted); font-weight: 500; }
.cxh-stat-value { margin-top: 3px; font-size: 22px; font-weight: 700; line-height: 1.15; color: var(--stat-fg); }
.cxh-stat-sub { margin-top: 3px; font-size: 11.5px; color: var(--cxh-muted); }
</style>
