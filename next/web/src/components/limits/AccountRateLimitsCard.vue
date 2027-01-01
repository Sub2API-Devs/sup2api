<script setup lang="ts">
// The caller's own account caps over all of its API keys, read-only: an
// administrator sets them. The pills show the live use once it or a cap is known.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SCard } from '@sub2api/ui'
import { useAuthStore } from '@/stores/auth'
import { formatNumber } from '@/utils/format'
import LimitPills from './LimitPills.vue'
import { FIGURE_COLOR, rateFigures, rateLimited } from './limitFigures'

const { t } = useI18n()
const auth = useAuthStore()
const figures = computed(() => rateFigures(auth.me ?? {}))
const showPills = computed(() => !!auth.me?.live || rateLimited(auth.me))
</script>

<template>
  <SCard :title="t('me.rateLimits.title')" :subtitle="t('me.rateLimits.hint')">
    <template v-if="showPills" #actions><LimitPills :figures="figures" /></template>
    <dl class="grid gap-3 sm:grid-cols-3">
      <div v-for="f in figures" :key="f.key" class="rounded-xl bg-surface-2 px-3 py-2.5" :data-account-limit="f.key">
        <dt class="text-xs" :class="FIGURE_COLOR[f.key].fg">{{ t(`me.rateLimits.${f.key}`) }}</dt>
        <dd class="mt-0.5 text-sm font-semibold tabular-nums text-fg">{{ f.limit > 0 ? formatNumber(f.limit) : t('common.unlimited') }}</dd>
      </div>
    </dl>
  </SCard>
</template>
