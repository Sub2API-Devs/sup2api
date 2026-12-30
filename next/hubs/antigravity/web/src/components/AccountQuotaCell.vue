<script setup lang="ts">
import { computed } from 'vue'
import { QuotaBar, formatDateTime } from '@subhub/web-kit'
import type { AccountQuota } from '@/api/types'
import { t } from '@/kit'

const props = defineProps<{ quota: AccountQuota; refreshing?: boolean; readonly?: boolean }>()
const emit = defineEmits<{ (e: 'refresh'): void }>()

const INLINE_MODELS = 2

/** The models closest to running out come first. */
const models = computed(() => [...props.quota.models].sort((a, b) => (b.used_percent ?? -1) - (a.used_percent ?? -1)))
const isEmpty = computed(() => !props.quota.windows.length && !models.value.length)
</script>

<template>
  <div class="agh-quota">
    <span v-if="isEmpty" class="cxh-muted-text">{{ t('quota.empty') }}</span>
    <QuotaBar v-for="win in quota.windows" :key="win.key" mode="remaining" :label="win.key" :used="win.used_percent" :resets-at="win.resets_at" />
    <QuotaBar
      v-for="item in models.slice(0, INLINE_MODELS)"
      :key="item.model"
      mode="remaining"
      :label="item.model"
      :used="item.used_percent"
      :resets-at="item.resets_at"
    />
    <div class="agh-quota-foot">
      <el-popover v-if="models.length > INLINE_MODELS" trigger="click" :width="420" placement="bottom">
        <template #reference>
          <el-button size="small" link type="info">{{ t('quota.models', { count: models.length }) }}</el-button>
        </template>
        <div class="agh-quota-all">
          <QuotaBar
            v-for="item in models"
            :key="item.model"
            mode="remaining"
            :label="item.model"
            :used="item.used_percent"
            :resets-at="item.resets_at"
          />
        </div>
      </el-popover>
      <el-button
        size="small"
        link
        type="primary"
        :loading="refreshing"
        :disabled="readonly"
        :title="quota.fetched_at ? t('quota.fetchedAt', { time: formatDateTime(quota.fetched_at) }) : undefined"
        data-testid="btn-refresh-usage"
        @click="emit('refresh')"
      >
        {{ t('quota.refreshBtn') }}
      </el-button>
    </div>
  </div>
</template>

<style scoped>
.agh-quota { display: flex; flex-direction: column; gap: 3px; }
.agh-quota-foot { display: flex; align-items: center; gap: 10px; }
.agh-quota-foot .el-button + .el-button { margin-left: 0; }
.agh-quota-all { display: flex; flex-direction: column; gap: 6px; max-height: 320px; overflow-y: auto; }
</style>
