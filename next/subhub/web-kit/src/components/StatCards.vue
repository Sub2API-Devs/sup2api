<script lang="ts">
import type { Component } from 'vue'

export interface StatCard {
  key: string
  icon: Component
  tone: 'slate' | 'green' | 'blue' | 'amber' | 'red'
  label: string
  /** Not known yet when left out. */
  value?: number
  hint: string
}
</script>

<script setup lang="ts">
import { computed } from 'vue'

/** The counters above the accounts list. */
const props = defineProps<{ cards: StatCard[]; loading?: boolean }>()

const columns = computed(() => ({ '--columns': props.cards.length, '--half': Math.ceil(props.cards.length / 2) }))
</script>

<template>
  <div class="cxh-stats" :class="{ 'is-many': cards.length > 4 }" :style="columns">
    <div v-for="card in cards" :key="card.key" class="cxh-stat-card" :class="`is-${card.tone}`" :data-testid="`stat-${card.key}`">
      <div class="cxh-stat-icon">
        <el-icon :size="18"><component :is="card.icon" /></el-icon>
      </div>
      <div class="cxh-stat-body">
        <div class="cxh-stat-label">{{ card.label }}</div>
        <div class="cxh-stat-value">{{ loading ? '—' : (card.value ?? '—') }}</div>
        <div class="cxh-stat-sub">{{ card.hint }}</div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-stats { display: grid; grid-template-columns: repeat(var(--columns), minmax(0, 1fr)); gap: 12px; margin-bottom: 16px; }
@media (max-width: 1500px) { .cxh-stats.is-many { grid-template-columns: repeat(var(--half), minmax(0, 1fr)); } }
@media (max-width: 1100px) { .cxh-stats { grid-template-columns: repeat(var(--half), minmax(0, 1fr)); } }
@media (max-width: 760px) { .cxh-stats, .cxh-stats.is-many { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
.cxh-stat-card {
  --stat-bg: var(--cxh-stat-slate-bg);
  --stat-fg: var(--cxh-stat-slate-fg);
  --stat-value: var(--stat-fg);
  display: flex;
  align-items: flex-start;
  gap: 12px;
  padding: 14px 16px;
  background: var(--cxh-surface);
  border: 1px solid var(--cxh-border);
  border-radius: 10px;
}
.cxh-stat-card.is-slate { --stat-value: var(--cxh-text); }
.cxh-stat-card.is-green { --stat-bg: var(--cxh-stat-green-bg); --stat-fg: var(--cxh-stat-green-fg); }
.cxh-stat-card.is-blue { --stat-bg: var(--cxh-stat-blue-bg); --stat-fg: var(--cxh-stat-blue-fg); }
.cxh-stat-card.is-amber { --stat-bg: var(--cxh-stat-amber-bg); --stat-fg: var(--cxh-stat-amber-fg); }
.cxh-stat-card.is-red { --stat-bg: var(--cxh-danger-bg); --stat-fg: var(--cxh-danger-text); }
.cxh-stat-icon {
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
.cxh-stat-body { min-width: 0; }
.cxh-stat-label { font-size: 12.5px; font-weight: 500; color: var(--cxh-muted); }
.cxh-stat-value { margin-top: 3px; font-size: 22px; font-weight: 700; line-height: 1.15; color: var(--stat-value); }
.cxh-stat-sub { margin-top: 3px; font-size: 11.5px; color: var(--cxh-muted); }
</style>
