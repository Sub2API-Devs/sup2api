<script setup lang="ts">
// Proxy and egress rules, quota reserve and family group protection of the hub.
import { SInput, SSettingRow, SSettingsGroup, SSwitch, STagInput, type PluginSettingsForm } from '@sub2api/ui'
import { useAntigravityHost } from '../host'
import type { AntigravitySettingsValue } from '../settings'

defineProps<{ settings: PluginSettingsForm<AntigravitySettingsValue>; canEdit: boolean }>()
const { t } = useAntigravityHost()
</script>

<template>
  <SSettingsGroup :title="t('settings.protectionGroup')" :description="t('settings.protectionGroupHint')">
    <SSettingRow prop="require_proxy" :label="t('settings.requireProxy')" :description="t('settings.requireProxyHint')">
      <SSwitch v-bind="settings.bind('require_proxy')" data-testid="antigravity-settings-require-proxy" />
    </SSettingRow>

    <SSettingRow prop="verify_egress_on_login" :label="t('settings.verifyEgressOnLogin')" :description="t('settings.verifyEgressOnLoginHint')">
      <SSwitch v-bind="settings.bind('verify_egress_on_login')" data-testid="antigravity-settings-verify-egress-on-login" />
    </SSettingRow>

    <SSettingRow prop="block_datacenter_asn" :label="t('settings.blockDatacenterAsn')" :description="t('settings.blockDatacenterAsnHint')">
      <SSwitch v-bind="settings.bind('block_datacenter_asn')" data-testid="antigravity-settings-block-datacenter-asn" />
    </SSettingRow>

    <SSettingRow prop="block_same_subnet24" :label="t('settings.blockSameSubnet24')" :description="t('settings.blockSameSubnet24Hint')">
      <SSwitch v-bind="settings.bind('block_same_subnet24')" data-testid="antigravity-settings-block-same-subnet24" />
    </SSettingRow>

    <SSettingRow prop="block_tainted_ip" :label="t('settings.blockTaintedIp')" :description="t('settings.blockTaintedIpHint')">
      <SSwitch v-bind="settings.bind('block_tainted_ip')" data-testid="antigravity-settings-block-tainted-ip" />
    </SSettingRow>

    <SSettingRow prop="block_shared_egress" :label="t('settings.blockSharedEgress')" :description="t('settings.blockSharedEgressHint')">
      <SSwitch v-bind="settings.bind('block_shared_egress')" data-testid="antigravity-settings-block-shared-egress" />
    </SSettingRow>

    <SSettingRow stacked prop="high_risk_proxy_hosts" :label="t('settings.highRiskProxyHosts')" :description="t('settings.highRiskProxyHostsHint')">
      <STagInput
        v-bind="settings.bind('high_risk_proxy_hosts')"
        :disabled="!canEdit"
        :placeholder="t('settings.highRiskProxyHostsPlaceholder')"
        data-testid="antigravity-settings-high-risk-proxy-hosts"
      />
    </SSettingRow>

    <SSettingRow prop="egress_check_url" :label="t('settings.egressCheckUrl')" :description="t('settings.egressCheckUrlHint')">
      <SInput
        v-bind="settings.bind('egress_check_url')"
        mono
        placeholder="https://ipinfo.io/json"
        data-testid="antigravity-settings-egress-check-url"
      />
    </SSettingRow>

    <SSettingRow prop="quota_gate_enabled" :label="t('settings.quotaGateEnabled')" :description="t('settings.quotaGateEnabledHint')">
      <SSwitch v-bind="settings.bind('quota_gate_enabled')" data-testid="antigravity-settings-quota-gate-enabled" />
    </SSettingRow>

    <SSettingRow prop="min_remaining_fraction" :label="t('settings.minRemainingFraction')" :description="t('settings.minRemainingFractionHint')">
      <SInput
        v-bind="settings.bindNumber('min_remaining_fraction')"
        type="number"
        :min="0"
        :max="1"
        :step="0.05"
        placeholder="0"
        data-testid="antigravity-settings-min-remaining-fraction"
      />
    </SSettingRow>

    <SSettingRow prop="block_banned_family_group" :label="t('settings.blockBannedFamilyGroup')" :description="t('settings.blockBannedFamilyGroupHint')">
      <SSwitch v-bind="settings.bind('block_banned_family_group')" data-testid="antigravity-settings-block-banned-family-group" />
    </SSettingRow>
  </SSettingsGroup>
</template>
