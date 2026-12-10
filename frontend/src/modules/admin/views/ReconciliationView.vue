<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import {
  ArrowDownToLine,
  ArrowRight,
  CalendarDays,
  CheckCheck,
  Clock3,
  Database,
  FileSearch,
  Filter,
  Info,
  ReceiptText,
  Search,
  Settings2,
  ShieldCheck,
  TrendingUp,
} from 'lucide-vue-next'
import { useAdminAccounts } from '../composables/useAdminAccounts'
import {
  defaultReconciliationDraft,
  resolveReconciliationTab,
  numericDraftFields,
  parseReconciliationDraft,
  reconciliationDateRange,
  reconciliationDraftKey,
  reconciliationTabs,
  shanghaiDay,
  validReconciliationDraft,
  validReconciliationRange,
  type DatePreset,
  type ReconciliationTab,
} from '../utils/reconciliation'

const route = useRoute()
const router = useRouter()
const { t } = useI18n()
const { currentAccount } = useAdminAccounts()
const p = 'admin.reconciliation'
const activeTab = computed<ReconciliationTab>(() => resolveReconciliationTab(route.query.tab))
const preset = ref<DatePreset>('yesterday')
const range = reactive(reconciliationDateRange('yesterday'))
const today = ref(shanghaiDay())
const validRange = computed(() => validReconciliationRange(range.start, range.end, today.value))
const search = ref('')
const status = ref('all')
const onlyLoss = ref(false)
const issueType = ref('all')
const draft = reactive(defaultReconciliationDraft())
const draftMessage = ref('')
const draftError = ref(false)
const workspaceId = computed(() => currentAccount.value?.id ?? '')
const periods = ['today', 'yesterday', 'week', 'month', 'custom'] as const
const issueTypes = ['missingCharge', 'duplicate', 'retryCost', 'pricing'] as const
const metrics = [
  'revenue',
  'accountCost',
  'profit',
  'margin',
  'requests',
  'sourceCoverage',
] as const
const columnsByTab = {
  accounts: [
    'account',
    'group',
    'status',
    'multiplier',
    'requests',
    'revenue',
    'cost',
    'profit',
    'margin',
    'reconciled',
    'action',
  ],
  models: [
    'model',
    'tier',
    'requests',
    'tokens',
    'cache',
    'revenue',
    'cost',
    'profit',
    'margin',
    'action',
  ],
  customers: [
    'customer',
    'requests',
    'revenue',
    'cost',
    'profit',
    'margin',
    'reconciled',
    'action',
  ],
  upstreams: [
    'site',
    'platform',
    'accounts',
    'requests',
    'cost',
    'actual',
    'difference',
    'reconciled',
    'action',
  ],
  exceptions: [
    'time',
    'issue',
    'account',
    'group',
    'customer',
    'model',
    'request',
    'difference',
    'reconciled',
    'action',
  ],
} as const
const tableTab = computed(() =>
  activeTab.value in columnsByTab ? (activeTab.value as keyof typeof columnsByTab) : 'accounts',
)
const columns = computed(() => columnsByTab[tableTab.value])
const tableHint = computed(
  () =>
    ({
      accounts: 'accountHint',
      models: 'modelHint',
      customers: 'customerHint',
      upstreams: 'upstreamHint',
      exceptions: 'exceptionHint',
    })[tableTab.value],
)
const reportFields = ['historyDays'] as const
const syncFields = numericDraftFields.filter((key) => key !== 'historyDays')

function changePeriod(value: DatePreset) {
  preset.value = value
  today.value = shanghaiDay()
  if (value !== 'custom') Object.assign(range, reconciliationDateRange(value))
}
function setTab(tab: ReconciliationTab) {
  void router.replace({ query: { ...route.query, tab } })
}
watch(
  workspaceId,
  (id) => {
    Object.assign(draft, defaultReconciliationDraft())
    draftMessage.value = ''
    draftError.value = false
    if (!id) return
    try {
      Object.assign(
        draft,
        parseReconciliationDraft(localStorage.getItem(reconciliationDraftKey(id))),
      )
    } catch {
      draftError.value = true
      draftMessage.value = 'loadedInvalid'
    }
  },
  { immediate: true },
)

function saveDraft() {
  draftError.value = false
  if (!validReconciliationDraft(draft)) {
    draftMessage.value = 'invalidDraft'
    draftError.value = true
    return
  }
  if (!workspaceId.value) return
  try {
    localStorage.setItem(
      reconciliationDraftKey(workspaceId.value),
      JSON.stringify({ version: 2, settings: { ...draft } }),
    )
    draftMessage.value = 'saved'
  } catch {
    draftMessage.value = 'storageError'
    draftError.value = true
  }
}
function resetDraft() {
  Object.assign(draft, defaultReconciliationDraft())
  draftMessage.value = 'reset'
  draftError.value = false
}
</script>

<template>
  <div class="reconciliation" data-testid="reconciliation-page">
    <header class="report-heading">
      <div>
        <h1>{{ t(`${p}.title`) }}</h1>
        <p class="subtext">{{ t(`${p}.subtitle`) }}</p>
      </div>
      <div class="heading-actions">
        <span class="pending-label"><span aria-hidden="true" />{{ t(`${p}.pending`) }}</span>
        <button class="button secondary" type="button" :title="t(`${p}.exportHint`)" disabled>
          <ArrowDownToLine :size="15" aria-hidden="true" />{{ t(`${p}.export`) }}
        </button>
      </div>
    </header>

    <nav class="report-tabs" :aria-label="t('admin.menu.reconciliation')">
      <RouterLink
        v-for="tab in reconciliationTabs"
        :key="tab"
        :to="{ query: { ...route.query, tab } }"
        replace
        :aria-current="activeTab === tab ? 'page' : undefined"
        :class="{ selected: activeTab === tab }"
        :data-tab="tab"
        >{{ t(`${p}.tabs.${tab}`) }}</RouterLink
      >
    </nav>

    <section v-if="activeTab !== 'settings'" class="report-filters" :aria-label="t(`${p}.from`)">
      <div class="periods">
        <button
          v-for="period in periods"
          :key="period"
          type="button"
          :aria-pressed="preset === period"
          :class="{ chosen: preset === period }"
          @click="changePeriod(period)"
        >
          {{ t(`${p}.periods.${period}`) }}
        </button>
      </div>
      <div class="date-fields">
        <CalendarDays :size="16" aria-hidden="true" />
        <input
          v-model="range.start"
          type="date"
          :max="today"
          :aria-label="t(`${p}.from`)"
          :aria-invalid="!validRange"
          :aria-describedby="!validRange ? 'report-date-error' : undefined"
          @input="preset = 'custom'"
        />
        <span aria-hidden="true">—</span>
        <input
          v-model="range.end"
          type="date"
          :min="range.start"
          :max="today"
          :aria-label="t(`${p}.to`)"
          :aria-invalid="!validRange"
          :aria-describedby="!validRange ? 'report-date-error' : undefined"
          @input="preset = 'custom'"
        />
        <span class="zone">{{ t(`${p}.timezone`) }}</span>
      </div>
      <div class="scope-field" :aria-label="t(`${p}.scope`)">
        <Filter :size="15" aria-hidden="true" />
        <span>{{ t(`${p}.scope`) }}</span>
        <strong class="scope-value">{{ t(`${p}.scheduled`) }}</strong>
      </div>
      <p v-if="!validRange" id="report-date-error" class="field-error" role="alert">
        {{ t(`${p}.invalidDates`) }}
      </p>
    </section>

    <div class="connection-notice" role="status">
      <Info :size="17" class="shrink-0" aria-hidden="true" />
      <p>{{ t(`${p}.pendingHint`) }}</p>
      <button
        v-if="activeTab !== 'settings'"
        class="text-button"
        type="button"
        @click="setTab('settings')"
      >
        {{ t(`${p}.configure`) }}<ArrowRight :size="14" aria-hidden="true" />
      </button>
    </div>

    <template v-if="activeTab === 'overview'">
      <section class="metric-strip" :aria-label="t(`${p}.tabs.overview`)">
        <div
          v-for="metric in metrics"
          :key="metric"
          class="metric"
          :class="{ 'profit-metric': metric === 'profit' }"
        >
          <div class="metric-name">
            {{ t(`${p}.${metric}`)
            }}<TrendingUp v-if="metric === 'profit'" :size="15" aria-hidden="true" />
          </div>
          <div class="metric-value" :aria-label="t(`${p}.unknown`)">—</div>
          <p>{{ t(`${p}.${metric === 'accountCost' ? 'costHint' : 'unknown'}`) }}</p>
        </div>
      </section>
      <div class="overview-grid">
        <section class="panel trend-panel">
          <div class="panel-heading">
            <h2>{{ t(`${p}.trend`) }}</h2>
            <span class="quiet-label">{{ range.start }} — {{ range.end }}</span>
          </div>
          <div class="chart-legend">
            <span><i class="revenue-dot" />{{ t(`${p}.revenue`) }}</span
            ><span><i class="cost-dot" />{{ t(`${p}.accountCost`) }}</span
            ><span><i class="profit-dot" />{{ t(`${p}.profit`) }}</span>
          </div>
          <div class="trend-empty">
            <div class="chart-grid" aria-hidden="true"><span /><span /><span /><span /></div>
            <div class="empty-content">
              <TrendingUp :size="28" class="empty-icon" aria-hidden="true" />
              <h3>{{ t(`${p}.trendEmpty`) }}</h3>
              <p>{{ t(`${p}.trendHint`) }}</p>
            </div>
          </div>
        </section>
        <section class="panel sources-panel">
          <div class="panel-heading">
            <h2>{{ t(`${p}.billingSources`) }}</h2>
            <Database :size="17" aria-hidden="true" />
          </div>
          <div
            v-for="source in ['clientSource', 'upstreamSource']"
            :key="source"
            class="source-item"
          >
            <div class="source-icon"><ReceiptText :size="19" aria-hidden="true" /></div>
            <div>
              <h3>{{ t(`${p}.${source}`) }}</h3>
              <p>{{ t(`${p}.${source}Hint`) }}</p>
              <span class="source-status">{{ t(`${p}.sourcePending`) }}</span>
            </div>
          </div>
          <div class="source-sync">
            <span>{{ t(`${p}.lastSync`) }}</span
            ><span>—</span>
          </div>
          <RouterLink class="text-button source-link" to="/admin/upstream"
            >{{ t(`${p}.upstreamManage`) }}<ArrowRight :size="14" aria-hidden="true"
          /></RouterLink>
        </section>
      </div>
      <section class="panel">
        <div class="panel-heading">
          <h2>{{ t(`${p}.profitByAccount`) }}</h2>
          <button class="text-button" type="button" @click="setTab('accounts')">
            {{ t(`${p}.viewAccounts`) }}<ArrowRight :size="14" aria-hidden="true" />
          </button>
        </div>
        <div class="table-scroll">
          <table>
            <thead>
              <tr>
                <th
                  v-for="column in [
                    'account',
                    'group',
                    'status',
                    'requests',
                    'revenue',
                    'cost',
                    'profit',
                    'margin',
                    'reconciled',
                  ]"
                  :key="column"
                  scope="col"
                >
                  {{ t(`${p}.columns.${column}`) }}
                </th>
              </tr>
            </thead>
            <tbody>
              <tr>
                <td colspan="9">
                  <div class="compact-empty">
                    <FileSearch :size="22" aria-hidden="true" /><span>{{ t(`${p}.noData`) }}</span>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </template>

    <template v-else-if="activeTab !== 'settings'">
      <section
        v-if="activeTab === 'exceptions'"
        class="exception-grid"
        :aria-label="t(`${p}.exceptionSummary`)"
      >
        <div v-for="issue in issueTypes" :key="issue" class="exception-stat">
          <span>{{ t(`${p}.${issue}`) }}</span
          ><strong>—</strong><small>{{ t(`${p}.exceptionNote`) }}</small>
        </div>
      </section>
      <section class="panel detail-panel">
        <div class="panel-heading detail-heading">
          <div>
            <h2>{{ t(`${p}.tabs.${activeTab}`) }}</h2>
            <p class="subtext">{{ t(`${p}.${tableHint}`) }}</p>
          </div>
          <span class="quiet-label">{{ t(`${p}.pendingCount`) }}</span>
        </div>
        <div class="table-filters">
          <label class="search-field"
            ><Search :size="16" aria-hidden="true" /><input
              v-model="search"
              type="search"
              :placeholder="t(`${p}.search`)"
              :aria-label="t(`${p}.search`)"
          /></label>
          <select v-if="activeTab !== 'accounts'" disabled :aria-label="t(`${p}.accountPending`)">
            <option>{{ t(`${p}.accountPending`) }}</option>
          </select>
          <select disabled :aria-label="t(`${p}.groupPending`)">
            <option>{{ t(`${p}.groupPending`) }}</option>
          </select>
          <select
            v-if="activeTab !== 'accounts' && activeTab !== 'models'"
            disabled
            :aria-label="t(`${p}.modelPending`)"
          >
            <option>{{ t(`${p}.modelPending`) }}</option>
          </select>
          <select
            v-if="activeTab === 'exceptions'"
            v-model="issueType"
            :aria-label="t(`${p}.exceptionType`)"
          >
            <option value="all">{{ t(`${p}.allTypes`) }}</option>
            <option v-for="issue in issueTypes" :key="issue" :value="issue">
              {{ t(`${p}.${issue}`) }}
            </option>
          </select>
          <select v-model="status" :aria-label="t(`${p}.filterStatus`)">
            <option value="all">{{ t(`${p}.allStatuses`) }}</option>
            <option
              v-for="item in ['matched', 'unmatched', 'different', 'incomplete']"
              :key="item"
              :value="item"
            >
              {{ t(`${p}.${item}`) }}
            </option>
          </select>
          <label v-if="activeTab !== 'exceptions' && activeTab !== 'upstreams'" class="check-field"
            ><input v-model="onlyLoss" type="checkbox" />{{ t(`${p}.onlyLoss`) }}</label
          >
        </div>
        <div class="table-scroll">
          <table>
            <thead>
              <tr>
                <th v-for="column in columns" :key="column" scope="col">
                  {{ t(`${p}.columns.${column}`) }}
                </th>
              </tr>
            </thead>
            <tbody>
              <tr>
                <td :colspan="columns.length">
                  <div class="table-empty">
                    <FileSearch :size="32" class="empty-icon" aria-hidden="true" />
                    <h3>
                      {{ t(`${p}.${activeTab === 'exceptions' ? 'noExceptions' : 'noData'}`) }}
                    </h3>
                    <p>{{ t(`${p}.noDataHint`) }}</p>
                    <button class="button secondary" type="button" @click="setTab('settings')">
                      <Settings2 :size="15" aria-hidden="true" />{{ t(`${p}.configure`) }}
                    </button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div class="table-footer">
          <span>{{ t(`${p}.currency`) }}</span>
          <nav :aria-label="t(`${p}.pageLabel`)">
            <button class="button secondary" type="button" disabled>{{ t(`${p}.previous`) }}</button
            ><button class="button secondary" type="button" disabled>{{ t(`${p}.next`) }}</button>
          </nav>
        </div>
      </section>
    </template>

    <template v-else>
      <form class="settings-form" @submit.prevent="saveDraft">
        <section class="panel cost-rule">
          <div class="rule-icon"><ShieldCheck :size="23" aria-hidden="true" /></div>
          <div>
            <h2>{{ t(`${p}.costRule`) }}</h2>
            <div class="cost-source">
              <span>{{ t(`${p}.costSourceLabel`) }}</span
              ><strong>{{ t(`${p}.costSourceValue`) }}</strong>
            </div>
            <p>{{ t(`${p}.costRuleHint`) }}</p>
            <p>{{ t(`${p}.tierHint`) }}</p>
          </div>
        </section>
        <div class="settings-grid">
          <section class="panel settings-panel">
            <div class="panel-heading">
              <h2>{{ t(`${p}.reportSettings`) }}</h2>
              <CalendarDays :size="18" aria-hidden="true" />
            </div>
            <div class="form-fields">
              <label
                >{{ t(`${p}.scope`)
                }}<input type="text" :value="t(`${p}.scheduled`)" readonly aria-readonly="true" />
                <small>{{ t(`${p}.scopeHint`) }}</small></label
              >
              <label
                >{{ t(`${p}.dailyTime`)
                }}<input v-model="draft.dailyTime" type="time" required /><small>{{
                  t(`${p}.dailyHint`)
                }}</small></label
              >
              <label v-for="field in reportFields" :key="field"
                >{{ t(`${p}.${field}`)
                }}<input
                  v-model.number="draft[field]"
                  type="number"
                  min="1"
                  step="1"
                  required
                  :name="field"
              /></label>
            </div>
          </section>
          <section class="panel settings-panel">
            <div class="panel-heading">
              <h2>{{ t(`${p}.syncSettings`) }}</h2>
              <Clock3 :size="18" aria-hidden="true" />
            </div>
            <div class="form-fields two-column">
              <label v-for="field in syncFields" :key="field"
                >{{ t(`${p}.${field}`)
                }}<input
                  v-model.number="draft[field]"
                  type="number"
                  min="1"
                  step="1"
                  required
                  :name="field"
              /></label>
            </div>
          </section>
        </div>
        <div class="draft-actions">
          <div>
            <p class="subtext">{{ t(`${p}.draftNotice`) }}</p>
            <p
              v-if="draftMessage"
              class="draft-message"
              :class="{ 'field-error': draftError }"
              role="status"
            >
              <CheckCheck v-if="!draftError" :size="15" aria-hidden="true" />{{
                t(`${p}.${draftMessage}`)
              }}
            </p>
          </div>
          <div class="heading-actions">
            <button type="button" class="button secondary" @click="resetDraft">
              {{ t(`${p}.resetDraft`) }}</button
            ><button type="submit" class="button primary" :disabled="!workspaceId">
              {{ t(`${p}.saveDraft`) }}
            </button>
          </div>
        </div>
      </form>
      <section class="panel">
        <div class="panel-heading">
          <h2>{{ t(`${p}.syncState`) }}</h2>
          <span class="pending-label">{{ t(`${p}.pending`) }}</span>
        </div>
        <div class="sync-empty">
          <Database :size="25" class="empty-icon" aria-hidden="true" />
          <div>
            <h3>{{ t(`${p}.emptySync`) }}</h3>
            <p class="subtext">{{ t(`${p}.emptySyncHint`) }}</p>
          </div>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.reconciliation {
  @apply mx-auto max-w-[1600px] space-y-5 pb-8 text-foreground;
}
.report-heading {
  @apply flex flex-wrap items-center justify-between gap-4;
}
h1 {
  @apply text-xl font-semibold tracking-tight sm:text-2xl;
}
h2 {
  @apply text-sm font-semibold sm:text-base;
}
h3 {
  @apply text-sm font-medium;
}
.subtext {
  @apply mt-1.5 text-xs leading-relaxed text-muted-foreground sm:text-sm;
}
.heading-actions {
  @apply flex flex-wrap items-center gap-3;
}
.button {
  @apply inline-flex min-h-9 items-center justify-center gap-2 rounded-md px-3 py-2 text-xs font-medium transition-colors sm:text-sm;
}
.button:disabled {
  @apply cursor-not-allowed opacity-50;
}
.secondary {
  @apply border border-border bg-card hover:bg-surface-line disabled:hover:bg-card;
}
.primary {
  @apply bg-primary text-primary-foreground hover:opacity-90;
}
button:focus-visible,
a:focus-visible,
input:focus-visible,
select:focus-visible {
  @apply outline-none ring-2 ring-primary ring-offset-2 ring-offset-background;
}
.pending-label {
  @apply inline-flex items-center gap-2 text-xs text-muted-foreground;
}
.pending-label > span {
  @apply h-1.5 w-1.5 rounded-full bg-amber-500;
}
.report-tabs {
  @apply flex gap-6 overflow-x-auto border-b border-border;
  scrollbar-width: thin;
}
.report-tabs a {
  @apply inline-flex min-h-11 shrink-0 items-center border-b-2 border-transparent px-1 py-3 text-sm text-muted-foreground transition-colors hover:text-foreground;
}
.report-tabs a.selected {
  @apply border-primary font-semibold text-primary;
}
.report-filters {
  @apply flex flex-wrap items-center gap-3;
}
.periods {
  @apply flex max-w-full overflow-x-auto rounded-md border border-border bg-card p-1;
}
.periods button {
  @apply min-h-8 shrink-0 rounded px-3 text-xs text-muted-foreground transition-colors hover:text-foreground;
}
.periods button.chosen {
  @apply bg-primary/10 font-medium text-primary;
}
.date-fields {
  @apply flex flex-wrap items-center gap-2 text-muted-foreground;
}
input:not([type='checkbox']),
select {
  @apply min-h-9 rounded-md border border-border bg-card px-3 py-2 text-sm text-foreground;
  color-scheme: light dark;
}
input[type='date'] {
  @apply w-[144px] px-2 text-xs;
}
.zone {
  @apply text-xs;
}
.scope-field {
  @apply flex flex-wrap items-center gap-2 text-muted-foreground;
}
.scope-field .scope-value {
  @apply min-w-0 rounded-md border border-border bg-card px-3 py-2 text-xs font-normal text-foreground;
}
.field-error {
  @apply w-full text-xs text-red-600 dark:text-red-400;
}
.connection-notice {
  @apply flex flex-wrap items-center gap-2.5 rounded-lg border border-primary/15 bg-primary/5 px-4 py-3 text-primary;
}
.connection-notice p {
  @apply flex-1 text-xs leading-relaxed sm:text-sm;
  min-width: 180px;
}
.text-button {
  @apply inline-flex min-h-8 items-center gap-1.5 text-xs font-medium text-primary transition-opacity hover:opacity-75;
}
.metric-strip {
  @apply grid grid-cols-2 overflow-hidden rounded-lg border border-border bg-card lg:grid-cols-3 xl:grid-cols-6;
}
.metric {
  @apply border-b border-r border-border/60 p-4 last:border-r-0 sm:p-5 xl:border-b-0;
}
.metric-name {
  @apply flex items-center justify-between gap-2 text-xs text-muted-foreground;
}
.metric-value {
  @apply my-3 text-3xl font-semibold leading-none tabular-nums;
}
.metric p {
  @apply text-[11px] leading-relaxed text-muted-foreground;
}
.profit-metric {
  @apply bg-primary/[0.04];
}
.profit-metric .metric-name {
  @apply text-primary;
}
.overview-grid {
  @apply grid grid-cols-1 gap-5 lg:grid-cols-[minmax(0,1.8fr)_minmax(300px,1fr)];
}
.panel {
  @apply min-w-0 overflow-hidden rounded-lg border border-border bg-card;
}
.panel-heading {
  @apply flex flex-wrap items-center justify-between gap-3 px-4 py-4 sm:px-5;
}
.quiet-label {
  @apply text-xs text-muted-foreground;
}
.chart-legend {
  @apply flex flex-wrap gap-5 px-5 text-xs text-muted-foreground;
}
.chart-legend span {
  @apply inline-flex items-center gap-1.5;
}
.chart-legend i {
  @apply inline-block h-2 w-2 rounded-full;
}
.revenue-dot {
  @apply bg-primary;
}
.cost-dot {
  @apply bg-slate-400;
}
.profit-dot {
  @apply bg-emerald-500;
}
.trend-empty {
  @apply relative mx-5 flex min-h-[240px] items-center justify-center text-center;
}
.chart-grid {
  @apply pointer-events-none absolute inset-x-0 inset-y-7 flex flex-col justify-between;
}
.chart-grid span {
  @apply border-t border-dashed border-border/70;
}
.empty-content {
  @apply relative bg-card px-5 py-3;
}
.empty-icon {
  @apply text-muted-foreground/60;
}
.empty-content .empty-icon {
  @apply mx-auto mb-3;
}
.empty-content p {
  @apply mt-2 max-w-sm text-xs leading-relaxed text-muted-foreground;
}
.source-item {
  @apply flex gap-3 border-t border-border/60 px-5 py-4;
}
.source-icon {
  @apply flex h-9 w-9 shrink-0 items-center justify-center rounded-lg bg-primary/5 text-primary;
}
.source-item p {
  @apply mt-1 text-xs leading-relaxed text-muted-foreground;
}
.source-status {
  @apply mt-2 inline-block text-[11px] text-muted-foreground;
}
.source-sync {
  @apply mx-5 flex items-center justify-between border-t border-border/60 py-3 text-xs text-muted-foreground;
}
.source-link {
  @apply mx-5 mb-3;
}
.table-scroll {
  @apply w-full overflow-x-auto;
}
table {
  @apply w-full border-collapse text-left text-xs;
  min-width: 780px;
}
th {
  @apply whitespace-nowrap border-y border-border/70 bg-surface-line/35 px-4 py-3 font-medium text-muted-foreground;
}
td {
  @apply px-4 py-3;
}
.compact-empty {
  @apply flex min-h-28 items-center justify-center gap-3 text-muted-foreground;
}
.table-filters {
  @apply flex flex-wrap items-center gap-3 border-t border-border/60 px-4 py-4 sm:px-5;
}
.search-field {
  @apply flex min-w-48 flex-1 items-center gap-2 rounded-md border border-border bg-card pl-3 text-muted-foreground;
}
.search-field input {
  @apply w-full min-w-0 border-0 bg-transparent px-0 pr-3;
}
.table-filters select {
  @apply max-w-full text-xs;
}
select:disabled {
  @apply cursor-not-allowed text-muted-foreground opacity-60;
}
.check-field {
  @apply flex items-center gap-2 whitespace-nowrap text-xs text-muted-foreground;
}
input[type='checkbox'] {
  @apply h-4 w-4 accent-primary;
}
.table-empty {
  @apply flex min-h-72 flex-col items-center justify-center gap-3 text-center;
}
.table-empty p {
  @apply max-w-md text-xs leading-relaxed text-muted-foreground;
}
.table-empty .button {
  @apply mt-1;
}
.table-footer {
  @apply flex flex-wrap items-center justify-between gap-3 border-t border-border/60 px-5 py-3 text-xs text-muted-foreground;
}
.table-footer nav {
  @apply flex gap-2;
}
.exception-grid {
  @apply grid grid-cols-2 gap-3 lg:grid-cols-4;
}
.exception-stat {
  @apply flex flex-col gap-2 rounded-lg border border-border bg-card p-4;
}
.exception-stat > span {
  @apply text-xs text-muted-foreground;
}
.exception-stat strong {
  @apply text-2xl font-semibold;
}
.exception-stat small {
  @apply text-[11px] text-muted-foreground;
}
.settings-form {
  @apply space-y-5;
}
.cost-rule {
  @apply flex items-start gap-4 p-5;
}
.rule-icon {
  @apply flex h-11 w-11 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary;
}
.cost-source {
  @apply my-3 flex flex-wrap gap-x-4 gap-y-2 text-sm;
}
.cost-source > span {
  @apply text-muted-foreground;
}
.cost-source strong {
  @apply font-medium;
}
.cost-rule p {
  @apply mt-1.5 text-xs leading-relaxed text-muted-foreground;
}
.settings-grid {
  @apply grid gap-5 lg:grid-cols-2;
}
.settings-panel .panel-heading {
  @apply border-b border-border/60;
}
.form-fields {
  @apply grid gap-5 p-5;
}
.form-fields.two-column {
  @apply sm:grid-cols-2;
}
.form-fields label {
  @apply flex min-w-0 flex-col gap-2 text-sm;
}
.form-fields small {
  @apply text-xs text-muted-foreground;
}
.form-fields input,
.form-fields select {
  @apply w-full;
}
.draft-actions {
  @apply flex flex-wrap items-center justify-between gap-4;
}
.draft-actions > div:first-child {
  @apply min-w-0 flex-1;
}
.draft-message {
  @apply mt-2 flex items-center gap-1.5 text-xs text-primary;
}
.draft-message.field-error {
  @apply text-red-600 dark:text-red-400;
}
.sync-empty {
  @apply flex items-center gap-4 border-t border-border/60 px-5 py-7;
}
@media (max-width: 639px) {
  .heading-actions {
    @apply gap-2;
  }
  .date-fields {
    @apply w-full;
  }
  .date-fields input {
    width: calc((100% - 56px) / 2);
    min-width: 115px;
  }
  .zone {
    @apply pl-6;
  }
  .scope-field {
    @apply w-full;
  }
  .scope-field .scope-value {
    @apply flex-1;
  }
  .report-tabs {
    @apply gap-5;
  }
  .table-empty {
    align-items: flex-start;
    text-align: left;
    max-width: calc(100vw - 72px);
  }
  .compact-empty {
    justify-content: flex-start;
  }
  .draft-actions {
    @apply items-stretch;
  }
  .draft-actions > div:first-child {
    @apply flex-auto;
  }
  .draft-actions .heading-actions {
    @apply w-full;
  }
  .draft-actions .button {
    @apply flex-1;
  }
}
@media (prefers-reduced-motion: reduce) {
  *,
  *::before,
  *::after {
    transition: none !important;
  }
}
</style>
