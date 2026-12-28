<script setup lang="ts">
import { computed } from 'vue'
import { CircleCheck, Connection, DataAnalysis, Warning } from '@element-plus/icons-vue'
import type { OverviewStats } from '@/api/types'

const props = defineProps<{
  stats: OverviewStats
  loading?: boolean
}>()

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
        <div class="cxh-stat-label">总账号数</div>
        <div class="cxh-stat-value">{{ loading ? '—' : stats.total_accounts }}</div>
        <div class="cxh-stat-sub">
          已禁用 {{ stats.disabled }} 个
        </div>
      </div>
    </div>

    <div class="cxh-stat-card">
      <div class="cxh-stat-icon is-green">
        <el-icon :size="20"><CircleCheck /></el-icon>
      </div>
      <div class="cxh-stat-body">
        <div class="cxh-stat-label">正常活跃 (Active)</div>
        <div class="cxh-stat-value is-green-text">{{ loading ? '—' : stats.active }}</div>
        <div class="cxh-stat-sub">可正常承接 Responses / WS 请求</div>
      </div>
    </div>

    <div class="cxh-stat-card">
      <div class="cxh-stat-icon is-blue">
        <el-icon :size="20"><Connection /></el-icon>
      </div>
      <div class="cxh-stat-body">
        <div class="cxh-stat-label">遥测驻留在线</div>
        <div class="cxh-stat-value is-blue-text">{{ loading ? '—' : stats.telemetry_online }}</div>
        <div class="cxh-stat-sub">0.180.0 单客户端会话与遥测活跃</div>
      </div>
    </div>

    <div class="cxh-stat-card">
      <div class="cxh-stat-icon" :class="attentionTotal > 0 ? 'is-amber' : 'is-slate'">
        <el-icon :size="20"><Warning /></el-icon>
      </div>
      <div class="cxh-stat-body">
        <div class="cxh-stat-label">限流或异常</div>
        <div class="cxh-stat-value" :class="{ 'is-amber-text': attentionTotal > 0 }">
          {{ loading ? '—' : attentionTotal }}
        </div>
        <div class="cxh-stat-sub">
          限流 {{ stats.rate_limited }} · 凭证失效 {{ stats.auth_expired }} · 异常 {{ stats.error || 0 }}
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
  background: #f1f5f9;
  color: #475569;
}

.cxh-stat-icon.is-green {
  background: #dcfce7;
  color: #16a34a;
}

.cxh-stat-icon.is-blue {
  background: #dbeafe;
  color: #2563eb;
}

.cxh-stat-icon.is-amber {
  background: #fef3c7;
  color: #d97706;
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
  color: #15803d;
}

.is-blue-text {
  color: #1d4ed8;
}

.is-amber-text {
  color: #b45309;
}

.cxh-stat-sub {
  margin-top: 4px;
  font-size: 11.5px;
  color: #94a3b8;
}
</style>
