import type { Host, K8sResourceItem } from './types'

export function deploymentRows(items: Pick<K8sResourceItem, 'namespace' | 'values'>[]) {
  const rows = new Map<string, { name: string; ready: number; total: number }>()
  for (const { namespace, values } of items) {
    const match = /^(\d+)\/(\d+)$/.exec(values.ready)
    if (!namespace || !match) throw new Error('Missing deployment namespace or replica counts')
    const row = rows.get(namespace) ?? { name: namespace, ready: 0, total: 0 }
    row.total++
    // A scaled-down deployment is still configured, but is not serving traffic.
    if (Number(match[2]) > 0 && Number(match[1]) >= Number(match[2])) row.ready++
    rows.set(namespace, row)
  }
  return [...rows.values()].sort((a, b) => b.ready - a.ready || b.total - a.total || a.name.localeCompare(b.name))
}

export function hostEnvironmentRows(hosts: Pick<Host, 'env'>[]) {
  const counts = new Map<string, number>()
  for (const { env } of hosts) {
    if (env) counts.set(env, (counts.get(env) ?? 0) + 1)
  }
  return [...counts.keys()].sort().map(name => ({ name, total: counts.get(name)! }))
}
