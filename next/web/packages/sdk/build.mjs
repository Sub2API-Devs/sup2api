// Builds the npm package @sub2api/sdk into package/ from the sources of the
// three packages next to it and packs it as sub2api-sdk-<version>.tgz. In
// next/web:
//
//   npm run pack:sdk                    the version is the core's
//   npm run pack:sdk -- 0.3.38-rc.0     a prerelease of the core's version,
//                                       published by hand (--tag next)
//
// Contents of package/:
//
//   package.json                      this folder's, with the core's version
//   dist/ui.js, host.js, testing.js   compiled components and host API
//   dist/types/                       their declarations
//   dist/vite-preset.js, .d.ts        the preset
//   dist/tsconfig.plugin.json         base tsconfig of a plugin project
import { execFileSync } from 'node:child_process'
import { copyFileSync, globSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { dirname, join, relative } from 'node:path'
import process from 'node:process'
import { fileURLToPath } from 'node:url'

// Only specs run this code (in the console the import map supplies its own),
// so it keeps what a development build has: prop checks and warnings.
process.env.NODE_ENV = 'development'
const { build } = await import('vite')
const { default: vue } = await import('@vitejs/plugin-vue')
const { default: ts } = await import('typescript')

// With / on every system, as Vite writes the paths of modules.
const posix = path => path.replaceAll('\\', '/')
const sdk = posix(dirname(fileURLToPath(import.meta.url)))
const packages = dirname(sdk)
const web = dirname(packages)
const repository = posix(join(web, '../..'))
const output = join(sdk, 'package')
const dist = join(output, 'dist')
const types = join(dist, 'types')

const ENTRIES = {
  ui: 'ui/src/index.ts',
  testing: 'ui/src/testing/index.ts',
  host: 'host/src/index.ts'
}
// Names of the repository and the declarations they stand for.
const TYPE_PATHS = {
  '@sub2api/ui/testing': 'ui/src/testing/index.d.ts',
  '@sub2api/ui': 'ui/src/index.d.ts',
  '@sub2api/host': 'host/src/index.d.ts'
}

// The console ships the styles of the components; a plugin needs none.
const dropStyles = {
  name: 'sdk:drop-styles',
  enforce: 'post',
  generateBundle(_, bundle) {
    for (const file of Object.keys(bundle)) if (file.endsWith('.css')) delete bundle[file]
  }
}

const hostSources = posix(join(packages, 'host/src'))

// A development build records where each component was compiled from.
const relativeSources = {
  name: 'sdk:relative-sources',
  renderChunk: code => code.replaceAll(packages + '/', '')
}

async function buildModules() {
  await build({
    configFile: false,
    root: sdk,
    logLevel: 'warn',
    plugins: [vue(), relativeSources, dropStyles],
    resolve: { alias: { '@sub2api/host': join(packages, ENTRIES.host) } },
    css: { postcss: {} },
    build: {
      outDir: dist,
      emptyOutDir: true,
      target: 'es2022',
      minify: false,
      lib: {
        entry: Object.fromEntries(Object.entries(ENTRIES).map(([name, file]) => [name, join(packages, file)])),
        formats: ['es']
      },
      rollupOptions: {
        external: /^(vue|vue-router|vue-i18n|vitest|@vue\/test-utils|echarts)(\/|$)/,
        output: {
          entryFileNames: '[name].js',
          chunkFileNames: 'chunks/[name].js',
          // One chunk: its modules import each other, and it holds the one host context.
          manualChunks: id => (id.startsWith(hostSources) ? 'host' : undefined)
        }
      }
    }
  })
}

function buildTypes() {
  const config = join(dist, 'tsconfig.types.json')
  writeFileSync(
    config,
    JSON.stringify({
      extends: join(web, 'tsconfig.app.json'),
      compilerOptions: {
        composite: false,
        tsBuildInfoFile: null,
        noEmit: false,
        declaration: true,
        emitDeclarationOnly: true,
        rootDir: packages,
        outDir: types
      },
      include: [],
      files: Object.values(ENTRIES).map(file => join(packages, file))
    })
  )
  execFileSync(process.execPath, [join(web, 'node_modules/vue-tsc/bin/vue-tsc.js'), '-p', config], { stdio: 'inherit' })
  rmSync(config)
  // The declarations import each other by path: @sub2api/host is no package a plugin has installed.
  for (const file of globSync('**/*.d.ts', { cwd: types })) {
    const path = join(types, file)
    const host = posix(relative(dirname(path), join(types, 'host/src/index')))
    writeFileSync(path, readFileSync(path, 'utf8').replace(/(from |import\()(['"])@sub2api\/host\2/g, `$1$2${host}$2`))
  }
}

/** The tsconfig of the repository's plugin projects, its paths pointing into this package. */
function writeTsconfig() {
  const source = join(packages, 'vite-preset/tsconfig.plugin.json')
  const { config, error } = ts.readConfigFile(source, ts.sys.readFile)
  if (error) throw new Error(ts.flattenDiagnosticMessageText(error.messageText, '\n'))
  const compilerOptions = config.compilerOptions
  delete compilerOptions.typeRoots
  compilerOptions.paths = Object.fromEntries(Object.entries(TYPE_PATHS).map(([name, file]) => [name, [`./types/${file}`]]))
  writeFileSync(join(dist, 'tsconfig.plugin.json'), JSON.stringify({ compilerOptions }, null, 2) + '\n')
}

/** The package has the version of the core it comes from, whose only source is main.go. */
function coreVersion() {
  const file = join(repository, 'next/server/cmd/sub2api/main.go')
  const match = /^var Version = "([^"]+)"$/m.exec(readFileSync(file, 'utf8'))
  if (!match) throw new Error(`no version in ${file}`)
  return match[1]
}

/** The version to pack: the core's, or the prerelease of it given on the command line. */
function packageVersion() {
  const core = coreVersion()
  const given = process.argv[2]
  if (given === undefined) return core
  const suffix = given.startsWith(`${core}-`) ? given.slice(core.length + 1) : ''
  if (process.argv.length > 3 || !/^[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*$/.test(suffix))
    throw new Error(`"${process.argv.slice(2).join(' ')}" is not a prerelease of the core version, such as ${core}-rc.0`)
  return given
}

/** package.json here is private and has no version of its own, so that only the built folder can be published. */
function writeManifest() {
  const manifest = JSON.parse(readFileSync(join(sdk, 'package.json'), 'utf8'))
  delete manifest.private
  manifest.version = version
  writeFileSync(join(output, 'package.json'), JSON.stringify(manifest, null, 2) + '\n')
}

/** Nothing but code, declarations and the tsconfig goes out, and no path of this machine. */
function checkOutput() {
  const expected =
    /^(chunks\/[\w.-]+\.js|(ui|host|testing|vite-preset)\.js|vite-preset\.d\.ts|tsconfig\.plugin\.json|types\/(ui|host)\/src\/.+\.d\.ts)$/
  const files = globSync('**/*', { cwd: dist, withFileTypes: true }).filter(entry => entry.isFile())
  for (const entry of files) {
    const path = join(entry.parentPath, entry.name)
    const file = posix(relative(dist, path))
    if (!expected.test(file) || /\.spec\./.test(file)) throw new Error(`unexpected file in the package: ${file}`)
    const text = readFileSync(path, 'utf8')
    if (text.replace(/\\+/g, '/').includes(repository)) throw new Error(`${file} contains a path of this machine`)
    if (/^\s*(import|export)\b.*['"]@sub2api\/|\bimport\(['"]@sub2api\//m.test(text) && !file.startsWith('vite-preset'))
      throw new Error(`${file} imports a package name of the repository`)
  }
}

const version = packageVersion()
rmSync(output, { recursive: true, force: true })
await buildModules()
buildTypes()
// Its JSDoc takes the types from the declarations next to it, which have another name here.
const preset = readFileSync(join(packages, 'vite-preset/index.js'), 'utf8')
writeFileSync(join(dist, 'vite-preset.js'), preset.replaceAll("import('./index')", "import('./vite-preset')"))
copyFileSync(join(packages, 'vite-preset/index.d.ts'), join(dist, 'vite-preset.d.ts'))
writeTsconfig()
copyFileSync(join(repository, 'LICENSE'), join(output, 'LICENSE'))
copyFileSync(join(sdk, 'README.md'), join(output, 'README.md'))
writeManifest()
checkOutput()
// npm is a command file on Windows, which only a shell runs.
execFileSync('npm', ['pack', './packages/sdk/package', '--pack-destination', 'packages/sdk'], {
  cwd: web,
  stdio: 'inherit',
  shell: process.platform === 'win32'
})
