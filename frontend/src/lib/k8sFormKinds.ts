/**
 * 图形化编辑的能力清单 —— K8sPage 与 ResourceFormEditor 共用。
 *
 * 三类资源：
 *   workload  带 Pod 模板，表单字段多（镜像/端口/环境变量/资源配额），走 K8sPage 内的原表单
 *   generic   其余可写资源，走 ResourceFormEditor 的按类型表单
 *   readonly  由控制器或 kubelet 生成，改不了（events 是历史记录，endpoints 由 Service 维护）
 */

/** 带 Pod 模板的工作负载：镜像、端口、环境变量、资源配额等。 */
export const WORKLOAD_FORM_KINDS: string[] = [
  'pods', 'deployments', 'statefulsets', 'daemonsets', 'replicasets',
  'replicationcontrollers', 'jobs', 'cronjobs',
]

/** 其余可写资源：按类型给出对应字段的表单。 */
export const GENERIC_FORM_KINDS: string[] = [
  'services', 'ingresses', 'networkpolicies',
  'configmaps', 'secrets', 'serviceaccounts',
  'persistentvolumeclaims', 'persistentvolumes', 'storageclasses',
  'horizontalpodautoscalers', 'poddisruptionbudgets', 'priorityclasses',
  'limitranges', 'resourcequotas',
  'nodes', 'namespaces',
]

/** 只读资源：不提供图形化编辑，只能查看（YAML 标签页仍可复制出来）。 */
export const READONLY_KINDS: string[] = ['events', 'endpoints', 'endpointslices', 'ingressclasses']

export type FormMode = 'workload' | 'generic' | 'readonly' | 'none'

export function formModeOf(kindKey: string): FormMode {
  if (WORKLOAD_FORM_KINDS.includes(kindKey)) return 'workload'
  if (GENERIC_FORM_KINDS.includes(kindKey)) return 'generic'
  if (READONLY_KINDS.includes(kindKey)) return 'readonly'
  // CRD 自定义资源等：没有专属表单，只能走 YAML
  return 'none'
}
