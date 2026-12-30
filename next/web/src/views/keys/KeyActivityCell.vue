<script setup lang="ts">
// When a key was last used, over when it expires: red once expired, amber
// within 7 days (then in relative time). Both exact times are hover titles.
import { computed } from 'vue'
import { I18nT, useI18n } from 'vue-i18n'
import { SDateTime } from '@sub2api/ui'
import type { ApiKey } from '@/api/types'
import { LEVEL_TEXT } from '@/components/limits/limitFigures'
import { formatDateTime } from '@/utils/format'
import { expiryState } from './keyState'

const props = defineProps<{ apiKey: ApiKey }>()
const { t } = useI18n()
const expiry = computed(() => expiryState(props.apiKey))
const EXPIRY_CLASS = {
  never: 'text-fg-subtle',
  expired: 'text-red-600 dark:text-red-400',
  soon: LEVEL_TEXT.warning,
  later: 'text-fg-muted'
} as const
</script>

<template>
  <div class="whitespace-nowrap text-xs" data-testid="key-activity">
    <SDateTime muted date-only :value="apiKey.last_used_at" :empty="t('common.never')" :title="formatDateTime(apiKey.last_used_at)" class="block" />
    <div :class="EXPIRY_CLASS[expiry]" :data-expiry="expiry">
      <template v-if="expiry === 'never'">{{ t('apikeys.noExpiry') }}</template>
      <I18nT v-else :keypath="expiry === 'expired' ? 'apikeys.expiredAt' : 'apikeys.expiresOn'" scope="global">
        <template #time>
          <SDateTime :mode="expiry === 'soon' ? 'relative' : 'absolute'" date-only :value="apiKey.expires_at" :title="formatDateTime(apiKey.expires_at)" />
        </template>
      </I18nT>
    </div>
  </div>
</template>
