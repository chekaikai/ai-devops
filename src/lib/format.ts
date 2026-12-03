import { i18n } from '@/i18n'

const INTL_LOCALES: Record<string, string> = {
  zh: 'zh-CN',
  'zh-TW': 'zh-TW',
  en: 'en-US',
}

function intlLocale(): string {
  return INTL_LOCALES[i18n.global.locale.value as string] ?? 'zh-CN'
}

function toDate(value: string | number | Date): Date {
  return value instanceof Date ? value : new Date(value)
}

export function formatDateTime(
  value: string | number | Date | null | undefined,
  options?: Intl.DateTimeFormatOptions,
): string {
  if (value === null || value === undefined || value === '') return '—'
  const date = toDate(value)
  if (Number.isNaN(date.getTime())) return String(value)
  return date.toLocaleString(intlLocale(), { hour12: false, ...options })
}

export function formatTime(
  value: string | number | Date | null | undefined,
  options?: Intl.DateTimeFormatOptions,
): string {
  if (value === null || value === undefined || value === '') return '—'
  const date = toDate(value)
  if (Number.isNaN(date.getTime())) return String(value)
  return date.toLocaleTimeString(intlLocale(), options)
}

export function formatDate(
  value: string | number | Date | null | undefined,
  options?: Intl.DateTimeFormatOptions,
): string {
  if (value === null || value === undefined || value === '') return '—'
  const date = toDate(value)
  if (Number.isNaN(date.getTime())) return String(value)
  return date.toLocaleDateString(intlLocale(), options)
}
