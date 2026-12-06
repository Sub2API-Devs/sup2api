<script setup lang="ts">
// The ticked extra protocols of an account that serve nothing now (account
// detail, §UB.1.6), which the endpoint list cannot show: those no converter
// serves (the server marks them `stale` in served_protocols) and those the
// model rules keep every model off. The server leaves the latter out of
// served_protocols, so they are worked out here.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SHint } from '@sub2api/ui'
import type { Account, AccountType } from '@/api/types'
import { extraStates, type ExtraStatus } from './protocols/extraProtocols'
import { useProtocolLabels } from './protocols/protocolLabels'

const props = defineProps<{ account: Account; accountType: AccountType }>()
const { t } = useI18n()
const labels = useProtocolLabels()

const states = computed(() => extraStates(props.account, props.accountType))
/** Stale as the server tells it, when it does; else by the type's selectable protocols. */
const stale = computed(() => props.account.served_protocols?.filter(s => s.stale).map(s => s.protocol) ?? of('stale'))
const covered = computed(() => of('covered').filter(id => !stale.value.includes(id)))
const of = (status: ExtraStatus) => states.value.filter(s => s.status === status).map(s => s.protocol)
const names = (ids: string[]) => ids.map(id => labels.protocolName(id)).join(t('common.listSeparator'))
</script>

<template>
  <SHint v-if="stale.length" tone="warning" size="xs" data-testid="extra-protocols-stale">{{ t('accounts.protocols.extraState.staleList', { protocols: names(stale) }) }}</SHint>
  <SHint v-if="covered.length" tone="warning" size="xs" data-testid="extra-protocols-covered">{{ t('accounts.protocols.extraState.coveredList', { protocols: names(covered) }) }}</SHint>
</template>
