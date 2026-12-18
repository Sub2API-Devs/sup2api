// Mock handlers of the site branding (name and logo). The mock keeps no image
// bytes: an uploaded logo is shown as the console's own favicon.
import { fail, on } from './router'

const site = { name: '', logo: 0 }
const view = () => ({ name: site.name, logo_url: site.logo ? `/favicon.svg?v=${site.logo}` : null })

on('GET', '/site', view)
on('GET', '/settings/site', view)
on('PUT', '/settings/site', (req) => {
  const name = String(req.body?.name ?? '').trim()
  if ([...name].length > 64) return fail(400, 'invalid_argument', 'invalid site settings', { fields: [{ field: 'name', code: 'too_long', message: 'at most 64 characters' }] })
  site.name = name
  return view()
})
on('PUT', '/settings/site/logo', (req) => {
  if (!req.body?.file) return fail(400, 'invalid_argument', 'file is required')
  site.logo++
  return view()
})
on('DELETE', '/settings/site/logo', () => {
  site.logo = 0
  return view()
})
