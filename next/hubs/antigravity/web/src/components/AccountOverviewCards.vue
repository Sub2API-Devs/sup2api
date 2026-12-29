<script setup lang="ts">
import { CircleCheck, CircleClose, Connection, DataAnalysis, Key, Warning } from '@element-plus/icons-vue'
import { computed, type Component } from 'vue'
import type { OverviewStats } from '@/api/types'
import { t } from '@/kit'

const props = defineProps<{ stats: OverviewStats | null }>()

interface Card {
  key: string
  icon: Component
  tone: 'slate' | 'green' | 'blue' | 'amber' | 'red'
  label: string
  value?: number
  sub: string
}

const cards = computed<Card[]>(() => {
  const s = props.stats
  const attention = s ? s.rate_limited + s.auth_expired + s.error : undefined
  return [
    { key: 'total', icon: DataAnalysis, tone: 'slate', label: t('overview.total'), value: s?.total_accounts, sub: t('overview.totalSub') },
    { key: 'active', icon: CircleCheck, tone: 'green', label: t('overview.active'), value: s?.active, sub: t('overview.activeSub') },
    { key: 'sessions', icon: Connection, tone: 'blue', label: t('overview.sessions'), value: s?.active_sessions, sub: t('overview.sessionsSub') },
    {
      key: 'verification',
      icon: Key,
      tone: s?.verification_required ? 'amber' : 'slate',
      label: t('overview.verification'),
      value: s?.verification_required,
      sub: t('overview.verificationSub')
    },
    { key: 'banned', icon: CircleClose, tone: s?.banned ? 'red' : 'slate', label: t('overview.banned'), value: s?.banned, sub: t('overview.bannedSub') },
    {
      key: 'attention',
      icon: Warning,
      tone: attention ? 'amber' : 'slate',
      label: t('overview.attention'),
      value: attention,
      sub: t('overview.attentionSub', {
        rateLimited: s?.rate_limited ?? '—',
        authExpired: s?.auth_expired ?? '—',
        error: s?.error ?? '—'
      })
    }
  ]
})
</script>

<template>
  <div class="agh-overview">
    <div v-for="card in cards" :key="card.key" class="agh-stat" :class="`is-${card.tone}`" :data-testid="`stat-${card.key}`">
      <div class="agh-stat-icon"><el-icon :size="18"><component :is="card.icon" /></el-icon></div>
      <div class="agh-stat-body">
        <div class="agh-stat-label">{{ card.label }}</div>
        <div class="agh-stat-value">{{ card.value ?? '—' }}</div>
        <div class="agh-stat-sub">{{ card.sub }}</div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.agh-overview {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(270px, 1fr));
  gap: 14px;
  margin-bottom: 16px;
}
.agh-stat {
  --stat-bg: var(--cxh-stat-slate-bg);
  --stat-fg: var(--cxh-stat-slate-fg);
  display: flex;
  gap: 12px;
  padding: 14px 16px;
  background: var(--cxh-surface);
  border: 1px solid var(--cxh-border);
  border-radius: 10px;
}
.agh-stat.is-green { --stat-bg: var(--cxh-stat-green-bg); --stat-fg: var(--cxh-stat-green-fg); }
.agh-stat.is-blue { --stat-bg: var(--cxh-stat-blue-bg); --stat-fg: var(--cxh-stat-blue-fg); }
.agh-stat.is-amber { --stat-bg: var(--cxh-stat-amber-bg); --stat-fg: var(--cxh-stat-amber-fg); }
.agh-stat.is-red { --stat-bg: var(--cxh-danger-bg); --stat-fg: var(--cxh-danger-text); }
.agh-stat-icon {
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  width: 36px;
  height: 36px;
  border-radius: 9px;
  background: var(--stat-bg);
  color: var(--stat-fg);
}
.agh-stat-body { min-width: 0; }
.agh-stat-label { font-size: 12.5px; font-weight: 500; color: var(--cxh-muted); }
.agh-stat-value { margin-top: 2px; font-size: 22px; font-weight: 700; line-height: 1.2; color: var(--stat-fg); }
.is-slate .agh-stat-value { color: var(--cxh-text); }
.agh-stat-sub { margin-top: 3px; font-size: 11.5px; color: var(--cxh-muted); }
</style>
