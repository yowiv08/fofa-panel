<script setup lang="ts">
import {
  computed,
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  onMounted,
  ref,
  watch
} from "vue";
import { api, type Account, type Job, type PoolSummary } from "@/api/panel";
import PanelPage from "@/components/PanelPage.vue";
import JobStatus from "@/components/JobStatus.vue";
import { PureTableBar } from "@/components/RePureTableBar";
import { useTaskStore } from "@/store/modules/tasks";
import { dateText, kindNames, numberText, terminal } from "@/utils/panel";
import UserLine from "~icons/ri/user-line";
import ListCheck from "~icons/ri/list-check";
import TimeLine from "~icons/ri/time-line";
import ErrorWarningLine from "~icons/ri/error-warning-line";
import SearchLine from "~icons/ri/search-line";
import SettingsLine from "~icons/ri/settings-3-line";
import ArrowRightLine from "~icons/ri/arrow-right-line";

defineOptions({
  name: "Welcome"
});

const tasks = useTaskStore();
const accounts = ref<Account[]>([]);
const pool = ref<PoolSummary | null>(null);
const accountTotal = ref<number | null>(null);
const accountError = ref("");
const accountLoading = ref(false);
const accountUpdatedAt = ref("");
const recent = ref<Job[]>([]);
const jobTotal = ref<number | null>(null);
const activeTotal = ref<number | null>(null);
const failedTotal = ref<number | null>(null);
const jobError = ref("");
const jobLoading = ref(false);
const jobUpdatedAt = ref("");
const restoreError = ref("");
const pageActive = ref(false);
let accountRequest = 0;
let jobRequest = 0;
let disposed = false;

const loading = computed(() => accountLoading.value || jobLoading.value);
const accountNames = computed(
  () => new Map(accounts.value.map(account => [account.id, account]))
);
const recentJobs = computed(() =>
  recent.value.map(job => tasks.jobs[job.id] ?? job)
);
const summaryCards = computed(() => [
  {
    key: "accounts",
    label: "账号总数",
    value: accountTotal.value,
    note:
      accountTotal.value === null
        ? "账号信息尚未载入"
        : `已启用 ${numberText(accounts.value.filter(account => account.enabled).length)} 个账号`,
    icon: UserLine,
    tone: "primary"
  },
  {
    key: "jobs",
    label: "任务总数",
    value: jobTotal.value,
    note: "后端当前保存的全部任务",
    icon: ListCheck,
    tone: "success"
  },
  {
    key: "active",
    label: "进行中的任务",
    value: activeTotal.value,
    note: "排队中与执行中的任务",
    icon: TimeLine,
    tone: "warning"
  },
  {
    key: "failed",
    label: "失败任务",
    value: failedTotal.value,
    note: "可在任务管理中查看原因",
    icon: ErrorWarningLine,
    tone: "danger"
  }
]);

const quickLinks = [
  {
    path: "/search",
    title: "资产搜索",
    description: "发起查询并查看已保存结果",
    icon: SearchLine,
    testId: "overview-search"
  },
  {
    path: "/tasks",
    title: "任务管理",
    description: "查看进度、错误与任务记录",
    icon: ListCheck,
    testId: "overview-tasks"
  },
  {
    path: "/accounts",
    title: "账号管理",
    description: "管理账号、登录凭证与额度",
    icon: UserLine,
    testId: "overview-accounts"
  },
  {
    path: "/settings",
    title: "面板设置",
    description: "查看代理和下载相关配置",
    icon: SettingsLine,
    testId: "overview-settings"
  }
];

const accountColumns: TableColumnList = [
  { label: "账号", prop: "name", slot: "account", minWidth: 220 },
  { label: "启用状态", slot: "enabled", width: 105 },
  { label: "实时余额", slot: "balance", minWidth: 125, align: "right" },
  { label: "可用数据量", slot: "available", minWidth: 130, align: "right" },
  { label: "Web 查询剩余", slot: "queries", minWidth: 145, align: "right" },
  { label: "额度检查时间", slot: "checkedAt", minWidth: 190 }
];

const jobColumns: TableColumnList = [
  { label: "任务", slot: "job", minWidth: 245 },
  { label: "账号", slot: "account", minWidth: 170 },
  { label: "状态", slot: "status", width: 115 },
  { label: "当前进度", prop: "message", minWidth: 200 },
  { label: "创建时间", slot: "createdAt", minWidth: 190 },
  { label: "操作", slot: "actions", width: 160, fixed: "right" }
];

function errorText(error: unknown) {
  return error instanceof Error ? error.message : "读取失败，请稍后重试";
}

function quotaText(value: number | null | undefined) {
  return value == null || !Number.isFinite(value) ? "未知" : numberText(value);
}

function rememberJob(job: Job) {
  const current = tasks.jobs[job.id];
  if (
    !current ||
    ((!terminal(current) || terminal(job)) &&
      Date.parse(job.updated_at) >= Date.parse(current.updated_at))
  ) {
    tasks.remember(job);
  }
}

async function loadAccounts() {
  const request = ++accountRequest;
  accountLoading.value = true;
  accountError.value = "";
  try {
    const [page, summary] = await Promise.all([api.accounts(), api.pool()]);
    if (disposed || request !== accountRequest) return;
    accounts.value = page.accounts;
    pool.value = summary;
    accountTotal.value = page.total;
    accountUpdatedAt.value = new Date().toISOString();
  } catch (error) {
    if (!disposed && request === accountRequest) {
      accountError.value = errorText(error);
    }
  } finally {
    if (!disposed && request === accountRequest) accountLoading.value = false;
  }
}

async function loadJobs() {
  const request = ++jobRequest;
  jobLoading.value = true;
  jobError.value = "";
  // Each count comes from the server's total, never the length of a page or
  // the subset of jobs currently tracked by this browser.
  const results = await Promise.allSettled([
    api.jobs({ limit: 8, offset: 0 }),
    api.jobs({ status: "queued", limit: 1, offset: 0 }),
    api.jobs({ status: "running", limit: 1, offset: 0 }),
    api.jobs({ status: "failed", limit: 1, offset: 0 })
  ]);
  if (disposed || request !== jobRequest) return;
  const [all, queued, running, failed] = results;
  if (all.status === "fulfilled") {
    recent.value = all.value.jobs;
    jobTotal.value = all.value.total;
    all.value.jobs.forEach(rememberJob);
    jobUpdatedAt.value = new Date().toISOString();
  }
  if (queued.status === "fulfilled" && running.status === "fulfilled") {
    activeTotal.value = queued.value.total + running.value.total;
  }
  if (failed.status === "fulfilled") failedTotal.value = failed.value.total;
  const errors = results
    .filter(result => result.status === "rejected")
    .map(result => errorText(result.reason));
  jobError.value = [...new Set(errors)].join("；");
  jobLoading.value = false;
}

function refresh() {
  return Promise.all([loadAccounts(), loadJobs()]);
}

watch(
  () => tasks.completedVersion,
  () => {
    if (pageActive.value) void refresh();
  }
);

onMounted(() => {
  pageActive.value = true;
  void refresh();
  void tasks.restore().catch(error => {
    if (!disposed) restoreError.value = errorText(error);
  });
});

onActivated(() => {
  if (pageActive.value) return;
  pageActive.value = true;
  void refresh();
});

onDeactivated(() => {
  pageActive.value = false;
  accountRequest++;
  jobRequest++;
});

onBeforeUnmount(() => {
  disposed = true;
});
</script>

<template>
  <PanelPage
    title="工作概览"
    description="查看账号额度快照与后台任务，继续最近的查询。"
    data-testid="overview-page"
  >
    <template #actions>
      <el-button
        :loading="loading"
        data-testid="overview-refresh"
        @click="refresh"
      >
        刷新概览
      </el-button>
      <router-link to="/search" data-testid="overview-new-search">
        <el-button type="primary">新建查询</el-button>
      </router-link>
    </template>

    <el-alert
      v-if="tasks.pollingError || restoreError"
      title="任务状态同步提示"
      :description="tasks.pollingError || restoreError"
      type="warning"
      :closable="false"
      show-icon
      data-testid="overview-polling-error"
    />
    <el-alert
      v-if="jobError"
      title="部分任务数据未能更新，已载入的数据保留上次快照"
      :description="jobError"
      type="error"
      :closable="false"
      show-icon
      data-testid="overview-jobs-error"
    />

    <div class="overview-stats">
      <article
        v-for="card in summaryCards"
        :key="card.key"
        class="panel-card overview-stat"
        :data-testid="`overview-stat-${card.key}`"
      >
        <div class="overview-stat-top">
          <span>{{ card.label }}</span>
          <span class="overview-stat-icon" :class="`tone-${card.tone}`">
            <component :is="card.icon" aria-hidden="true" />
          </span>
        </div>
        <strong class="overview-stat-value">
          {{ card.value === null ? "—" : numberText(card.value) }}
        </strong>
        <p class="panel-muted">{{ card.note }}</p>
      </article>
    </div>

    <div class="overview-stats" data-testid="pool-summary">
      <article class="panel-card overview-stat">
        <span>可用账号</span>
        <strong class="overview-stat-value">{{
          numberText(pool?.available_accounts)
        }}</strong>
      </article>
      <article class="panel-card overview-stat">
        <span>账号池剩余查询</span>
        <strong class="overview-stat-value">{{
          pool?.remaining_queries === -1
            ? "不限"
            : numberText(pool?.remaining_queries)
        }}</strong>
      </article>
      <article class="panel-card overview-stat">
        <span>账号池可用数据</span>
        <strong class="overview-stat-value">{{
          numberText(pool?.remaining_data)
        }}</strong>
      </article>
    </div>

    <section class="panel-card overview-table-card">
      <div class="overview-section-intro">
        <div>
          <h2>账号额度</h2>
          <p class="panel-muted">
            额度来自最近一次检查，未知值不会按 0 计算；启用状态不代表凭证有效。
          </p>
        </div>
        <span v-if="accountUpdatedAt" class="panel-muted">
          列表更新于 {{ dateText(accountUpdatedAt) }}
        </span>
      </div>
      <el-alert
        v-if="accountError"
        title="账号信息未能更新"
        :description="accountError"
        type="error"
        :closable="false"
        show-icon
        data-testid="overview-accounts-error"
      />
      <PureTableBar
        title="额度快照"
        :columns="accountColumns"
        @refresh="loadAccounts"
      >
        <template #buttons>
          <router-link to="/accounts" class="overview-text-link">
            管理账号
          </router-link>
        </template>
        <template #default="{ size, dynamicColumns }">
          <pure-table
            :data="accounts"
            :columns="dynamicColumns"
            :loading="accountLoading"
            :size="size"
            row-key="id"
            align-whole="left"
            :max-height="420"
            data-testid="overview-account-quota-table"
          >
            <template #account="{ row }">
              <strong class="overview-cell-title">{{
                row.name || row.id
              }}</strong>
              <div class="cell-secondary">{{ row.email || "—" }}</div>
            </template>
            <template #enabled="{ row }">
              <el-tag :type="row.enabled ? 'success' : 'info'" effect="plain">
                {{ row.enabled ? "已启用" : "已停用" }}
              </el-tag>
            </template>
            <template #balance="{ row }">
              {{ quotaText(row.quota?.free_num) }}
            </template>
            <template #available="{ row }">
              {{ quotaText(row.quota?.available) }}
            </template>
            <template #queries="{ row }">
              {{ quotaText(row.quota?.remaining?.web_query) }}
            </template>
            <template #checkedAt="{ row }">
              {{ row.quota ? dateText(row.quota.checked_at) : "未刷新" }}
            </template>
            <template #empty>
              <el-empty
                :description="
                  accountError ? '暂时无法读取账号' : '还没有添加账号'
                "
                :image-size="70"
              >
                <router-link v-if="!accountError" to="/accounts">
                  <el-button type="primary" plain>添加账号</el-button>
                </router-link>
              </el-empty>
            </template>
          </pure-table>
        </template>
      </PureTableBar>
    </section>

    <section class="panel-card overview-table-card">
      <div class="overview-section-intro">
        <div>
          <h2>近期任务</h2>
          <p class="panel-muted">最近 8 条任务记录，执行状态自动同步。</p>
        </div>
        <span v-if="jobUpdatedAt" class="panel-muted">
          列表更新于 {{ dateText(jobUpdatedAt) }}
        </span>
      </div>
      <PureTableBar title="任务记录" :columns="jobColumns" @refresh="loadJobs">
        <template #buttons>
          <router-link to="/tasks" class="overview-text-link">
            全部任务
          </router-link>
        </template>
        <template #default="{ size, dynamicColumns }">
          <pure-table
            :data="recentJobs"
            :columns="dynamicColumns"
            :loading="jobLoading"
            :size="size"
            row-key="id"
            align-whole="left"
            data-testid="overview-recent-jobs"
          >
            <template #job="{ row }">
              <strong class="overview-cell-title">{{
                kindNames[row.kind]
              }}</strong>
              <div class="cell-secondary mono">{{ row.id }}</div>
            </template>
            <template #account="{ row }">
              {{ accountNames.get(row.account_id)?.name || row.account_id }}
            </template>
            <template #status="{ row }">
              <JobStatus :status="row.status" />
            </template>
            <template #createdAt="{ row }">
              {{ dateText(row.created_at) }}
            </template>
            <template #actions="{ row }">
              <div class="inline-items">
                <router-link
                  :to="{ path: '/tasks', query: { job: row.id } }"
                  class="overview-text-link"
                  :data-testid="`overview-job-${row.id}`"
                >
                  详情
                </router-link>
                <router-link
                  v-if="row.kind === 'search' && row.status === 'succeeded'"
                  :to="{ path: '/search', query: { job: row.id } }"
                  class="overview-text-link"
                  :data-testid="`overview-result-${row.id}`"
                >
                  查看结果
                </router-link>
              </div>
            </template>
            <template #empty>
              <el-empty
                :description="jobError ? '暂时无法读取任务' : '还没有任务记录'"
                :image-size="70"
              />
            </template>
          </pure-table>
        </template>
      </PureTableBar>
    </section>

    <nav class="overview-links" aria-label="快捷入口">
      <router-link
        v-for="link in quickLinks"
        :key="link.path"
        :to="link.path"
        class="panel-card overview-quick-link"
        :data-testid="link.testId"
      >
        <component
          :is="link.icon"
          class="overview-link-icon"
          aria-hidden="true"
        />
        <div>
          <strong>{{ link.title }}</strong>
          <p class="panel-muted">{{ link.description }}</p>
        </div>
        <ArrowRightLine class="overview-link-arrow" aria-hidden="true" />
      </router-link>
    </nav>
  </PanelPage>
</template>

<style scoped>
.overview-stats,
.overview-links {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 16px;
}

.overview-stat-top {
  display: flex;
  gap: 12px;
  align-items: center;
  justify-content: space-between;
  font-size: 14px;
  color: var(--el-text-color-regular);
}

.overview-stat-icon {
  display: grid;
  flex-shrink: 0;
  place-items: center;
  width: 40px;
  height: 40px;
  font-size: 22px;
  border-radius: 10px;
}

.tone-primary {
  color: var(--el-color-primary);
  background: var(--el-color-primary-light-9);
}

.tone-success {
  color: var(--el-color-success);
  background: var(--el-color-success-light-9);
}

.tone-warning {
  color: var(--el-color-warning);
  background: var(--el-color-warning-light-9);
}

.tone-danger {
  color: var(--el-color-danger);
  background: var(--el-color-danger-light-9);
}

.overview-stat-value {
  display: block;
  margin: 10px 0 4px;
  font-size: 32px;
  font-weight: 650;
  font-variant-numeric: tabular-nums;
  line-height: 1.3;
  color: var(--el-text-color-primary);
  overflow-wrap: anywhere;
}

.overview-table-card {
  min-width: 0;
}

.overview-section-intro {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
}

.overview-section-intro h2 {
  margin-bottom: 4px;
}

.overview-cell-title {
  font-weight: 500;
}

.overview-text-link {
  font-size: 13px;
  color: var(--el-color-primary);
}

.overview-text-link:hover {
  text-decoration: underline;
}

.overview-quick-link {
  display: flex;
  gap: 12px;
  align-items: center;
  min-width: 0;
  padding: 18px;
  transition: border-color 0.2s;
}

.overview-quick-link:hover,
.overview-quick-link:focus-visible {
  border-color: var(--el-color-primary);
}

.overview-quick-link strong {
  font-size: 14px;
  font-weight: 600;
  color: var(--el-text-color-primary);
}

.overview-quick-link p {
  margin-top: 5px;
}

.overview-link-icon {
  flex-shrink: 0;
  font-size: 23px;
  color: var(--el-color-primary);
}

.overview-link-arrow {
  flex-shrink: 0;
  margin-left: auto;
  color: var(--el-text-color-placeholder);
}

@media (width <= 1200px) {
  .overview-links {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (width <= 768px) {
  .overview-stats {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 12px;
  }

  .overview-stat-value {
    font-size: 28px;
  }
}

@media (width <= 480px) {
  .overview-links {
    grid-template-columns: minmax(0, 1fr);
    gap: 12px;
  }

  .overview-stat-icon {
    width: 30px;
    height: 30px;
    font-size: 18px;
  }
}
</style>
