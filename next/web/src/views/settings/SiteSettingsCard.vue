<script setup lang="ts">
// Site branding (GET/PUT /settings/site, PUT/DELETE /settings/site/logo): the
// name and logo the console shows. The name saves with the group's Save; a
// logo takes effect as soon as it is uploaded or removed. Every answer goes to
// the site store, so the whole console changes at once.
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@sub2api/host'
import { SButton, SInput, SSettingRow, SSettingsGroup, SSpinner, toast } from '@sub2api/ui'
import SettingsSaveBar from '@/components/SettingsSaveBar.vue'
import SiteLogo from '@/components/SiteLogo.vue'
import { useAuthStore } from '@/stores/auth'
import { DEFAULT_SITE_NAME, SITE_LOGO_ACCEPT, SITE_LOGO_MAX_BYTES, useSiteStore, type SiteView } from '@/stores/site'
import { errorMessage, fieldErrors, notifyError } from '@/utils/errors'
import { applyFormError } from '@/utils/formErrors'

const NAME_MAX = 64

const { t } = useI18n()
const auth = useAuthStore()
const site = useSiteStore()
const canManage = computed(() => auth.has('settings:manage'))

const loaded = ref(false)
const name = ref('')
const errors = ref<Record<string, string>>({})
const saving = ref(false)
const dirty = computed(() => name.value.trim() !== site.savedName)

const picker = ref<HTMLInputElement>()
const logoBusy = ref<'upload' | 'remove' | null>(null)
const logoError = ref('')

function apply(v: SiteView) {
  site.apply(v)
  name.value = v.name ?? ''
}

async function load() {
  try {
    apply(await api.get<SiteView>('/settings/site'))
  } catch (e) {
    notifyError(e)
  } finally {
    loaded.value = true
  }
}

async function saveName() {
  errors.value = {}
  saving.value = true
  try {
    apply(await api.put<SiteView>('/settings/site', { name: name.value.trim() }))
    toast(t('common.saved'), 'success')
  } catch (e) {
    applyFormError(e, errors)
  } finally {
    saving.value = false
  }
}

function resetName() {
  name.value = site.savedName
  errors.value = {}
}

/** Runs a logo change; its answer is applied, its failure shown under the logo. */
async function changeLogo(kind: 'upload' | 'remove', send: () => Promise<SiteView>) {
  logoError.value = ''
  logoBusy.value = kind
  try {
    site.apply(await send())
    toast(t(`settings.site.logo.${kind === 'upload' ? 'uploaded' : 'removed'}`), 'success')
  } catch (e) {
    // A refused file comes back as invalid_argument with the reason on the field "file".
    logoError.value = fieldErrors(e).file || errorMessage(e)
  } finally {
    logoBusy.value = null
  }
}

function onPick(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  if (file.size > SITE_LOGO_MAX_BYTES) return void (logoError.value = t('settings.site.logo.tooLarge'))
  const form = new FormData()
  form.append('file', file)
  void changeLogo('upload', () => api.put<SiteView>('/settings/site/logo', form))
}

const removeLogo = () => changeLogo('remove', () => api.del<SiteView>('/settings/site/logo'))

onMounted(load)
</script>

<template>
  <SSettingsGroup :title="t('settings.site.title')" :description="t('settings.site.subtitle')" data-testid="site-settings">
    <template v-if="canManage" #actions>
      <SettingsSaveBar :dirty="dirty" :saving="saving" :can-manage="canManage" @save="saveName" @reset="resetName" />
    </template>
    <SSpinner v-if="!loaded" block />
    <template v-else>
      <SSettingRow :label="t('settings.site.name.label')" :description="t('settings.site.name.hint', { name: DEFAULT_SITE_NAME })" :error="errors.name">
        <SInput
          v-model="name"
          name="name"
          :placeholder="DEFAULT_SITE_NAME"
          :maxlength="NAME_MAX"
          :disabled="!canManage"
          class="w-full sm:w-64"
         
        />
      </SSettingRow>
      <SSettingRow :label="t('settings.site.logo.label')" :description="t('settings.site.logo.hint')" :error="logoError || undefined">
        <div class="flex flex-wrap items-center gap-3">
          <SiteLogo size="lg" />
          <template v-if="canManage">
            <SButton size="sm" icon="upload" :loading="logoBusy === 'upload'" :disabled="!!logoBusy" data-testid="site-logo-upload" @click="picker?.click()">
              {{ t(site.logoUrl ? 'settings.site.logo.replace' : 'settings.site.logo.upload') }}
            </SButton>
            <SButton
              v-if="site.logoUrl"
              size="sm"
              variant="ghost"
              icon="refresh"
              :loading="logoBusy === 'remove'"
              :disabled="!!logoBusy"
              data-testid="site-logo-remove"
              @click="removeLogo"
            >
              {{ t('settings.site.logo.restore') }}
            </SButton>
            <input ref="picker" type="file" :accept="SITE_LOGO_ACCEPT" class="hidden" tabindex="-1" aria-hidden="true" data-testid="site-logo-file" @change="onPick" />
          </template>
        </div>
      </SSettingRow>
    </template>
  </SSettingsGroup>
</template>
