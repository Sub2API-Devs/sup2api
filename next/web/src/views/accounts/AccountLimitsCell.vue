<script setup lang="ts">
// Concurrency, RPM, TPM and sessions of an account in one list cell (like the
// RPM / TPM / SPM column of new-api's channel table), drawn by LimitPills;
// sessions counted over a window other than 1 minute add it in small type
// ("3/20·5m"). The totals are the account's own; hovering
// (or focusing) the cell shows them by client model, live (CONTRACTS §68.7),
// then the caps by model list when there are any (§68, §71).
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { STooltip } from '@sub2api/ui'
import type { Account } from '@/api/types'
import LimitPills from '@/components/limits/LimitPills.vue'
import type { LimitFigure } from '@/components/limits/limitFigures'
import { hasLimits, limitRows } from './accountLimits'
import { formatWindow, SPM_WINDOW_DEFAULT } from './spmWindow'
import AccountLimitsTable from './AccountLimitsTable.vue'
import AccountModelRates from './AccountModelRates.vue'

const props = defineProps<{ account: Account }>()
const { t } = useI18n()
const rows = computed(() => limitRows(props.account))
const total = computed(() => rows.value[0].figures)
const lists = computed(() => rows.value.length - 1)

const windowText = (f: LimitFigure) => (f.window && f.window !== SPM_WINDOW_DEFAULT ? `·${formatWindow(t, f.window)}` : '')
</script>

<template>
  <STooltip variant="card" placement="bottom" :delay="150" max-width="36rem">
    <span class="inline-flex items-center gap-1 whitespace-nowrap rounded focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500/40" tabindex="0" data-testid="account-limits">
      <LimitPills :figures="total">
        <template #after="{ figure }"><span v-if="windowText(figure)" class="text-[9px] opacity-75" data-testid="account-limit-window">{{ windowText(figure) }}</span></template>
      </LimitPills>
      <span v-if="account.waiting" class="text-xxs text-warning-600" data-testid="account-limit-waiting">{{ t('accounts.limitsUi.waiting', { n: account.waiting }) }}</span>
      <span v-if="lists" class="text-xxs text-fg-subtle" data-testid="account-limit-lists">{{ t('accounts.limitsUi.lists', { n: lists }) }}</span>
    </span>
    <template #content>
      <div class="mb-2 font-semibold">{{ t('accounts.limitsUi.title') }}</div>
      <AccountModelRates :account-id="account.id" />
      <template v-if="hasLimits(account)">
        <div class="mb-1 mt-3 font-semibold">{{ t('accounts.limitsUi.capsTitle') }}</div>
        <AccountLimitsTable :account="account" />
      </template>
      <p v-else class="mt-2 text-xxs leading-4 text-fg-muted">{{ t('accounts.limitsUi.windowHint') }}</p>
    </template>
  </STooltip>
</template>
