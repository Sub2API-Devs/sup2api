<script setup lang="ts">
import { computed } from 'vue'
import { CircleCheck, Connection, DataAnalysis, Warning } from '@element-plus/icons-vue'
import type { OverviewStats } from '@/api/types'
import { usePreferences } from '@/composables/usePreferences'

const props = defineProps<{
  stats: OverviewStats
  loading?: boolean
}>()

const { t } = usePreferences()

const attentionTotal = computed(
  () => props.stats.rate_limited + props.stats.auth_expired + (props.stats.error || 0)
)
</script>

<template>
  <div class="cxh-overview-grid">
    <div class="cxh-stat-card">
      <div class="cxh-stat-icon is-slate">
        <el-icon :size="20"><DataAnalysis /></el-icon>
      </div>
      <div class="cxh-stat-body">
        <div class="cxh-stat-label">{{ t('overview.totalAccounts') }}</div>
        <div class="cxh-stat-value">{{ loading ? '—' : stats.total_accounts }}</div>
        <div class="cxh-stat-sub">
          {{ t('overview.disabledCount', { count: stats.disabled }) }}
        </div>
      </div>
    </div>

    <div class="cxh-stat-card">
      <div class="cxh-stat-icon is-green">
        <el-icon :size="20"><CircleCheck /></el-icon>
      </div>
      <div class="cxh-stat-body">
        <div class="cxh-stat-label">{{ t('overview.activeAccounts') }}</div>
        <div class="cxh-stat-value is-green-text">{{ loading ? '—' : stats.active }}</div>
        <div class="cxh-stat-sub">{{ t('overview.activeSub') }}</div>
      </div>
    </div>

    <div class="cxh-stat-card">
      <div class="cxh-stat-icon is-blue">
        <el-icon :size="20"><Connection /></el-icon>
      </div>
      <div class="cxh-stat-body">
        <div class="cxh-stat-label">{{ t('overview.onlineSessions') }}</div>
        <div class="cxh-stat-value is-blue-text">{{ loading ? '—' : stats.telemetry_online }}</div>
        <div class="cxh-stat-sub">{{ t('overview.onlineSessionsSub') }}</div>
      </div>
    </div>

    <div class="cxh-stat-card">
      <div class="cxh-stat-icon" :class="attentionTotal > 0 ? 'is-amber' : 'is-slate'">
        <el-icon :size="20"><Warning /></el-icon>
      </div>
      <div class="cxh-stat-body">
        <div class="cxh-stat-label">{{ t('overview.attentionAccounts') }}</div>
        <div class="cxh-stat-value" :class="{ 'is-amber-text': attentionTotal > 0 }">
          {{ loading ? '—' : attentionTotal }}
        </div>
        <div class="cxh-stat-sub">
          {{
            t('overview.attentionSub', {
              rateLimited: stats.rate_limited,
              authExpired: stats.auth_expired,
              error: stats.error || 0
            })
          }}
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-overview-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(200px, 1fr));
  gap: 14px;
  margin-bottom: 16px;
}

@media (max-width: 1100px) {
  .cxh-overview-grid {
    grid-template-columns: repeat(2, minmax(200px, 1fr));
  }
}

.cxh-stat-card {
  background: var(--cxh-surface);
  border: 1px solid var(--cxh-border);
  border-radius: 10px;
  padding: 16px 18px;
  display: flex;
  align-items: flex-start;
  gap: 14px;
}

.cxh-stat-icon {
  width: 40px;
  height: 40px;
  border-radius: 10px;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.cxh-stat-icon.is-slate {
  background: var(--cxh-stat-slate-bg);
  color: var(--cxh-stat-slate-fg);
}

.cxh-stat-icon.is-green {
  background: var(--cxh-stat-green-bg);
  color: var(--cxh-stat-green-fg);
}

.cxh-stat-icon.is-blue {
  background: var(--cxh-stat-blue-bg);
  color: var(--cxh-stat-blue-fg);
}

.cxh-stat-icon.is-amber {
  background: var(--cxh-stat-amber-bg);
  color: var(--cxh-stat-amber-fg);
}

.cxh-stat-body {
  min-width: 0;
}

.cxh-stat-label {
  font-size: 12.5px;
  color: var(--cxh-muted);
  font-weight: 500;
}

.cxh-stat-value {
  margin-top: 4px;
  font-size: 24px;
  font-weight: 700;
  color: var(--cxh-text);
  line-height: 1.15;
}

.is-green-text {
  color: var(--cxh-stat-green-fg);
}

.is-blue-text {
  color: var(--cxh-stat-blue-fg);
}

.is-amber-text {
  color: var(--cxh-stat-amber-fg);
}

.cxh-stat-sub {
  margin-top: 4px;
  font-size: 11.5px;
  color: var(--cxh-muted);
}
</style>
