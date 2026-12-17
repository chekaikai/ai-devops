import { build } from 'esbuild'
import { execFileSync } from 'node:child_process'
import { mkdtempSync, readdirSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'

const root = resolve(import.meta.dirname, '..')
const testsDir = join(root, 'tests')
const entries = readdirSync(testsDir)
  .filter((name) => name.endsWith('.test.ts'))
  .map((name) => join(testsDir, name))

if (entries.length === 0) {
  console.log('No frontend test files found.')
  process.exit(0)
}

const outDir = mkdtempSync(join(tmpdir(), 'ai-devops-fe-tests-'))
try {
  await build({
    entryPoints: entries,
    outdir: outDir,
    bundle: true,
    format: 'esm',
    platform: 'node',
    target: 'node20',
    outExtension: { '.js': '.mjs' },
    alias: { '@': join(root, 'src') },
  })

  const built = readdirSync(outDir)
    .filter((name) => name.endsWith('.mjs'))
    .map((name) => join(outDir, name))

  execFileSync(process.execPath, ['--test', ...built], { stdio: 'inherit' })
} finally {
  rmSync(outDir, { recursive: true, force: true })
}
