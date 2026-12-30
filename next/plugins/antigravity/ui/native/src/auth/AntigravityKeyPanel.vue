<script setup lang="ts">
// Binding of an account the hub already has, by its agh_ak_... key: /auth/key/verify.
import { HubKeyVerifyPanel } from '@subhub/plugin-ui'
import { hubUi, verifyAccountKey } from '../host'
import { ANTIGRAVITY_HUB } from '../settings'
import type { AuthPanelEmits, AuthPanelProps } from './authPanel'

const props = defineProps<AuthPanelProps>()
const emit = defineEmits<AuthPanelEmits>()

const verify = (key: string) => {
  const id = props.payload.account_id
  return verifyAccountKey({ account_api_key: key, ...(id ? { account_id: id } : {}) })
}
</script>

<template>
  <HubKeyVerifyPanel
    :ui="hubUi"
    :rules="ANTIGRAVITY_HUB"
    :verify="verify"
    :account-id="payload.account_id"
    @authorized="emit('authorized', $event)"
    @busy="emit('busy', $event)"
  />
</template>
