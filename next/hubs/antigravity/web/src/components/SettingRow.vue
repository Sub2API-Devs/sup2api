<script setup lang="ts">
/** One setting: its name and meaning on the left, the control in the slot on the right. */
defineProps<{ label: string; description: string; error?: string }>()
</script>

<template>
  <div class="agh-setting">
    <div class="agh-setting-meta">
      <div class="agh-setting-label">{{ label }}</div>
      <div class="agh-setting-desc">{{ description }}</div>
      <div v-if="error" class="agh-setting-error" role="alert">{{ error }}</div>
    </div>
    <div class="agh-setting-control"><slot /></div>
  </div>
</template>

<style scoped>
.agh-setting {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 24px;
  padding: 12px 0;
  border-bottom: 1px solid var(--cxh-border-soft);
}
.agh-setting:first-child { padding-top: 0; }
.agh-setting:last-child { padding-bottom: 0; border-bottom: none; }
.agh-setting-meta { min-width: 0; }
.agh-setting-label { font-size: 14px; font-weight: 600; color: var(--cxh-text); }
.agh-setting-desc { margin-top: 2px; font-size: 12.5px; line-height: 1.5; color: var(--cxh-muted); }
.agh-setting-error { margin-top: 2px; font-size: 12.5px; color: var(--cxh-danger-text); }
.agh-setting-control { display: flex; justify-content: flex-end; flex: 0 0 380px; min-width: 0; }
@media (max-width: 900px) {
  .agh-setting { flex-direction: column; align-items: stretch; gap: 8px; }
  .agh-setting-control { flex-basis: auto; justify-content: flex-start; }
}
</style>
