<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { normalizeModels, useProbeRun } from '@subhub/web-kit'
import { t } from '@/kit'
import { testAccountLiveness } from '@/api/hub'
import type { GptAccount, NativeTestTransport, TestAccountResult } from '@/api/types'
import { formatAccountLabel } from '@/utils/format'
import {
  DEFAULT_TEST_MODEL,
  DEFAULT_TEST_PROMPT,
  OFFICIAL_CODEX_MODELS,
  activeAccountIds,
  getModelPresetGroups,
  getNativeTransportOptions,
  matchesModelPreset
} from '@/utils/models'
import ModelTestResults from './ModelTestResults.vue'
import ModelTestTarget from './ModelTestTarget.vue'

const ACCOUNT_CONCURRENCY = 3

const props = withDefaults(
  defineProps<{
    visible: boolean
    /** The account to test; null tests several of `accounts`. */
    account: GptAccount | null
    accounts?: GptAccount[]
  }>(),
  { accounts: () => [] }
)

const emit = defineEmits<{
  (e: 'update:visible', val: boolean): void
  (e: 'completed'): void
}>()

const selectedAccountIds = ref<number[]>([])
const selectedModels = ref<string[]>([])
const transport = ref<NativeTestTransport>('auto')
const prompt = ref('')

const { probes, running, stopping, start, stop, reset } = useProbeRun<GptAccount, TestAccountResult>({
  concurrency: ACCOUNT_CONCURRENCY,
  onCompleted: () => emit('completed')
})

const modelPresetGroups = computed(() => getModelPresetGroups())
const nativeTransportOptions = computed(() => getNativeTransportOptions())
const modelOptions = computed(() => normalizeModels([...OFFICIAL_CODEX_MODELS, ...selectedModels.value]))

const dialogTitle = computed(() =>
  props.account
    ? t('modelTest.singleTitle', { id: props.account.id, name: formatAccountLabel(props.account) })
    : t('modelTest.batchTitle')
)

watch(
  () => [props.visible, props.account?.id] as const,
  ([visible]) => {
    reset()
    if (!visible) return
    selectedAccountIds.value = activeAccountIds(props.accounts)
    selectedModels.value = [DEFAULT_TEST_MODEL]
    transport.value = 'auto'
    prompt.value = DEFAULT_TEST_PROMPT
  },
  { immediate: true }
)

async function handleStart() {
  const targets = props.account
    ? [props.account]
    : props.accounts.filter((acc) => selectedAccountIds.value.includes(acc.id))
  const models = normalizeModels(selectedModels.value)
  if (targets.length === 0 || models.length === 0) {
    ElMessage.warning(targets.length === 0 ? t('modelTest.selectAccountWarn') : t('modelTest.selectModelWarn'))
    return
  }
  const text = prompt.value.trim()
  const options = { transport: transport.value, ...(text && { prompt: text }) }
  await start(targets, models, ({ id }, model) => testAccountLiveness(id, { ...options, model }, true))
}
</script>


<template>
  <el-dialog
    :model-value="visible"
    :title="dialogTitle"
    width="min(1080px, 94vw)"
    destroy-on-close
    :close-on-click-modal="false"
    @update:model-value="(v: boolean) => emit('update:visible', v)"
  >
    <ModelTestTarget
      v-model:selected-ids="selectedAccountIds"
      :account="account"
      :accounts="accounts"
      :concurrency="ACCOUNT_CONCURRENCY"
      :disabled="running"
    />

    <el-form label-position="top" class="cxh-test-config-form">
      <el-form-item :label="t('modelTest.modelsFormLabel')">
        <el-select
          v-model="selectedModels"
          multiple
          filterable
          allow-create
          default-first-option
          collapse-tags-tooltip
          :disabled="running"
          :placeholder="t('modelTest.modelsPlaceholder')"
          style="width: 100%"
          data-testid="model-select"
        >
          <el-option v-for="m in modelOptions" :key="m" :label="m" :value="m" />
        </el-select>

        <div class="cxh-preset-row">
          <span class="cxh-preset-label">{{ t('modelTest.quickPresetLabel') }}</span>
          <el-button
            v-for="group in modelPresetGroups"
            :key="group.key"
            size="small"
            :type="matchesModelPreset(selectedModels, group.models) ? 'primary' : ''"
            :plain="matchesModelPreset(selectedModels, group.models)"
            :disabled="running"
            :data-testid="`preset-${group.key}`"
            @click="selectedModels = [...group.models]"
          >
            {{ group.label }}
          </el-button>
        </div>
      </el-form-item>

      <div class="cxh-config-grid">
        <el-form-item :label="t('modelTest.transportLabel')">
          <el-radio-group
            v-model="transport"
            size="small"
            :disabled="running"
            data-testid="transport-group"
          >
            <el-radio-button
              v-for="opt in nativeTransportOptions"
              :key="opt.value"
              :value="opt.value"
            >
              {{ opt.label }}
            </el-radio-button>
          </el-radio-group>
          <div class="cxh-transport-note">
            {{ t('modelTest.transportNote') }}
          </div>
        </el-form-item>

        <el-form-item :label="t('modelTest.promptLabel')">
          <el-input
            v-model="prompt"
            :disabled="running"
            clearable
            :placeholder="t('modelTest.promptPlaceholder')"
            data-testid="prompt-input"
          />
        </el-form-item>
      </div>
    </el-form>

    <ModelTestResults v-if="probes.length > 0" :probes="probes" />

    <template #footer>
      <div class="cxh-dialog-footer">
        <el-button @click="emit('update:visible', false)">{{ t('common.close') }}</el-button>
        <el-button
          v-if="running"
          type="danger"
          plain
          :disabled="stopping"
          data-testid="btn-stop-test"
          @click="stop"
        >
          {{ stopping ? t('modelTest.stoppingBtn') : t('modelTest.stopBtn') }}
        </el-button>
        <el-button
          type="primary"
          :loading="running"
          :disabled="running"
          data-testid="btn-start-test"
          @click="handleStart"
        >
          {{ running ? t('modelTest.runningBtn') : t('modelTest.startBtn') }}
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.cxh-test-config-form :deep(.el-form-item) {
  margin-bottom: 12px;
}

.cxh-preset-row {
  margin-top: 8px;
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.cxh-preset-label {
  font-size: 12px;
  color: var(--cxh-muted);
}

.cxh-config-grid {
  display: grid;
  grid-template-columns: 1.45fr 1fr;
  gap: 16px;
}

.cxh-transport-note {
  margin-top: 6px;
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--cxh-muted);
}

.cxh-dialog-footer {
  display: flex;
  justify-content: flex-end;
  align-items: center;
  gap: 8px;
}

@media (max-width: 768px) {
  .cxh-config-grid {
    grid-template-columns: 1fr;
    gap: 4px;
  }
}
</style>
