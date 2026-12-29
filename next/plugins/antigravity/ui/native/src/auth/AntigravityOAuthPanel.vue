<script setup lang="ts">
// Google OAuth in the browser: /auth/google/start, then the callback URL or the bare code to /auth/google/exchange.
import { HubOAuthFlow } from '@subhub/plugin-ui'
import { exchangeGoogleOAuth, hubUi, startGoogleOAuth } from '../host'
import type { AuthPanelEmits, AuthPanelProps } from './authPanel'

defineProps<AuthPanelProps>()
const emit = defineEmits<AuthPanelEmits>()
</script>

<template>
  <HubOAuthFlow
    :ui="hubUi"
    :start="(ticket) => startGoogleOAuth(payload, ticket)"
    :exchange="(session, callback, ticket) => exchangeGoogleOAuth(session, callback, payload, ticket)"
    :proxy-ticket="proxyTicket"
    bare-code
    @authorized="emit('authorized', $event)"
    @busy="emit('busy', $event)"
  />
</template>
