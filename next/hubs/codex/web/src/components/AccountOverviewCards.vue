<script setup lang="ts">
import { computed } from 'vue'
import { StatCards, type StatCard } from '@subhub/web-kit'
import { CircleCheck, Connection, DataAnalysis, Warning } from '@element-plus/icons-vue'
import type { OverviewStats } from '@/api/types'
import { t } from '@/kit'

const props = defineProps<{
  stats: OverviewStats | null
  loading?: boolean
}>()

const cards = computed<StatCard[]>(() => {
  const s = props.stats
  const attention = s ? s.rate_limited + s.auth_expired + s.error : undefined
  return [
    { key: 'total', icon: DataAnalysis, tone: 'slate', label: t('overview.totalAccounts'), hint: t('overview.totalAccountsSub'), value: s?.total_accounts },
    { key: 'active', icon: CircleCheck, tone: 'green', label: t('overview.activeAccounts'), hint: t('overview.activeSub'), value: s?.active },
    { key: 'sessions', icon: Connection, tone: 'blue', label: t('overview.onlineSessions'), hint: t('overview.onlineSessionsSub'), value: s?.telemetry_online },
    {
      key: 'attention',
      icon: Warning,
      tone: attention ? 'amber' : 'slate',
      label: t('overview.attentionAccounts'),
      hint: t('overview.attentionSub', {
        rateLimited: s?.rate_limited ?? '—',
        authExpired: s?.auth_expired ?? '—',
        error: s?.error ?? '—'
      }),
      value: attention
    }
  ]
})
</script>

<template>
  <StatCards :cards="cards" :loading="loading" />
</template>
