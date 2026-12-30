<script setup lang="ts">
import { CircleCheck, CircleClose, Connection, DataAnalysis, Key, Warning } from '@element-plus/icons-vue'
import { StatCards, type StatCard } from '@subhub/web-kit'
import { computed } from 'vue'
import type { OverviewStats } from '@/api/types'
import { t } from '@/kit'

const props = defineProps<{ stats: OverviewStats | null }>()

const cards = computed<StatCard[]>(() => {
  const s = props.stats
  const attention = s ? s.rate_limited + s.auth_expired + s.error : undefined
  return [
    { key: 'total', icon: DataAnalysis, tone: 'slate', label: t('overview.total'), value: s?.total_accounts, hint: t('overview.totalSub') },
    { key: 'active', icon: CircleCheck, tone: 'green', label: t('overview.active'), value: s?.active, hint: t('overview.activeSub') },
    { key: 'sessions', icon: Connection, tone: 'blue', label: t('overview.sessions'), value: s?.active_sessions, hint: t('overview.sessionsSub') },
    {
      key: 'verification',
      icon: Key,
      tone: s?.verification_required ? 'amber' : 'slate',
      label: t('overview.verification'),
      value: s?.verification_required,
      hint: t('overview.verificationSub')
    },
    { key: 'banned', icon: CircleClose, tone: s?.banned ? 'red' : 'slate', label: t('overview.banned'), value: s?.banned, hint: t('overview.bannedSub') },
    {
      key: 'attention',
      icon: Warning,
      tone: attention ? 'amber' : 'slate',
      label: t('overview.attention'),
      value: attention,
      hint: t('overview.attentionSub', {
        rateLimited: s?.rate_limited ?? '—',
        authExpired: s?.auth_expired ?? '—',
        error: s?.error ?? '—'
      })
    }
  ]
})
</script>

<template>
  <StatCards :cards="cards" />
</template>
