<script setup lang="ts">
import { ProxyTestBox } from '@subhub/web-kit'
import { testProxy } from '@/api/hub'

/** A proxy address with a test of it through agy before anything is saved. Empty, the saved proxy of the account is tested. */
defineProps<{
  placeholder: string
  accountId?: number
  hasSavedProxy?: boolean
  /** The dialog is about to remove the proxy: there is nothing to enter or test. */
  clearProxy?: boolean
}>()
const proxy = defineModel<string>({ required: true })
</script>

<template>
  <div class="agh-proxy">
    <el-input
      v-model="proxy"
      :placeholder="placeholder"
      :disabled="clearProxy"
      class="cxh-mono"
      clearable
      autocomplete="off"
      data-testid="input-proxy"
    />
    <ProxyTestBox
      :proxy-url="clearProxy ? '' : proxy"
      :account-id="accountId"
      :has-saved-proxy="hasSavedProxy"
      :clear-proxy="clearProxy"
      :test-fn="testProxy"
    />
  </div>
</template>

<style scoped>
.agh-proxy { width: 100%; }
</style>
