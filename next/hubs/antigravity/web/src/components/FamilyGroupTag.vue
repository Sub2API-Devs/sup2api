<script setup lang="ts">
import { computed } from 'vue'
import type { FamilyGroup } from '@/api/types'
import { t } from '@/kit'
import { formatExactTime, formatIdList } from '@/utils/format'

/** Marks accounts whose weekly quota resets in the same second: most likely one Google One family. */
const props = defineProps<{ group: FamilyGroup }>()

const blocked = computed(() => props.group.severity === 'blocked' || props.group.has_banned_peer)
const peers = computed(() => formatIdList(props.group.peer_ids))
const details = computed(() => {
  const { banned_peer_ids: banned, peer_emails: emails, reset_at: resetAt } = props.group
  return [
    blocked.value ? t('family.blockedText', { banned: formatIdList(banned) }) : t('family.warnText', { peers: peers.value }),
    t('family.peers', { peers: [peers.value, ...emails].join(', ') }),
    resetAt && t('family.resetAt', { time: formatExactTime(resetAt) })
  ]
    .filter(Boolean)
    .join('\n')
})
</script>

<template>
  <el-tooltip :content="details" placement="top" popper-class="cxh-tooltip">
    <el-tag size="small" :type="blocked ? 'danger' : 'warning'" :effect="blocked ? 'dark' : 'light'" tabindex="0" data-testid="family-tag">
      {{ blocked ? t('family.blockedTag') : t('family.warnTag') }} {{ peers }}
    </el-tag>
  </el-tooltip>
</template>
