export const reconciliationTabs = [
  'overview',
  'accounts',
  'models',
  'customers',
  'upstreams',
  'exceptions',
  'settings',
] as const
export type ReconciliationTab = (typeof reconciliationTabs)[number]
export type DatePreset = 'today' | 'yesterday' | 'week' | 'month' | 'custom'

export interface ReconciliationDraft {
  accountScope: 'schedulable_api_keys'
  dailyTime: string
  historyDays: number
  syncMinutes: number
  lookbackHours: number
  retentionDays: number
  concurrency: number
  batchSize: number
  queryTimeout: number
}

export const numericDraftFields = [
  'historyDays',
  'syncMinutes',
  'lookbackHours',
  'retentionDays',
  'concurrency',
  'batchSize',
  'queryTimeout',
] as const

export function defaultReconciliationDraft(): ReconciliationDraft {
  return {
    accountScope: 'schedulable_api_keys',
    dailyTime: '00:30',
    historyDays: 7,
    syncMinutes: 10,
    lookbackHours: 48,
    retentionDays: 90,
    concurrency: 2,
    batchSize: 500,
    queryTimeout: 10,
  }
}

export function isReconciliationTab(value: unknown): value is ReconciliationTab {
  return typeof value === 'string' && reconciliationTabs.includes(value as ReconciliationTab)
}

export function resolveReconciliationTab(value: unknown): ReconciliationTab {
  if (value === 'groups') return 'accounts'
  if (value === 'channels') return 'upstreams'
  return isReconciliationTab(value) ? value : 'overview'
}

export function shanghaiDay(now = new Date()): string {
  return new Date(now.getTime() + 8 * 60 * 60 * 1000).toISOString().slice(0, 10)
}

export function reconciliationDateRange(preset: Exclude<DatePreset, 'custom'>, now = new Date()) {
  const today = shanghaiDay(now)
  const end = new Date(`${today}T00:00:00Z`)
  if (preset === 'yesterday') end.setUTCDate(end.getUTCDate() - 1)
  const start = new Date(end)
  const days = preset === 'week' ? 7 : preset === 'month' ? 30 : 1
  start.setUTCDate(start.getUTCDate() - days + 1)
  return { start: start.toISOString().slice(0, 10), end: end.toISOString().slice(0, 10) }
}

export function validReconciliationRange(
  start: string,
  end: string,
  today = shanghaiDay(),
): boolean {
  const validDay = (value: string) =>
    /^\d{4}-\d{2}-\d{2}$/.test(value) &&
    Number.isFinite(Date.parse(`${value}T00:00:00Z`)) &&
    new Date(`${value}T00:00:00Z`).toISOString().slice(0, 10) === value
  return validDay(start) && validDay(end) && start <= end && end <= today
}

export function validReconciliationDraft(draft: ReconciliationDraft): boolean {
  return (
    draft.accountScope === 'schedulable_api_keys' &&
    /^(?:[01]\d|2[0-3]):[0-5]\d$/.test(draft.dailyTime) &&
    numericDraftFields.every((key) => Number.isSafeInteger(draft[key]) && draft[key] > 0) &&
    draft.retentionDays >= draft.historyDays &&
    draft.retentionDays * 24 >= draft.lookbackHours
  )
}

export function parseReconciliationDraft(raw: string | null): ReconciliationDraft {
  if (!raw) return defaultReconciliationDraft()
  const value = JSON.parse(raw)
  if (
    !value ||
    (value.version !== 1 && value.version !== 2) ||
    !value.settings ||
    typeof value.settings !== 'object'
  )
    throw new Error('invalid draft')
  const settings = value.settings as Record<string, unknown>
  const draft = defaultReconciliationDraft()
  if (value.version === 1) {
    if (typeof settings.scheduledOnly !== 'boolean') throw new Error('invalid legacy draft')
    // Preserve old timing preferences while replacing the obsolete group scope.
    draft.accountScope = 'schedulable_api_keys'
  } else {
    draft.accountScope = settings.accountScope as ReconciliationDraft['accountScope']
  }
  draft.dailyTime = settings.dailyTime as string
  for (const field of numericDraftFields) draft[field] = settings[field] as number
  if (!validReconciliationDraft(draft)) throw new Error('invalid draft')
  return draft
}

export function reconciliationDraftKey(workspaceId: string): string {
  return `transithub.reconciliation.draft.v1.${encodeURIComponent(workspaceId)}`
}
