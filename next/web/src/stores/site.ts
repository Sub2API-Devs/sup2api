import { defineStore } from 'pinia'
import { computed, ref, watchEffect } from 'vue'
import { api } from '@sub2api/host'

/** The site's name and logo (GET /site, GET/PUT /settings/site): "" and null are the defaults. */
export interface SiteView {
  name: string
  logo_url: string | null
}

export const DEFAULT_SITE_NAME = 'sub2api'
export const SITE_LOGO_MAX_BYTES = 1048576
export const SITE_LOGO_ACCEPT = 'image/png,image/jpeg,image/webp,image/gif,image/x-icon,image/vnd.microsoft.icon,image/svg+xml,.ico,.svg'

/** The page's icon link and what index.html gave it, restored when the logo goes back to the default. */
function faviconLink() {
  const link = document.querySelector<HTMLLinkElement>('link[rel~="icon"]')
  return link && { link, href: link.getAttribute('href'), type: link.getAttribute('type') }
}

function setAttr(el: Element, name: string, value: string | null) {
  if (value === null) el.removeAttribute(name)
  else el.setAttribute(name, value)
}

/**
 * Site branding: the name and logo the console shows (sidebar, sign-in page,
 * tab title and icon). Read once at start-up, before sign-in too; a failed
 * read keeps the defaults. The settings card applies what a save answers.
 */
export const useSiteStore = defineStore('site', () => {
  const view = ref<SiteView>({ name: '', logo_url: null })
  /** The configured name; "" is the default. */
  const savedName = computed(() => view.value.name)
  const name = computed(() => view.value.name.trim() || DEFAULT_SITE_NAME)
  const logoUrl = computed(() => view.value.logo_url || null)

  function apply(v: SiteView) {
    view.value = { name: v.name ?? '', logo_url: v.logo_url ?? null }
  }

  async function load() {
    try {
      apply(await api.get<SiteView>('/site'))
    } catch {
      // Branding is cosmetic: the defaults stay.
    }
  }

  const favicon = faviconLink()
  watchEffect(() => {
    document.title = name.value
    if (!favicon) return
    setAttr(favicon.link, 'href', logoUrl.value ?? favicon.href)
    // The type of an uploaded logo is the server's to say.
    setAttr(favicon.link, 'type', logoUrl.value ? null : favicon.type)
  })

  return { savedName, name, logoUrl, apply, load }
})
