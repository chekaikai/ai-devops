import assert from 'node:assert/strict'
import test from 'node:test'
import { hasFormSchema, isDeployPlugin, nextBatch } from '@/lib/pipelineInputs'

test('hasFormSchema covers multi-environment deploy & notify plugins', () => {
  for (const name of [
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
  ]) {
    assert.equal(hasFormSchema(name), true, `expected ${name} to have form schema`)
  }
  assert.equal(hasFormSchema('custom-unknown'), false)
  assert.equal(hasFormSchema(''), false)
  assert.equal(hasFormSchema(undefined), false)
})

test('isDeployPlugin identifies K8s deployment plugins only', () => {
  assert.equal(isDeployPlugin('deploy-rolling'), true)
  assert.equal(isDeployPlugin('deploy-canary'), true)
  assert.equal(isDeployPlugin('deploy-blue-green'), true)
  assert.equal(isDeployPlugin('deploy-vm'), false)
  assert.equal(isDeployPlugin('deploy-docker'), false)
  assert.equal(isDeployPlugin('image-build'), false)
})

test('runner tools expose forms and subsequent canary batches pin the prior revision', () => {
  for (const plugin of ['sonarqube', 'helm', 'buildkit', 'maven', 'npm']) assert.ok(hasFormSchema(plugin))
  const input = { namespace: 'test', image: 'app:old', replicas: 1 }
  const result = nextBatch('candidate', input, 3)
  assert.deepEqual(result.expectedGeneration, { $output: 'candidate.generation' })
  assert.deepEqual(result.image, { $output: 'candidate.image' })
  assert.equal(result.replicas, 3)
  assert.equal(input.replicas, 1)
  assert.equal(result.autoRollback, true)
})
