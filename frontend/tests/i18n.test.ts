import assert from 'node:assert/strict'
import test from 'node:test'
import en from '@/i18n/en'
import zh from '@/i18n/zh'
import zhTW from '@/i18n/zh-TW'

test('pipeline multi-env and AI diagnosis i18n keys exist in all locales', () => {
  const required = [
    'fieldBuildCluster',
    'fieldBuildClusterPlaceholder',
    'fieldHosts',
    'fieldHostGroup',
    'fieldDeployCmd',
    'fieldDockerHost',
    'fieldDockerContainer',
    'fieldAutoRollback',
    'fieldK8sService',
    'fieldNotifyTitle',
    'aiDiagnose',
    'aiDiagnoseTitle',
    'aiDiagnoseRootCause',
    'aiDiagnoseSuggestions',
  ] as const

  for (const [locale, bundle] of [
    ['zh', zh],
    ['zh-TW', zhTW],
    ['en', en],
  ] as const) {
    const p = bundle.pipelines as Record<string, string>
    for (const key of required) {
      assert.ok(typeof p[key] === 'string' && p[key].length > 0, `missing ${locale}.pipelines.${key}`)
    }
    // vue-i18n 会把未转义的 {{...}} 解析为嵌套占位符并抛 SyntaxError
    for (const [k, v] of Object.entries(p)) {
      if (typeof v === 'string') {
        assert.equal(v.includes('{{') && !v.includes("{'{{'}"), false, `unescaped {{ in ${locale}.pipelines.${k}: ${v}`)
      }
    }
  }
})
