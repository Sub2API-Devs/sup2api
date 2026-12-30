<script setup lang="ts">
// The ways to authorize an account: through Grok Hub (browser, device code or web cookie), or the key of an account
// the hub already has. Nothing is stored before the account is saved.
import { computed, ref } from 'vue'
import { SField, SSegmented, SSwitch } from '@sub2api/ui'
import type { ProxyTicketSource } from '@sub2api/host'
import { HubDeviceFlow, HubKeyVerifyPanel, HubOAuthFlow } from '@subhub/plugin-ui'
import GrokSsoFlow from './GrokSsoFlow.vue'
import {
  exchangeOAuth,
  hubUi,
  pollDevice,
  startDevice,
  startOAuth,
  useGrokBuildHost,
  verifyAccountKey,
  type AuthorizedAccount,
  type AuthPayload,
} from './host'
import { GROK_HUB } from './settings'

const props = defineProps<{ type: string; accountId?: number; auth: AuthPayload; proxyTicket?: ProxyTicketSource }>()
const emit = defineEmits<{ (e: 'authorized', account: AuthorizedAccount): void }>()
const { t } = useGrokBuildHost()

const team = ref(false)
const method = ref<'hub' | 'key'>('hub')
const methods = computed(() => [
  { value: 'hub', label: t('auth.methodHub') },
  { value: 'key', label: t('auth.methodKey') },
])
</script>

<template>
  <div class="grok-build-panel" data-testid="grok-build-flow">
    <div>
      <SSegmented v-model="method" size="sm" :options="methods" :aria-label="t('auth.method')" data-testid="grok-build-method" />
    </div>
    <HubKeyVerifyPanel
      v-if="method === 'key'"
      :ui="hubUi"
      :rules="GROK_HUB"
      :verify="verifyAccountKey"
      :account-id="accountId"
      @authorized="emit('authorized', $event)"
    />
    <HubOAuthFlow
      v-else-if="type === 'grok_oauth'"
      :ui="hubUi"
      :start="(ticket) => startOAuth(auth, team, ticket)"
      :exchange="(session, callback, ticket) => exchangeOAuth(auth, session, callback, ticket)"
      :proxy-ticket="proxyTicket"
      @authorized="emit('authorized', $event)"
    >
      <template #options="{ disabled }">
        <SField :hint="t('auth.teamHint')" size="sm">
          <SSwitch v-model="team" :disabled="disabled" :label="t('auth.teamLabel')" data-testid="grok-build-oauth-team" />
        </SField>
      </template>
    </HubOAuthFlow>
    <HubDeviceFlow
      v-else-if="type === 'grok_device'"
      :ui="hubUi"
      :start="(ticket) => startDevice(auth, team, ticket)"
      :poll="(session, ticket) => pollDevice(auth, session, ticket)"
      :proxy-ticket="proxyTicket"
      @authorized="emit('authorized', $event)"
    >
      <template #options="{ disabled }">
        <SField :hint="t('auth.teamHint')" size="sm">
          <SSwitch v-model="team" :disabled="disabled" :label="t('auth.teamLabel')" data-testid="grok-build-device-team" />
        </SField>
      </template>
    </HubDeviceFlow>
    <GrokSsoFlow v-else-if="type === 'grok_sso'" :proxy-ticket="proxyTicket" :auth="auth" @authorized="emit('authorized', $event)" />
  </div>
</template>
