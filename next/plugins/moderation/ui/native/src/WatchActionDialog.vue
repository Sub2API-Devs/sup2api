<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { isApiError } from '@sub2api/host'
import { SField, SFormModal, SHint, STextarea } from '@sub2api/ui'
import { createWatch, deleteWatch, errorMessage, useModHost } from './host'
import type { Watch } from './types'
import type { WatchAction } from './watchLevels'

// Confirms a watch list action of one user (new-api WatchActionModal): add
// or remove. Says what changes, takes a reason
// for the history, then calls the API. v-model:action holds the action being
// confirmed (null = closed); emits the new entry (null = removed). Shared by
// the inline actions of the user drawer and the watch list's row actions.
const props = defineProps<{ userId: number | null; action: WatchAction | null }>()
const emit = defineEmits<{ (e: 'update:action', a: WatchAction | null): void; (e: 'changed', w: Watch | null): void }>()
const host = useModHost()
const t = host.t

const reason = ref('')
const busy = ref(false)
watch(
  () => props.action,
  () => (reason.value = '')
)

const title = computed(() => {
  const a = props.action
  if (!a) return ''
  const id = props.userId
  return t(`watchActions.title.${a.kind}`, { id })
})
const description = computed(() => (props.action ? t(`watchActions.desc.${props.action.kind === 'add' ? 'observe' : 'release'}`) : ''))

/** The user_id/staff field error, else the message. */
function failText(e: unknown): string {
  return (isApiError(e) && e.fields.user_id) || errorMessage(e, t('actionFailed'))
}

async function confirm() {
  const a = props.action
  const id = props.userId
  if (!a || !id) return
  const why = reason.value.trim() ? { reason: reason.value.trim() } : {}
  busy.value = true
  try {
    let w: Watch | null = null
    if (a.kind === 'release') await deleteWatch(id, why)
    else w = await createWatch({ user_id: id, ...why })
    emit('update:action', null)
    emit('changed', w)
    host.toast(a.kind === 'release' ? t('watch.removed', { id }) : t('watch.saved'), 'success')
  } catch (e) {
    host.toast(failText(e), 'error')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <SFormModal
    :open="!!action"
    :title="title"
    width="md"
    :loading="busy"
    :enter-submit="false"
    :submit-text="t('watchActions.confirm')"
    :submit-variant="'primary'"
    @update:open="!$event && emit('update:action', null)"
    @submit="confirm"
  >
    <div class="mod-form">
      <SHint>{{ description }}</SHint>
      <SField :label="t('watchEdit.reason')" :hint="t('watchEdit.reasonHint')">
        <STextarea v-model="reason" :rows="2" :maxlength="500" />
      </SField>
    </div>
  </SFormModal>
</template>
