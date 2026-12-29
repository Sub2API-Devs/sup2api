/// <reference types="vite/client" />
// What a plugin's spec checks of its use of the shared components. Not part of the package entry.
const files = import.meta.glob<string>(['./*.ts', './*.vue', '!./*.spec.ts', '!./testing.ts'], {
  query: '?raw',
  import: 'default',
  eager: true
})

/** The raw code of the shared files, for checkMessages: without the files (names) a plugin does not use. */
export function hubUiSources(unused: string[] = []): Record<string, string> {
  return Object.fromEntries(Object.entries(files).filter(([path]) => !unused.some((name) => path === `./${name}.vue` || path === `./${name}.ts`)))
}

const matches = (code: string, pattern: RegExp) => [...code.matchAll(pattern)].map((m) => m[1])

function hasKey(messages: Record<string, unknown>, key: string): boolean {
  return typeof key.split('.').reduce<unknown>((o, k) => (o as Record<string, unknown> | undefined)?.[k], messages) === 'string'
}

/** The messages and class names the shared components ask for and the plugin does not have. */
export function hubUiGaps(sources: Record<string, string>, messages: Record<string, unknown>, css: string) {
  const code = Object.values(sources).join('\n')
  const keys = matches(code, /'((?:actionFailed|(?:auth|device|error|issue|issueModal|oauth|settings)\.[\w.]+))'/g)
  const classes = matches(code, /\bcls\(([^)]*)\)/g).flatMap((args) => matches(args, /'([\w-]+)'/g))
  return {
    messages: [...new Set(keys)].filter((key) => !hasKey(messages, key)),
    classes: [...new Set(classes)].filter((name) => !new RegExp(`\\.[\\w-]+-${name}[\\s,{]`).test(css))
  }
}
