import type { Card, CheckKind, Sample } from './types'
export const samplesFor = (card: Card, kind: CheckKind): Sample[] => card.history.filter(s => s.kind === kind).sort((a, b) => Date.parse(b.startedAt || b.createdAt) - Date.parse(a.startedAt || a.createdAt) || b.id.localeCompare(a.id))
// Summary-only rule: red failures are abnormal; all other recorded results
// count as normal. Timeline colors and diagnostic details keep the raw verdict.
export function qualityNormalRate(samples: Sample[]) {
  const failed = samples.filter(s => s.result === 'failed').length
  const total = samples.length
  const normal = total - failed
  return { normal, total, failed, percent: total ? Math.round(1000 * normal / total) / 10 : undefined }
}
export function healthAverage(card: Card) {
  const samples = samplesFor(card, 'health').filter(s => s.probeMode === card.monitor.health.probeMode && s.result === 'passed').slice(0, 5)
  return samples.length ? samples.reduce((sum, s) => sum + s.durationMs, 0) / samples.length / 1000 : undefined
}
export const resultLabel = (sample: Sample) => sample.result === 'passed' ? '通过' : sample.result === 'failed' ? '未通过' : '请求异常'
export const timeLabel = (time?: string) => time ? new Date(time).toLocaleString('zh-CN', { hour12: false }) : '—'
export const busy = (card: Card, kind: CheckKind) => card.jobs.some(j => j.kind === kind && (j.queued || !!j.runningUntil))
