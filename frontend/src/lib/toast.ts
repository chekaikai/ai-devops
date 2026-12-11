import { ElMessage } from 'element-plus'

/** 统一展示异常：优先用异常自带的 message，否则用调用方提供的兜底文案。 */
export function toastError(err: unknown, fallback: string) {
  ElMessage.error(err instanceof Error && err.message ? err.message : fallback)
}
