import { computed, onMounted, ref, type Ref } from 'vue'
import { useHubKit } from '../kit'

export interface HubSettingsOptions<T> {
  /** Must reject an incomplete answer: saving replaces every setting, so a guessed value would overwrite the Hub's own. */
  load: () => Promise<T>
  /** Saves the form and returns the settings as the Hub keeps them. */
  save: (form: T) => Promise<T>
}

/** Settings are plain JSON; the copy keeps edits out of the loaded values. */
const copy = <T>(value: T): T => JSON.parse(JSON.stringify(value)) as T

/** Loads the settings page's form when it opens and saves it. Without the Hub's current settings there is no form to edit. */
export function useHubSettings<T>({ load, save }: HubSettingsOptions<T>) {
  const { isViewer } = useHubKit().client.useCurrentUser()
  const loading = ref(false)
  const loadFailed = ref(false)
  const saving = ref(false)
  /** The settings in the Hub, as far as known. */
  const loaded = ref(null) as Ref<T | null>
  const form = ref(null) as Ref<T | null>
  /** Nothing may be edited: edits made while saving would be replaced by the answer. */
  const locked = computed(() => isViewer.value || loading.value || saving.value || !form.value)

  function show(settings: T | null): void {
    loaded.value = settings
    form.value = copy(settings)
  }

  async function reload(): Promise<void> {
    loading.value = true
    loadFailed.value = false
    try {
      show(await load())
    } catch {
      show(null)
      loadFailed.value = true
    } finally {
      loading.value = false
    }
  }

  /** Tells whether the settings were saved; after a failure (shown by apiRequest) the edits stay for another try. */
  async function submit(): Promise<boolean> {
    if (locked.value || !form.value) return false
    saving.value = true
    try {
      show(await save(copy(form.value)))
      return true
    } catch {
      return false
    } finally {
      saving.value = false
    }
  }

  onMounted(reload)

  return { loading, loadFailed, saving, loaded, form, locked, reload, submit }
}
