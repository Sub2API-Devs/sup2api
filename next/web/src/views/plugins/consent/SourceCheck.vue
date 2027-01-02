<script setup lang="ts">
// The consent page's source check: the store/channel or manual upload source,
// the publisher and its trust level, the release (store installs), size, the
// package's full sha256 and whether this core satisfies the version's host
// range (CONTRACTS §136).
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SCard, SDescItem, SDescriptions, SHint, SIcon, SLink } from '@sub2api/ui'
import type { MarketSource, MarketVersion } from '@/api/marketTypes'
import type { PluginReview } from '@/api/types'
import { formatBytes } from '@/utils/format'
import { releaseTag } from '../marketUtil'
import TrustBadge from '../parts/TrustBadge.vue'

/** origin: the channel installed from, with its store's name (null for manual uploads). */
const props = defineProps<{ review: PluginReview; origin: MarketSource | null; version?: MarketVersion; manual?: boolean }>()
const { t } = useI18n()
const packageBytes = computed(() => props.version?.size ?? props.review.package_size)
</script>

<template>
  <SCard class="mt-4" data-testid="consent-source-check">
    <template #title>
      <h3 class="flex items-center gap-1.5 text-sm font-semibold">
        <SIcon name="shield" class="h-4 w-4 text-success-600 dark:text-success-400" />{{ t('market.origin.title') }}
      </h3>
    </template>
    <SDescriptions :columns="3" dense stacked>
      <SDescItem :label="t('market.origin.source')">
        <template v-if="manual">{{ t('market.source.upload') }}</template>
        <template v-else-if="origin">{{ t('market.origin.sourceValue', { store: origin.store_name, channel: origin.name, branch: origin.branch }) }}</template>
        <template v-else-if="review.signature_status === 'indexed'">{{ t('market.source.market') }}</template>
        <template v-else>—</template>
      </SDescItem>
      <SDescItem :label="t('market.origin.publisher')">
        <span class="inline-flex flex-wrap items-center gap-1.5">
          <span>{{ review.publisher || '—' }}</span>
          <SHint v-if="manual" inline>{{ t('market.origin.publisherUnverified') }}</SHint>
          <TrustBadge v-else :trust="review.trust" />
        </span>
      </SDescItem>
      <SDescItem v-if="!manual" :label="t('market.origin.release')">
        <SLink v-if="version?.release_url" :href="version.release_url" external>{{ releaseTag(version.release_url) }}</SLink>
        <span v-else>—</span>
      </SDescItem>
      <SDescItem :label="t('market.origin.size')" :value="packageBytes ? formatBytes(packageBytes) : '—'" />
      <SDescItem :label="t('market.origin.hostCompat')">
        <span class="inline-flex items-center gap-1.5">
          <code class="font-mono text-xs">{{ review.host_compat || '—' }}</code>
          <SBadge :tone="review.host_compat_ok ? 'success' : 'danger'" data-testid="consent-host-compat">
            {{ review.host_compat_ok ? t('market.origin.satisfied') : t('market.origin.unsatisfied') }}
          </SBadge>
        </span>
      </SDescItem>
      <SDescItem v-if="review.package_sha256" :label="manual ? t('market.origin.sha256Manual') : t('market.origin.sha256')" :value="review.package_sha256" mono copyable full />
    </SDescriptions>
  </SCard>
</template>
