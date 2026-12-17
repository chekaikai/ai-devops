/**
 * 流水线步骤入参的表单元信息。
 *
 * 只给「字段固定且能从平台数据里做下拉」的插件提供表单；
 * 其余插件（maven / npm / helm / ssh / deploy-blue-green 等）回退到 JSON 编辑，
 * 避免把未知字段悄悄丢掉。
 */
export const runnerTools = ['maven','gradle','npm','unit-test','integration-test','sonarqube','helm','buildkit']
const FORM_PLUGINS = new Set([
  ...runnerTools,
  'image-build',
  'git-branch-check',
  'deploy-rolling',
  'deploy-canary',
  'deploy-blue-green',
  'deploy-vm',
  'deploy-docker',
  'notify',
  'echo',
  'wait',
  'noop',
])

export function hasFormSchema(plugin?: string): boolean {
  return Boolean(plugin && FORM_PLUGINS.has(plugin.trim()))
}

/** 部署类插件需要命名空间 / 工作负载下拉。 */
export function isDeployPlugin(plugin?: string): boolean {
  return plugin === 'deploy-rolling' || plugin === 'deploy-canary' || plugin === 'deploy-blue-green'
}

// A new batch depends on both the previous batch and any referenced inputs.
// Pin the target revision so another release during approval cannot be overwritten.
export function nextBatch(key: string, input: Record<string, unknown>, replicas: number) {
  const output = (field: string) => ({ $output: key + '.' + field })
  return { ...input, image: output('image'), expectedImage: output('image'),
    expectedUID: output('uid'), expectedGeneration: output('generation'), replicas, autoRollback: true }
}
