<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import {
  ArrowDownToLine,
  ArrowRight,
  CalendarDays,
  Database,
  FileSearch,
  Filter,
  Info,
  RefreshCw,
  Search,
  Settings2,
  ShieldCheck,
  X,
} from 'lucide-vue-next'
import { useAdminAccounts } from '../composables/useAdminAccounts'
import DashboardEChart from '../components/dashboard/DashboardEChart.vue'
import {
  billingRequest,
  exportBilling,
  type BillingKey,
  type BillingReport,
  type ReconciliationAccount,
  type ReconciliationSettings,
  type ReconciliationState,
  type ReportRow,
} from '../api/reconciliation'
import {
  defaultReconciliationDraft,
  reconciliationDateRange,
  reconciliationTabs,
  resolveReconciliationTab,
  shanghaiDay,
  validReconciliationRange,
  type DatePreset,
  type ReconciliationTab,
} from '../utils/reconciliation'

const route = useRoute()
const router = useRouter()
const { t, locale } = useI18n()
const { currentAccount } = useAdminAccounts()
const p = 'admin.reconciliation'
const workspaceId = computed(() => currentAccount.value?.id ?? '')
const activeTab = computed(() => resolveReconciliationTab(route.query.tab))
const range = reactive(reconciliationDateRange('yesterday'))
const preset = ref<DatePreset>('yesterday')
const today = ref(shanghaiDay())
const search = ref('')
const model = ref('')
const accountId = ref('')
const status = ref('')
const onlyLoss = ref(false)
const page = ref(1)
const validRange = computed(() => validReconciliationRange(range.start, range.end, today.value))
const state = ref<ReconciliationState | null>(null)
const report = ref<BillingReport | null>(null)
const error = ref('')
const message = ref('')
const loading = ref(false)
const busy = ref(false)
const editingSettings = ref(false)
const settings = reactive<ReconciliationSettings>({
  ...defaultReconciliationDraft(),
  enabled: false,
  roundSeconds: 60,
  maxPages: 120,
  tolerance: '0.000001',
  queryTimeout: 30,
  batchSize: 100,
})
const numericFields = [
  'historyDays',
  'syncMinutes',
  'lookbackHours',
  'retentionDays',
  'concurrency',
  'batchSize',
  'queryTimeout',
  'roundSeconds',
  'maxPages',
] as const
const periods = ['today', 'yesterday', 'week', 'month', 'custom'] as const
const selectedBinding = ref<ReconciliationAccount | null>(null)
const bindSite = ref('')
const bindKey = ref('')
const bindConfirmed = ref(false)
const keys = ref<BillingKey[]>([])
const keyError = ref('')
const keysLoading = ref(false)
const detail = ref<ReportRow | null>(null)
const details = ref<BillingReport | null>(null)
const detailPage = ref(1)
const detailError = ref('')
const detailLoading = ref(false)
let reportController: AbortController | undefined
let stateController: AbortController | undefined
let detailController: AbortController | undefined
let keyController: AbortController | undefined
let debounce: ReturnType<typeof setTimeout> | undefined
let poll: ReturnType<typeof setInterval> | undefined
const eligible = computed(() => state.value?.accounts.filter((a) => a.eligible) ?? [])
const accountMap = computed(() => new Map(state.value?.accounts.map((a) => [a.id, a]) ?? []))
const siteMap = computed(() => new Map(state.value?.sites.map((s) => [s.id, s]) ?? []))
const isComplete = computed(() =>
  Boolean(
    report.value?.coverage.tasks &&
      report.value.coverage.tasks === report.value.coverage.completed &&
      !report.value.coverage.unboundAccounts,
  ),
)
const format = (value: unknown, digits = 6) =>
  value === null || value === undefined || value === ''
    ? '—'
    : Number(value).toLocaleString(locale.value, { maximumFractionDigits: digits })
const time = (value: unknown) =>
  value
    ? new Date(String(value)).toLocaleString(locale.value, {
        timeZone: 'Asia/Shanghai',
        hour12: false,
      })
    : '—'
const statusLabel = (value: unknown) =>
  typeof value === 'string' && value ? t(`${p}.${value}`) : '—'
const columns = computed(
  () =>
    ({
      overview: ['name', 'groups', 'requests', 'revenue', 'cost', 'profit', 'margin', 'matched'],
      accounts: [
        'name',
        'groups',
        'multiplier',
        'requests',
        'revenue',
        'cost',
        'profit',
        'margin',
        'matched',
      ],
      models: [
        'name',
        'tier',
        'requests',
        'input',
        'output',
        'cache',
        'revenue',
        'cost',
        'profit',
        'margin',
      ],
      customers: ['name', 'requests', 'revenue', 'cost', 'profit', 'margin', 'matched'],
      upstreams: [
        'name',
        'keyName',
        'platform',
        'accounts',
        'requests',
        'cost',
        'upstreamCost',
        'difference',
        'status',
      ],
      exceptions: [
        'time',
        'name',
        'customer',
        'model',
        'requestId',
        'revenue',
        'cost',
        'upstreamCost',
        'difference',
        'status',
      ],
      settings: [],
    })[activeTab.value],
)
const columnLabel = (key: string) => {
  if (key === 'name')
    return activeTab.value === 'models'
      ? t(`${p}.columns.model`)
      : activeTab.value === 'customers'
        ? t(`${p}.columns.customer`)
        : activeTab.value === 'upstreams'
          ? t(`${p}.columns.site`)
          : t(`${p}.columns.account`)
  const names: Record<string, string> = {
    groups: 'columns.group',
    multiplier: 'columns.multiplier',
    requests: 'requests',
    revenue: 'revenue',
    cost: 'accountCost',
    profit: 'profit',
    margin: 'margin',
    matched: 'matched',
    tier: 'columns.tier',
    input: 'inputTokens',
    output: 'outputTokens',
    cache: 'cacheTokens',
    keyName: 'upstreamKey',
    platform: 'columns.platform',
    accounts: 'columns.accounts',
    upstreamCost: 'matchedCost',
    difference: 'difference',
    time: 'columns.time',
    customer: 'columns.customer',
    model: 'columns.model',
    requestId: 'columns.request',
    status: 'filterStatus',
  }
  return t(`${p}.${names[key] ?? key}`)
}
function value(row: ReportRow, key: string) {
  if (key === 'multiplier') return format(accountMap.value.get(String(row.id))?.multiplier, 4) + '×'
  if (key === 'time') return time(row[key])
  if (key === 'status') return statusLabel(row[key])
  if (
    ['name', 'groups', 'customer', 'model', 'requestId', 'keyName', 'platform', 'tier'].includes(
      key,
    )
  )
    return row[key] || '—'
  return format(row[key]) + (key === 'margin' && row[key] !== null ? '%' : '')
}
const chart = computed(() => ({
  tooltip: { trigger: 'axis' },
  legend: { data: [t(`${p}.revenue`), t(`${p}.accountCost`), t(`${p}.profit`)] },
  grid: { left: 64, right: 24, bottom: 36, top: 45 },
  xAxis: { type: 'category', data: report.value?.trend.map((d) => d.day) ?? [] },
  yAxis: { type: 'value' },
  series: ['revenue', 'cost', 'profit'].map((key, i) => ({
    name: [t(`${p}.revenue`), t(`${p}.accountCost`), t(`${p}.profit`)][i],
    type: 'line',
    showSymbol: false,
    connectNulls: false,
    data:
      report.value?.trend.map((d) =>
        d[key as 'revenue' | 'cost' | 'profit'] === null
          ? null
          : Number(d[key as 'revenue' | 'cost' | 'profit']),
      ) ?? [],
    itemStyle: { color: ['#2563eb', '#94a3b8', '#10b981'][i] },
  })),
}))
const metrics = computed(() => [
  { label: 'revenue', value: format(report.value?.summary.revenue) },
  { label: 'accountCost', value: format(report.value?.summary.cost) },
  { label: 'profit', value: format(report.value?.summary.profit) },
  {
    label: 'margin',
    value:
      report.value?.summary.margin == null ? '—' : format(report.value.summary.margin, 2) + '%',
  },
  { label: 'requests', value: format(report.value?.summary.requests, 0) },
  {
    label: 'sourceCoverage',
    value: report.value?.coverage.tasks
      ? `${report.value.coverage.completed}/${report.value.coverage.tasks}`
      : '—',
  },
])
function query(tab = activeTab.value as string) {
  return new URLSearchParams({
    start: range.start,
    end: range.end,
    tab,
    search: search.value,
    accountId: accountId.value,
    model: model.value,
    status: status.value,
    onlyLoss: String(onlyLoss.value),
    page: String(page.value),
  })
}
function changePeriod(v: DatePreset) {
  preset.value = v
  today.value = shanghaiDay()
  if (v !== 'custom') Object.assign(range, reconciliationDateRange(v))
}
function setTab(v: ReconciliationTab) {
  void router.replace({ query: { ...route.query, tab: v } })
}
async function loadState(replaceSettings = false) {
  stateController?.abort()
  const controller = new AbortController()
  stateController = controller
  const ws = workspaceId.value
  try {
    const next = await billingRequest<ReconciliationState>('/state', { signal: controller.signal })
    if (controller.signal.aborted || workspaceId.value !== ws) return
    state.value = next
    if (replaceSettings || !editingSettings.value) Object.assign(settings, next.settings)
  } catch (e) {
    if (!controller.signal.aborted)
      error.value = e instanceof Error ? e.message : t(`${p}.refreshError`)
  }
}
async function loadReport() {
  if (!workspaceId.value || !validRange.value || activeTab.value === 'settings') return
  reportController?.abort()
  const controller = new AbortController()
  reportController = controller
  const ws = workspaceId.value
  loading.value = true
  try {
    const next = await billingRequest<BillingReport>('/report?' + query(), {
      signal: controller.signal,
    })
    if (!controller.signal.aborted && workspaceId.value === ws) {
      report.value = next
      error.value = ''
    }
  } catch (e) {
    if (!controller.signal.aborted)
      error.value = e instanceof Error ? e.message : t(`${p}.refreshError`)
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}
async function action(path: string, body?: unknown, method = 'POST') {
  if (busy.value) return
  busy.value = true
  error.value = ''
  message.value = ''
  try {
    await billingRequest(path, {
      method,
      body: body === undefined ? undefined : JSON.stringify(body),
    })
    await loadState()
    if (path === '/run') message.value = t(`${p}.queued`)
    await loadReport()
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Request failed'
  } finally {
    busy.value = false
  }
}
async function saveSettings() {
  await action('/settings', { ...settings }, 'PUT')
  if (!error.value) {
    editingSettings.value = false
    message.value = t(`${p}.savedServer`)
  }
}
function resetSettings() {
  Object.assign(settings, {
    ...defaultReconciliationDraft(),
    enabled: false,
    roundSeconds: 60,
    maxPages: 120,
    tolerance: '0.000001',
    batchSize: 100,
    queryTimeout: 30,
  })
  editingSettings.value = true
}
function openBinding(a: ReconciliationAccount) {
  selectedBinding.value = a
  keys.value = []
  bindSite.value = ''
  bindKey.value = ''
  bindConfirmed.value = false
  keyError.value = ''
  bindSite.value = a.siteId
}
watch(bindSite, async (id) => {
  keyController?.abort()
  const controller = new AbortController()
  keyController = controller
  keys.value = []
  bindKey.value = ''
  keyError.value = ''
  if (!id) return
  keysLoading.value = true
  try {
    const list = await billingRequest<BillingKey[]>('/keys?siteId=' + encodeURIComponent(id), {
      signal: controller.signal,
    })
    if (!controller.signal.aborted) {
      keys.value = list
      const old = selectedBinding.value
      if (old?.siteId === id && list.some((k) => k.id === old.keyId)) bindKey.value = old.keyId
    }
  } catch (e) {
    if (!controller.signal.aborted)
      keyError.value = e instanceof Error ? e.message : 'Request failed'
  } finally {
    if (!controller.signal.aborted) keysLoading.value = false
  }
})
async function bind() {
  if (!selectedBinding.value || !bindConfirmed.value) return
  await action(
    '/binding',
    {
      accountId: selectedBinding.value.id,
      siteId: bindSite.value,
      keyId: bindKey.value,
      confirmed: true,
    },
    'PUT',
  )
  if (!error.value) {
    message.value = t(`${p}.bindingSaved`)
    selectedBinding.value = null
  }
}
async function exportRows() {
  busy.value = true
  try {
    await exportBilling(query())
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Export failed'
  } finally {
    busy.value = false
  }
}
async function openDetails(row: ReportRow, reset = true) {
  if (reset) {
    detail.value = row
    detailPage.value = 1
    details.value = null
  }
  detailController?.abort()
  const controller = new AbortController()
  detailController = controller
  detailLoading.value = true
  detailError.value = ''
  const params = query('records')
  params.set('page', String(detailPage.value))
  params.set('status', '')
  params.set('onlyLoss', 'false')
  if (activeTab.value === 'models') {
    params.set('model', String(row.name))
    params.set('tier', String(row.tier || ''))
    params.set('search', '')
  } else if (activeTab.value === 'customers') {
    params.set('search', String(row.name))
  } else if (activeTab.value !== 'exceptions') {
    params.set('accountId', String(row.id))
  } else params.set('search', String(row.requestId))
  try {
    const data = await billingRequest<BillingReport>('/report?' + params, {
      signal: controller.signal,
    })
    if (!controller.signal.aborted) details.value = data
  } catch (e) {
    if (!controller.signal.aborted)
      detailError.value = e instanceof Error ? e.message : 'Request failed'
  } finally {
    if (!controller.signal.aborted) detailLoading.value = false
  }
}
function refreshAll() {
  void loadState()
  void loadReport()
}
function openDaily(day: string) {
  range.start = day.slice(0, 10)
  range.end = range.start
  preset.value = 'custom'
  setTab('overview')
}
function moveDetailPage(delta: number) {
  if (!detail.value) return
  detailPage.value += delta
  void openDetails(detail.value, false)
}
function closeDialogs() {
  selectedBinding.value = null
  detail.value = null
  keyController?.abort()
  detailController?.abort()
}
function keyboard(e: KeyboardEvent) {
  if (e.key === 'Escape') closeDialogs()
}
watch(
  [activeTab, () => range.start, () => range.end, search, model, accountId, status, onlyLoss],
  () => {
    page.value = 1
    if (debounce) clearTimeout(debounce)
    debounce = setTimeout(() => {
      debounce = undefined
      report.value = null
      void loadReport()
    }, 300)
  },
)
watch(page, () => {
  if (!debounce) void loadReport()
})
watch(
  workspaceId,
  () => {
    stateController?.abort()
    reportController?.abort()
    closeDialogs()
    state.value = null
    report.value = null
    editingSettings.value = false
    if (workspaceId.value) {
      void loadState(true)
      void loadReport()
    }
  },
  { immediate: true },
)
onMounted(() => {
  window.addEventListener('keydown', keyboard)
  poll = setInterval(() => {
    if (!document.hidden && workspaceId.value) {
      void loadState()
      void loadReport()
    }
  }, 30000)
})
onBeforeUnmount(() => {
  if (poll) clearInterval(poll)
  if (debounce) clearTimeout(debounce)
  stateController?.abort()
  reportController?.abort()
  closeDialogs()
  window.removeEventListener('keydown', keyboard)
})
</script>

<template>
  <div class="reconciliation" data-testid="reconciliation-page">
    <header class="report-heading">
      <div>
        <h1>{{ t(`${p}.title`) }}</h1>
        <p class="subtext">{{ t(`${p}.subtitle`) }}</p>
      </div>
      <div class="heading-actions">
        <span class="pending-label">{{
          t(`${p}.${state?.settings.enabled ? 'syncActive' : 'syncOff'}`)
        }}</span
        ><button class="button secondary" :disabled="busy || loading" @click="refreshAll">
          <RefreshCw :size="15" />{{ t(`${p}.refresh`) }}</button
        ><button
          class="button secondary"
          :disabled="busy || !report?.total"
          :title="t(`${p}.exportLimit`)"
          @click="exportRows"
        >
          <ArrowDownToLine :size="15" />{{ t(`${p}.export`) }}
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
    <div v-if="error" role="alert" class="error-banner">{{ error }}</div>
    <div v-if="message" role="status" class="success-banner">{{ message }}</div>
    <section v-if="activeTab !== 'settings'" class="report-filters">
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
        <CalendarDays :size="16" /><input
          v-model="range.start"
          type="date"
          :max="today"
          :aria-label="t(`${p}.from`)"
          @input="preset = 'custom'"
        /><span>—</span
        ><input
          v-model="range.end"
          type="date"
          :min="range.start"
          :max="today"
          :aria-label="t(`${p}.to`)"
          @input="preset = 'custom'"
        /><span class="zone">{{ t(`${p}.timezone`) }}</span>
      </div>
      <div class="scope-field">
        <Filter :size="15" /><strong class="scope-value">{{ t(`${p}.scheduled`) }}</strong>
      </div>
      <p v-if="!validRange" role="alert" class="field-error">{{ t(`${p}.invalidDates`) }}</p>
    </section>
    <template v-if="activeTab !== 'settings'">
      <div class="connection-notice" role="status">
        <Info :size="17" />
        <p>
          {{
            t(
              `${p}.${isComplete ? 'completeData' : report?.summary.requests ? 'partialData' : 'serverPending'}`,
            )
          }}
          <span v-if="report?.coverage.tasks"
            >{{ report.coverage.completed }} / {{ report.coverage.tasks }}</span
          >
        </p>
        <button class="text-button" @click="setTab('settings')">
          {{ t(`${p}.progress`) }}<ArrowRight :size="14" />
        </button>
      </div>
      <section class="metric-strip">
        <div
          v-for="m in metrics"
          :key="m.label"
          class="metric"
          :class="{ 'profit-metric': m.label === 'profit' }"
        >
          <div class="metric-name">{{ t(`${p}.${m.label}`) }}</div>
          <div class="metric-value">{{ m.value }}</div>
        </div>
      </section>
      <p class="subtext">{{ t(`${p}.reportBasis`) }}</p>
      <section v-if="activeTab === 'overview'" class="panel">
        <div class="panel-heading">
          <h2>{{ t(`${p}.trend`) }}</h2>
          <span class="quiet-label">{{ t(`${p}.moneyUnits`) }}</span>
        </div>
        <div v-if="report?.trend.length" class="live-chart">
          <DashboardEChart :option="chart" :accessible-label="t(`${p}.trend`)" />
        </div>
        <div v-else class="compact-empty">{{ t(`${p}.trendEmpty`) }}</div>
      </section>
      <section class="panel detail-panel" :aria-busy="loading">
        <div class="panel-heading">
          <h2>
            {{ t(`${p}.${activeTab === 'overview' ? 'profitByAccount' : 'tabs.' + activeTab}`) }}
          </h2>
          <span class="quiet-label">{{
            loading ? t(`${p}.loading`) : format(report?.total, 0)
          }}</span>
        </div>
        <div class="table-filters">
          <label v-if="activeTab !== 'upstreams'" class="search-field"
            ><Search :size="16" /><input
              v-model="search"
              type="search"
              :aria-label="t(`${p}.search`)"
              :placeholder="t(`${p}.search`)" /></label
          ><select v-model="accountId" :aria-label="t(`${p}.allAccounts`)">
            <option value="">{{ t(`${p}.allAccounts`) }}</option>
            <option v-for="a in eligible" :key="a.id" :value="a.id">{{ a.name }}</option></select
          ><input
            v-model="model"
            v-if="activeTab !== 'upstreams'"
            type="search"
            :aria-label="t(`${p}.modelSearch`)"
            :placeholder="t(`${p}.modelSearch`)"
          /><select
            v-if="activeTab !== 'upstreams'"
            v-model="status"
            :aria-label="t(`${p}.filterStatus`)"
          >
            <option value="">{{ t(`${p}.allStatuses`) }}</option>
            <option
              v-for="s in ['matched', 'unmatched', 'different', 'incomplete']"
              :key="s"
              :value="s"
            >
              {{ t(`${p}.${s}`) }}
            </option></select
          ><label v-if="!['exceptions', 'upstreams'].includes(activeTab)" class="check-field"
            ><input v-model="onlyLoss" type="checkbox" />{{ t(`${p}.onlyLoss`) }}</label
          >
        </div>
        <p v-if="activeTab === 'exceptions'" class="px-5 pb-3 subtext">
          {{ t(`${p}.matchingNote`) }}
        </p>
        <div class="table-scroll">
          <table>
            <thead>
              <tr>
                <th v-for="key in columns" :key="key" scope="col">{{ columnLabel(key) }}</th>
                <th v-if="activeTab !== 'upstreams'">{{ t(`${p}.columns.action`) }}</th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="(row, i) in report?.items ?? []"
                :key="`${row.id}-${row.name}-${row.tier}-${i}`"
              >
                <td
                  v-for="key in columns"
                  :key="key"
                  :class="{
                    negative: ['profit', 'difference'].includes(key) && Number(row[key]) < 0,
                    numeric: ![
                      'name',
                      'groups',
                      'customer',
                      'requestId',
                      'model',
                      'time',
                      'tier',
                      'platform',
                      'keyName',
                      'status',
                    ].includes(key),
                  }"
                >
                  <span :title="String(value(row, key))">{{ value(row, key) }}</span>
                </td>
                <td v-if="activeTab !== 'upstreams'">
                  <button class="text-button" @click="openDetails(row)">
                    {{ t(`${p}.detail`) }}
                  </button>
                </td>
              </tr>
              <tr v-if="!report?.items.length">
                <td :colspan="columns.length + 1">
                  <div class="table-empty">
                    <FileSearch :size="30" class="empty-icon" />
                    <h3>{{ t(`${p}.${loading ? 'loading' : 'noRecords'}`) }}</h3>
                    <p>{{ t(`${p}.noRecordsHint`) }}</p>
                    <button class="button secondary" @click="setTab('settings')">
                      <Settings2 :size="15" />{{ t(`${p}.configure`) }}
                    </button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div class="table-footer">
          <span>{{ t(`${p}.lastSync`) }} {{ time(report?.coverage.lastSync) }}</span>
          <nav :aria-label="t(`${p}.pageLabel`)">
            <button class="button secondary" :disabled="page === 1 || loading" @click="page--">
              {{ t(`${p}.previous`) }}</button
            ><span class="page-number">{{ page }}</span
            ><button
              class="button secondary"
              :disabled="
                loading ||
                !report ||
                page * report.pageSize >= report.total ||
                activeTab === 'upstreams'
              "
              @click="page++"
            >
              {{ t(`${p}.next`) }}
            </button>
          </nav>
        </div>
      </section>
    </template>
    <template v-else>
      <section class="panel cost-rule">
        <ShieldCheck :size="25" class="text-primary shrink-0" />
        <div>
          <h2>{{ t(`${p}.costRule`) }}</h2>
          <p>{{ t(`${p}.costRuleHint`) }}</p>
          <p>{{ t(`${p}.reportBasis`) }}</p>
        </div>
      </section>
      <form
        class="settings-form"
        @submit.prevent="saveSettings"
        @input="editingSettings = true"
        @change="editingSettings = true"
      >
        <div class="settings-grid">
          <section class="panel settings-panel">
            <div class="panel-heading">
              <h2>{{ t(`${p}.reportSettings`) }}</h2>
            </div>
            <div class="form-fields">
              <label class="check-field"
                ><span>{{ t(`${p}.enabled`) }}</span
                ><input v-model="settings.enabled" type="checkbox" /></label
              ><label
                >{{ t(`${p}.scope`) }}<input :value="t(`${p}.scheduled`)" readonly /><small>{{
                  t(`${p}.scopeHint`)
                }}</small></label
              ><label
                >{{ t(`${p}.dailyTime`)
                }}<input v-model="settings.dailyTime" type="time" required /><small>{{
                  t(`${p}.dailyHint`)
                }}</small></label
              ><label
                >{{ t(`${p}.tolerance`)
                }}<input v-model="settings.tolerance" inputmode="decimal" required
              /></label>
            </div>
          </section>
          <section class="panel settings-panel">
            <div class="panel-heading">
              <h2>{{ t(`${p}.syncSettings`) }}</h2>
            </div>
            <div class="form-fields two-column">
              <label v-for="field in numericFields" :key="field"
                >{{ t(`${p}.${field}`)
                }}<input
                  v-model.number="settings[field]"
                  :name="field"
                  type="number"
                  min="1"
                  step="1"
                  required
              /><small v-if="field === 'historyDays'">{{ t(`${p}.historyDaysHint`) }}</small></label>
            </div>
          </section>
        </div>
        <div class="draft-actions">
          <p class="subtext">{{ t(`${p}.serverNotice`) }}</p>
          <div class="heading-actions">
            <button type="button" class="button secondary" @click="resetSettings">
              {{ t(`${p}.resetSettings`) }}</button
            ><button type="submit" class="button primary" :disabled="busy || !state">
              {{ t(`${p}.saveServer`) }}</button
            ><button
              type="button"
              class="button secondary"
              :disabled="busy || !state"
              @click="action('/run')"
            >
              {{ t(`${p}.runNow`) }}
            </button>
          </div>
        </div>
      </form>
      <section class="panel">
        <div class="panel-heading">
          <h2>
            {{ t(`${p}.bindings`) }} ·
            {{ eligible.filter((a) => a.bindingState === 'bound').length }} / {{ eligible.length }}
          </h2>
          <button class="button secondary" :disabled="busy" @click="action('/discover')">
            {{ t(`${p}.discover`) }}
          </button>
        </div>
        <div class="table-scroll">
          <table>
            <thead>
              <tr>
                <th>{{ t(`${p}.columns.account`) }}</th>
                <th>{{ t(`${p}.columns.site`) }}</th>
                <th>{{ t(`${p}.upstreamKey`) }}</th>
                <th>{{ t(`${p}.columns.multiplier`) }}</th>
                <th>{{ t(`${p}.filterStatus`) }}</th>
                <th>{{ t(`${p}.columns.action`) }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="a in eligible" :key="a.id">
                <td>
                  {{ a.name }}<small class="block text-muted-foreground">#{{ a.id }}</small>
                </td>
                <td>{{ siteMap.get(a.siteId)?.name ?? '—' }}</td>
                <td>
                  {{ a.keyName || '—'
                  }}<small class="block text-muted-foreground">{{ a.keyId }}</small>
                </td>
                <td>{{ a.multiplier }}×</td>
                <td>
                  <span :class="{ negative: a.note || a.bindingState !== 'bound' }">{{
                    a.note || t(`${p}.${a.bindingState}`)
                  }}</span>
                </td>
                <td>
                  <button class="text-button" @click="openBinding(a)">
                    {{ t(`${p}.${a.bindingState === 'bound' ? 'rebind' : 'bind'}`) }}
                  </button>
                </td>
              </tr>
              <tr v-if="!eligible.length">
                <td colspan="6" class="py-8 text-muted-foreground">{{ t(`${p}.noProgress`) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
      <section class="panel">
        <div class="panel-heading">
          <h2>{{ t(`${p}.syncState`) }}</h2>
          <span class="quiet-label"
            >{{ t(`${p}.lastSync`) }} {{ time(state?.runtime.lastRun) }}</span
          >
        </div>
        <p v-if="state?.runtime.lastError" class="error-banner mx-4">
          {{ state.runtime.lastError }}
        </p>
        <div class="table-scroll">
          <table>
            <thead>
              <tr>
                <th>{{ t(`${p}.day`) }}</th>
                <th>{{ t(`${p}.source`) }}</th>
                <th>{{ t(`${p}.page`) }}</th>
                <th>{{ t(`${p}.rowsRead`) }}</th>
                <th>{{ t(`${p}.filterStatus`) }}</th>
                <th>{{ t(`${p}.error`) }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="task in state?.progress ?? []" :key="task.sourceId + task.day">
                <td>{{ String(task.day).slice(0, 10) }}</td>
                <td>
                  {{
                    task.side === 'client'
                      ? accountMap.get(task.accountId)?.name
                      : siteMap.get(task.siteId)?.name
                  }}<small class="block text-muted-foreground"
                    >{{ t(`${p}.${task.side}`) }} {{ task.keyName }}</small
                  >
                </td>
                <td>{{ task.nextPage }}</td>
                <td>{{ format(task.rowsRead, 0) }}</td>
                <td>
                  {{ t(`${p}.${task.error ? 'failed' : task.complete ? 'success' : 'running'}`) }}
                </td>
                <td class="negative">{{ task.error }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
      <div class="settings-grid">
        <section class="panel">
          <div class="panel-heading">
            <h2>{{ t(`${p}.historyReports`) }}</h2>
          </div>
          <div v-for="daily in state?.dailyReports ?? []" :key="daily.day" class="daily-row">
            <span>{{ daily.day.slice(0, 10) }}</span
            ><span>{{ t(`${p}.profit`) }} {{ format(daily.report.summary.profit) }}</span
            ><button class="text-button" @click="openDaily(daily.day)">
              {{ t(`${p}.savedReport`) }}
            </button>
          </div>
        </section>
        <section class="panel">
          <div class="panel-heading">
            <h2>{{ t(`${p}.syncRuns`) }}</h2>
          </div>
          <div v-for="run in state?.runs ?? []" :key="run.id" class="daily-row">
            <span>{{ time(run.startedAt) }}</span
            ><span>{{ run.pages }} {{ t(`${p}.page`) }} · {{ format(run.rowsRead, 0) }}</span
            ><span>{{ t(`${p}.${run.status}`) }}</span>
          </div>
        </section>
      </div>
    </template>
    <div v-if="selectedBinding" class="dialog-backdrop" @click.self="closeDialogs">
      <section class="dialog-panel" role="dialog" aria-modal="true" aria-labelledby="bind-title">
        <div class="panel-heading">
          <h2 id="bind-title">{{ t(`${p}.bind`) }} · {{ selectedBinding.name }}</h2>
          <button :aria-label="t(`${p}.close`)" @click="closeDialogs"><X :size="20" /></button>
        </div>
        <form class="form-fields" @submit.prevent="bind">
          <p class="subtext">{{ t(`${p}.bindHint`) }}</p>
          <label
            >{{ t(`${p}.selectSite`)
            }}<select v-model="bindSite" required>
              <option value="" disabled>{{ t(`${p}.selectSite`) }}</option>
              <option v-for="site in state?.sites ?? []" :key="site.id" :value="site.id">
                {{ site.name }} · {{ site.url }}
              </option>
            </select></label
          ><label
            >{{ t(`${p}.selectKey`)
            }}<select v-model="bindKey" required :disabled="keysLoading">
              <option value="" disabled>
                {{ keysLoading ? t(`${p}.loading`) : t(`${p}.selectKey`) }}
              </option>
              <option v-for="key in keys" :key="key.id" :value="key.id">
                {{ key.name }} · #{{ key.id }} · {{ key.group }}
              </option>
            </select></label
          >
          <p v-if="keyError" class="field-error" role="alert">{{ keyError }}</p>
          <label class="check-field"
            ><input v-model="bindConfirmed" type="checkbox" required />{{
              t(`${p}.confirmBinding`)
            }}</label
          >
          <div class="heading-actions">
            <button type="button" class="button secondary" @click="closeDialogs">
              {{ t(`${p}.cancel`) }}</button
            ><button class="button primary" :disabled="busy || !bindKey || !bindConfirmed">
              {{ t(`${p}.bind`) }}
            </button>
          </div>
        </form>
      </section>
    </div>
    <div v-if="detail" class="dialog-backdrop" @click.self="closeDialogs">
      <section
        class="dialog-panel detail-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby="detail-title"
      >
        <div class="panel-heading">
          <h2 id="detail-title">{{ t(`${p}.detailTitle`) }} · {{ detail.name }}</h2>
          <button :aria-label="t(`${p}.close`)" @click="closeDialogs"><X :size="20" /></button>
        </div>
        <p v-if="detailError" class="error-banner">{{ detailError }}</p>
        <div class="table-scroll">
          <table>
            <thead>
              <tr>
                <th
                  v-for="key in [
                    'time',
                    'requestId',
                    'model',
                    'tier',
                    'revenue',
                    'cost',
                    'upstreamCost',
                    'difference',
                    'status',
                  ]"
                  :key="key"
                >
                  {{ columnLabel(key) }}
                </th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in details?.items ?? []" :key="String(r.id)">
                <td
                  v-for="key in [
                    'time',
                    'requestId',
                    'model',
                    'tier',
                    'revenue',
                    'cost',
                    'upstreamCost',
                    'difference',
                    'status',
                  ]"
                  :key="key"
                >
                  {{ value(r, key) }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <p v-if="detailLoading" class="px-5 py-3">{{ t(`${p}.loading`) }}</p>
        <div class="table-footer">
          <span>{{ format(details?.total, 0) }}</span>
          <nav>
            <button
              class="button secondary"
              :disabled="detailLoading || detailPage === 1"
              @click="moveDetailPage(-1)"
            >
              {{ t(`${p}.previous`) }}</button
            ><button
              class="button secondary"
              :disabled="
                detailLoading || !details || detailPage * details.pageSize >= details.total
              "
              @click="moveDetailPage(1)"
            >
              {{ t(`${p}.next`) }}
            </button>
          </nav>
        </div>
      </section>
    </div>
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

.error-banner {
  @apply rounded-lg border border-red-200 bg-red-50 p-3 text-sm text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300;
}
.success-banner {
  @apply rounded-lg border border-emerald-200 bg-emerald-50 p-3 text-sm text-emerald-700 dark:border-emerald-900 dark:bg-emerald-950/30 dark:text-emerald-300;
}
.live-chart {
  height: 300px;
}
tbody tr:not(:last-child) {
  @apply border-b border-border/50;
}
td span {
  overflow-wrap: anywhere;
}
.numeric {
  @apply tabular-nums whitespace-nowrap;
}
.negative {
  @apply text-red-600 dark:text-red-400;
}
.page-number {
  @apply flex items-center px-2;
}
.daily-row {
  @apply flex flex-wrap items-center justify-between gap-3 border-t border-border/50 px-5 py-3 text-xs;
}
.dialog-backdrop {
  @apply fixed inset-0 z-[80] flex items-center justify-center bg-black/40 p-3;
}
.dialog-panel {
  @apply max-h-[90vh] w-full max-w-xl overflow-y-auto rounded-xl border border-border bg-card shadow-xl;
}
.detail-dialog {
  @apply max-w-7xl;
}
.form-fields .check-field {
  @apply flex-row items-center;
}
.report-filters input,
.table-filters input {
  @apply max-w-full;
}
</style>
