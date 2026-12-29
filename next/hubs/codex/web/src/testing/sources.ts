import { readFileSync, readdirSync } from 'node:fs'
import { join, relative, resolve } from 'node:path'

/** Web project root; vitest always runs from it. */
export const WEB_ROOT = resolve(process.cwd())
const SRC_ROOT = join(WEB_ROOT, 'src')

export interface SourceFile {
  path: string
  /** File content without HTML, block and line comments. */
  code: string
}

function stripComments(text: string): string {
  return text
    .replace(/<!--[\s\S]*?-->/g, '')
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/(^|\s)\/\/.*$/gm, '$1')
}

export function readWebFile(path: string): string {
  return readFileSync(join(WEB_ROOT, path), 'utf8')
}

/** Shipped .vue/.ts sources: everything in src except specs and test helpers. */
export function listShippedSources(): SourceFile[] {
  return readdirSync(SRC_ROOT, { recursive: true, encoding: 'utf8' })
    .filter((name) => /\.(vue|ts)$/.test(name) && !name.endsWith('.spec.ts') && !name.replaceAll('\\', '/').startsWith('testing/'))
    .map((name) => {
      const path = relative(WEB_ROOT, join(SRC_ROOT, name)).replaceAll('\\', '/')
      return { path, code: stripComments(readWebFile(path)) }
    })
}
