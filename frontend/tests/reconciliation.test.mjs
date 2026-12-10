import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import test from 'node:test'
import ts from 'typescript'
const source = await readFile(
  new URL('../src/modules/admin/utils/reconciliation.ts', import.meta.url),
  'utf8',
)
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext },
})
const api = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)
test('report dates follow Shanghai midnight and calendar boundaries', () => {
  assert.equal(api.shanghaiDay(new Date('2026-12-09T16:00:00Z')), '2026-12-10')
  assert.deepEqual(api.reconciliationDateRange('yesterday', new Date('2026-01-01T10:00:00Z')), {
    start: '2025-12-31',
    end: '2025-12-31',
  })
  assert.deepEqual(api.reconciliationDateRange('week', new Date('2026-12-10T01:00:00Z')), {
    start: '2026-12-04',
    end: '2026-12-10',
  })
})
test('reject invalid, reversed and future date ranges', () => {
  assert.equal(api.validReconciliationRange('2026-02-30', '2026-03-01', '2026-12-10'), false)
  assert.equal(api.validReconciliationRange('2026-12-10', '2026-12-09', '2026-12-10'), false)
  assert.equal(api.validReconciliationRange('2026-12-10', '2026-12-11', '2026-12-10'), false)
  assert.equal(api.validReconciliationRange('2024-02-29', '2024-02-29', '2026-12-10'), true)
})
test('workspace drafts are isolated and defaults are independent', () => {
  assert.notEqual(
    api.reconciliationDraftKey('workspace-a'),
    api.reconciliationDraftKey('workspace-b'),
  )
  const first = api.defaultReconciliationDraft()
  first.syncMinutes = 30
  assert.equal(api.defaultReconciliationDraft().syncMinutes, 10)
})
test('draft roundtrip only retains known, valid settings', () => {
  const settings = {
    ...api.defaultReconciliationDraft(),
    syncMinutes: 30,
    apiKey: 'must-not-retain',
  }
  const parsed = api.parseReconciliationDraft(JSON.stringify({ version: 2, settings }))
  assert.equal(parsed.syncMinutes, 30)
  assert.equal('apiKey' in parsed, false)
  assert.throws(() => api.parseReconciliationDraft('{broken'))
  assert.throws(() => api.parseReconciliationDraft(JSON.stringify({ version: 9, settings })))
})
test('reject impossible time, fractional or missing values and insufficient retention', () => {
  const base = api.defaultReconciliationDraft()
  for (const change of [
    { dailyTime: '25:00' },
    { syncMinutes: 0 },
    { concurrency: 1.5 },
    { accountScope: 'all_groups' },
    { retentionDays: 1 },
    { historyDays: 100 },
    { batchSize: null },
  ]) {
    assert.equal(api.validReconciliationDraft({ ...base, ...change }), false)
  }
})
test('unknown and array route tabs do not activate a report', () => {
  assert.equal(api.isReconciliationTab('models'), true)
  assert.equal(api.isReconciliationTab(['models']), false)
  assert.equal(api.isReconciliationTab('__proto__'), false)
})

test('legacy group-scope drafts become schedulable API Key accounts without losing timing preferences', () => {
  for (const scheduledOnly of [true, false]) {
    const settings = { ...api.defaultReconciliationDraft(), scheduledOnly, syncMinutes: 30 }
    delete settings.accountScope
    const parsed = api.parseReconciliationDraft(JSON.stringify({ version: 1, settings }))
    assert.equal(parsed.accountScope, 'schedulable_api_keys')
    assert.equal(parsed.syncMinutes, 30)
    assert.equal('scheduledOnly' in parsed, false)
  }
})
test('legacy report links resolve to account and upstream pages', () => {
  assert.equal(api.resolveReconciliationTab('groups'), 'accounts')
  assert.equal(api.resolveReconciliationTab('channels'), 'upstreams')
  assert.equal(api.resolveReconciliationTab('accounts'), 'accounts')
  assert.equal(api.resolveReconciliationTab(['groups']), 'overview')
})
