import test from 'node:test'
import assert from 'node:assert/strict'
import { deploymentRows, hostEnvironmentRows } from '@/lib/environmentDistribution'

const item = (namespace: string, ready: string) => ({ namespace, values: { ready } })

test('count deployments by actual namespace, not replicas or target configuration', () => {
  assert.deepEqual(deploymentRows([
    item('prd', '2/2'), item('test', '0/0'), item('test', '1/2'),
    item('test', '3/2'), item('default', '0/1'),
  ]), [
    { name: 'test', ready: 1, total: 3 },
    { name: 'prd', ready: 1, total: 1 },
    { name: 'default', ready: 0, total: 1 },
  ])
})
test('distinguish an empty list from malformed collection data', () => {
  assert.deepEqual(deploymentRows([]), [])
  assert.throws(() => deploymentRows([item('test', '')]))
})

test('host filter and dashboard share sorted environments, including offline hosts', () => {
  const hosts = [
    { env: 'prd', status: 'offline' }, { env: 'prd', status: 'online' },
    { env: '', status: 'online' }, { env: 'dev', status: 'offline' },
  ]
  assert.deepEqual(hostEnvironmentRows(hosts), [{ name: 'dev', total: 1 }, { name: 'prd', total: 2 }])
  assert.deepEqual(hostEnvironmentRows([]), [])
})
