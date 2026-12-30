<script setup lang="ts">
import { computed } from 'vue'
import { StatCards, type StatCard } from '@subhub/web-kit'
import { CircleCheck, CircleClose, Connection, DataAnalysis, Lock, Timer } from '@element-plus/icons-vue'
import type { OverviewStats } from '@/api/types'
import { t } from '@/kit'

const props = defineProps<{
  stats: OverviewStats | null
  loading?: boolean
}>()

const attention = (count = 0): StatCard['tone'] => (count > 0 ? 'amber' : 'slate')

const cards = computed<StatCard[]>(() => {
  const s = props.stats
  return [
    { key: 'total', icon: DataAnalysis, tone: 'slate', label: t('overview.total'), hint: t('overview.totalHint'), value: s?.total_accounts },
    { key: 'active', icon: CircleCheck, tone: 'green', label: t('status.active'), hint: t('overview.activeHint'), value: s?.active },
    { key: 'active_sessions', icon: Connection, tone: 'blue', label: t('overview.activeSessions'), hint: t('overview.activeSessionsHint'), value: s?.active_sessions },
    { key: 'rate_limited', icon: Timer, tone: attention(s?.rate_limited), label: t('status.rateLimited'), hint: t('overview.rateLimitedHint'), value: s?.rate_limited },
    { key: 'auth_expired', icon: Lock, tone: attention(s?.auth_expired), label: t('status.authExpired'), hint: t('overview.authExpiredHint'), value: s?.auth_expired },
    { key: 'error', icon: CircleClose, tone: attention(s?.error), label: t('status.error'), hint: t('overview.errorHint'), value: s?.error }
  ]
})
</script>

<template>
  <StatCards :cards="cards" :loading="loading" />
</template>
