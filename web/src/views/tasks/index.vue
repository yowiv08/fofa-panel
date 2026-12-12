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
import { useRoute, useRouter, type LocationQueryRaw } from "vue-router";
import { ElMessage, ElMessageBox } from "element-plus";
import {
  api,
  ApiError,
  downloadExport,
  type Account,
  type Job,
  type SearchRequest
} from "@/api/panel";
import PanelPage from "@/components/PanelPage.vue";
import JobStatus from "@/components/JobStatus.vue";
import JobProgress from "@/components/JobProgress.vue";
import ValueViewer from "@/components/ValueViewer.vue";
import { PureTableBar } from "@/components/RePureTableBar";
import { useTaskStore } from "@/store/modules/tasks";
import {
  dateText,
  kindNames,
  notifyError,
  numberText,
  statusNames,
  terminal
} from "@/utils/panel";

defineOptions({ name: "Tasks" });

const route = useRoute();
const router = useRouter();
const tasks = useTaskStore();
const pageSizes = [20, 50, 100, 200];
const accounts = ref<Account[]>([]);
const accountsReady = ref(false);
const accountLoading = ref(false);
const accountError = ref("");
const rows = ref<Job[]>([]);
const total = ref<number | null>(null);
const listLoading = ref(false);
const listError = ref("");
const restoreError = ref("");
const detailLoading = ref(false);
const detailError = ref("");
const missingDetailId = ref("");
const recoveredRequest = ref<{ id: string; request: SearchRequest } | null>(
  null
);
const recoveryLoading = ref(false);
const recoveryError = ref("");
const cancelling = ref<Record<string, boolean>>({});
const cancelRequested = ref<Set<string>>(new Set());
const deleting = ref<Record<string, boolean>>({});
const exporting = ref<Record<string, "csv" | "json" | undefined>>({});
const retryingId = ref("");
const pageActive = ref(false);
let listRequest = 0;
let accountRequest = 0;
let detailRequest = 0;
let recoveryRequest = 0;
let loadedListKey = "";
let disposed = false;

function queryText(value: unknown): string {
  const first = Array.isArray(value) ? value[0] : value;
  return typeof first === "string" ? first : "";
}

const accountFilter = computed(() => queryText(route.query.account_id));
const statusFilter = computed(() => {
  const status = queryText(route.query.status);
  return Object.hasOwn(statusNames, status) ? status : "";
});
const currentPage = computed(() => {
  const page = Number(queryText(route.query.page));
  return Number.isSafeInteger(page) && page > 0 && page <= 1000000000
    ? page
    : 1;
});
const pageSize = computed(() => {
  const size = Number(queryText(route.query.limit));
  return pageSizes.includes(size) ? size : 20;
});
const selectedId = computed(() => queryText(route.query.job));
const selectedJob = computed(() =>
  missingDetailId.value === selectedId.value
    ? undefined
    : tasks.jobs[selectedId.value]
);
const accountMap = computed(
  () => new Map(accounts.value.map(account => [account.id, account]))
);
const visibleJobs = computed(() =>
  rows.value.map(job => tasks.jobs[job.id] ?? job)
);
const selectedRequest = computed(() =>
  selectedJob.value ? requestFor(selectedJob.value) : null
);
const statusOptions = Object.entries(statusNames).map(([value, label]) => ({
  value,
  label
}));
const stageNames: Record<string, string> = {
  queued: "等待执行",
  starting: "开始执行",
  prepare: "准备查询",
  login: "账号登录",
  quota: "检查额度",
  search: "直接查询",
  submit_download: "创建下载",
  wait_download: "等待文件生成",
  read_download: "读取下载文件",
  done: "处理完成"
};

const columns: TableColumnList = [
  { label: "任务", slot: "job", minWidth: 245 },
  { label: "账号", slot: "account", minWidth: 190 },
  { label: "状态", slot: "status", width: 115 },
  { label: "阶段与消息", slot: "stage", minWidth: 260 },
  { label: "创建时间", slot: "createdAt", minWidth: 190 },
  { label: "操作", slot: "actions", width: 210, fixed: "right" }
];

function errorText(error: unknown) {
  return error instanceof Error ? error.message : "请求失败，请稍后重试";
}

function accountName(id: string) {
  const account = accountMap.value.get(id);
  return account?.name || account?.email || id;
}

function stageText(stage: string) {
  return stageNames[stage] || stage || "—";
}

function successfulSearch(job: Job) {
  return job.kind === "search" && job.status === "succeeded";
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

function updateQuery(patch: LocationQueryRaw) {
  return router
    .replace({ query: { ...route.query, ...patch } })
    .catch(notifyError);
}

function changeFilters(patch: LocationQueryRaw) {
  return updateQuery({ ...patch, page: undefined });
}

function openDetail(id: string) {
  return router.push({ query: { ...route.query, job: id } }).catch(notifyError);
}

function closeDetail() {
  if (!pageActive.value || disposed) return;
  return updateQuery({ job: undefined });
}

async function loadAccounts() {
  const request = ++accountRequest;
  accountLoading.value = true;
  accountError.value = "";
  try {
    const page = await api.accounts();
    if (disposed || request !== accountRequest) return;
    accounts.value = page.accounts;
    accountsReady.value = true;
  } catch (error) {
    if (!disposed && request === accountRequest) {
      accountError.value = errorText(error);
    }
  } finally {
    if (!disposed && request === accountRequest) accountLoading.value = false;
  }
}

async function loadJobs() {
  if (disposed || !pageActive.value) return;
  const request = ++listRequest;
  const page = currentPage.value;
  const limit = pageSize.value;
  const params = {
    account_id: accountFilter.value || undefined,
    status: statusFilter.value || undefined,
    limit,
    offset: (page - 1) * limit
  };
  const key = JSON.stringify(params);
  if (key !== loadedListKey) {
    rows.value = [];
    total.value = null;
  }
  listLoading.value = true;
  listError.value = "";
  try {
    const result = await api.jobs(params);
    if (disposed || request !== listRequest) return;
    const lastPage = Math.max(1, Math.ceil(result.total / limit));
    if (page > lastPage) {
      await updateQuery({
        page: lastPage === 1 ? undefined : String(lastPage)
      });
      return;
    }
    rows.value = result.jobs;
    total.value = result.total;
    loadedListKey = key;
    result.jobs.forEach(rememberJob);
  } catch (error) {
    if (!disposed && request === listRequest)
      listError.value = errorText(error);
  } finally {
    if (!disposed && request === listRequest) listLoading.value = false;
  }
}

function refresh() {
  return Promise.all([loadJobs(), loadAccounts()]);
}

async function loadDetail(id: string) {
  const request = ++detailRequest;
  detailError.value = "";
  missingDetailId.value = "";
  detailLoading.value = Boolean(id);
  if (!id) return;
  try {
    // A deep link must work even when its job is outside the filtered page.
    await tasks.load(id);
  } catch (error) {
    if (disposed || request !== detailRequest) return;
    detailError.value = errorText(error);
    if (error instanceof ApiError && error.code === "job_not_found") {
      missingDetailId.value = id;
    }
  } finally {
    if (!disposed && request === detailRequest) detailLoading.value = false;
  }
}

function readRequest(value: unknown, accountId: string): SearchRequest | null {
  if (!value || typeof value !== "object") return null;
  const source = value as Partial<SearchRequest>;
  if (
    source.account_id !== accountId ||
    typeof source.query !== "string" ||
    !source.query.trim() ||
    new TextEncoder().encode(source.query).length > 8192 ||
    (source.page !== undefined &&
      (!Number.isInteger(source.page) ||
        source.page < 1 ||
        source.page > 1000000)) ||
    (source.size !== undefined &&
      (!Number.isSafeInteger(source.size) || source.size < 1)) ||
    (source.full !== undefined && typeof source.full !== "boolean")
  ) {
    return null;
  }
  if (
    source.fields !== undefined &&
    (!Array.isArray(source.fields) ||
      source.fields.length > 64 ||
      new Set(source.fields).size !== source.fields.length ||
      source.fields.some(
        field =>
          typeof field !== "string" ||
          field.length > 64 ||
          !/^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)*$/.test(field)
      ) ||
      (source.fields.includes("body") && source.size > 500) ||
      (source.fields.some(field => ["cert", "banner"].includes(field)) &&
        source.size > 2000))
  ) {
    return null;
  }
  // Copy only validated request fields; UI state is never sent to the backend.
  const request: SearchRequest = {
    account_id: accountId,
    query: source.query,
    page: source.page ?? 1,
    size: source.size ?? 50,
    full: source.full ?? false
  };
  if (source.fields !== undefined) request.fields = [...source.fields];
  return request;
}

function requestFor(job: Job) {
  const saved = readRequest(tasks.requests[job.id], job.account_id);
  if (saved) return saved;
  if (successfulSearch(job) && recoveredRequest.value?.id === job.id) {
    return readRequest(recoveredRequest.value.request, job.account_id);
  }
  return null;
}

async function recoverRequest() {
  const request = ++recoveryRequest;
  const job = selectedJob.value;
  recoveredRequest.value = null;
  recoveryError.value = "";
  recoveryLoading.value = false;
  // Failed jobs have no successful result to read. Never guess their query
  // from an account's previous search or from an untrusted result URL.
  if (
    !job ||
    !successfulSearch(job) ||
    readRequest(tasks.requests[job.id], job.account_id)
  ) {
    return;
  }
  recoveryLoading.value = true;
  try {
    const result = await api.result(job.id);
    if (disposed || request !== recoveryRequest) return;
    const original = readRequest(result, job.account_id);
    if (!original) throw new Error("已保存结果中没有完整有效的原始查询参数");
    recoveredRequest.value = { id: job.id, request: original };
  } catch (error) {
    if (!disposed && request === recoveryRequest) {
      recoveryError.value = errorText(error);
    }
  } finally {
    if (!disposed && request === recoveryRequest) recoveryLoading.value = false;
  }
}

function retryBlockedReason(job: Job) {
  if (tasks.pending) return "有一笔查询提交尚未确认，请先到搜索页处理。";
  if (tasks.busy(job.account_id))
    return "该账号仍有任务执行中，请等待任务结束。";
  if (!accountsReady.value || accountError.value) {
    return "账号信息尚未确认，请先刷新账号列表。";
  }
  const account = accountMap.value.get(job.account_id);
  if (!account) return "关联账号已不存在，请到搜索页选择其他账号。";
  if (!account.enabled) return "关联账号已停用，请先到账号管理启用。";
  return "";
}

function retryLabel(job: Job) {
  if (job.error?.code === "download_pending") return "按原参数继续";
  return job.status === "succeeded" ? "再次查询" : "重试查询";
}

async function retrySearch(job: Job) {
  if (retryingId.value || job.kind !== "search" || !terminal(job)) return;
  const request = requestFor(job);
  if (!request) return;
  const blocked = retryBlockedReason(job);
  if (blocked) {
    ElMessage.warning(blocked);
    return;
  }
  retryingId.value = job.id;
  try {
    await ElMessageBox.confirm(
      "将使用展示的原始查询参数创建新任务，可能消耗 FOFA 查询或下载额度。已有可用下载会由后端尝试复用，原任务记录保留。",
      "重新提交查询",
      {
        type: "warning",
        confirmButtonText: "确认创建新任务",
        cancelButtonText: "暂不提交",
        closeOnClickModal: false
      }
    );
    const currentBlock = retryBlockedReason(job);
    if (currentBlock) throw new Error(currentBlock);
    const created = await tasks.submitSearch(request);
    ElMessage.success("已提交新的查询任务");
    await openDetail(created.id);
    await loadJobs();
  } catch (error) {
    notifyError(error);
  } finally {
    retryingId.value = "";
  }
}

async function cancelJob(job: Job) {
  const current = tasks.jobs[job.id] ?? job;
  if (
    terminal(current) ||
    cancelling.value[job.id] ||
    cancelRequested.value.has(job.id)
  ) {
    return;
  }
  cancelling.value[job.id] = true;
  try {
    const updated = await tasks.cancel(job.id);
    if (!terminal(updated)) {
      cancelRequested.value.add(job.id);
      ElMessage.info("取消请求已发送，正在等待后台确认");
    } else {
      ElMessage.info("任务已经结束");
    }
    // The store continues polling until the backend reports a terminal state.
  } catch (error) {
    notifyError(error);
  } finally {
    cancelling.value[job.id] = false;
  }
}

async function deleteJob(job: Job) {
  if (!terminal(tasks.jobs[job.id] ?? job) || deleting.value[job.id]) return;
  deleting.value[job.id] = true;
  try {
    await ElMessageBox.confirm(
      "删除后将移除这条任务记录及其保存的结果，无法恢复。",
      "删除已结束任务",
      {
        type: "warning",
        confirmButtonText: "确认删除",
        cancelButtonText: "保留任务"
      }
    );
    await api.deleteJob(job.id);
    tasks.forget(job.id);
    rows.value = rows.value.filter(row => row.id !== job.id);
    ElMessage.success("任务已删除");
    if (selectedId.value === job.id) await closeDetail();
    await loadJobs();
  } catch (error) {
    notifyError(error);
  } finally {
    deleting.value[job.id] = false;
  }
}

async function exportJob(job: Job, format: "csv" | "json") {
  if (!successfulSearch(tasks.jobs[job.id] ?? job) || exporting.value[job.id])
    return;
  exporting.value[job.id] = format;
  try {
    await downloadExport(job.id, format);
  } catch (error) {
    notifyError(error);
  } finally {
    exporting.value[job.id] = undefined;
  }
}

watch(
  () => [
    pageActive.value,
    accountFilter.value,
    statusFilter.value,
    currentPage.value,
    pageSize.value,
    tasks.completedVersion
  ],
  () => {
    if (pageActive.value) void loadJobs();
  },
  { immediate: true }
);

watch(
  () => [pageActive.value, selectedId.value],
  () => {
    if (pageActive.value) void loadDetail(selectedId.value);
  },
  { immediate: true }
);
watch(
  () => [pageActive.value, selectedId.value, selectedJob.value?.status],
  () => {
    if (pageActive.value) void recoverRequest();
  },
  { immediate: true }
);

onMounted(() => {
  pageActive.value = true;
  void loadAccounts();
  void tasks.restore().catch(error => {
    if (!disposed) restoreError.value = errorText(error);
  });
});

onActivated(() => {
  if (pageActive.value) return;
  pageActive.value = true;
  void loadAccounts();
});

onDeactivated(() => {
  pageActive.value = false;
  listRequest++;
  accountRequest++;
  detailRequest++;
  recoveryRequest++;
});

onBeforeUnmount(() => {
  disposed = true;
  recoveryRequest++;
});
</script>

<template>
  <PanelPage
    title="任务管理"
    description="筛选后台任务，查看执行进度、错误与已保存的查询结果。"
    data-testid="tasks-page"
  >
    <template #actions>
      <el-button
        :loading="listLoading || accountLoading"
        data-testid="tasks-refresh"
        @click="refresh"
      >
        刷新列表
      </el-button>
      <router-link to="/search" data-testid="tasks-new-search">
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
      data-testid="tasks-polling-error"
    />
    <el-alert
      v-if="tasks.pending"
      title="有一笔查询提交尚未确认"
      type="warning"
      :closable="false"
      show-icon
      data-testid="tasks-pending-submission"
    >
      <p>请先在搜索页确认上次提交，再创建新的查询任务。</p>
      <router-link to="/search" class="tasks-link">前往搜索页</router-link>
    </el-alert>

    <section class="panel-card tasks-filter-card">
      <el-form class="tasks-filters" label-position="top" @submit.prevent>
        <el-form-item label="所属账号">
          <el-select
            :model-value="accountFilter"
            :loading="accountLoading"
            placeholder="全部账号"
            filterable
            clearable
            aria-label="筛选所属账号"
            data-testid="tasks-account-filter"
            @change="value => changeFilters({ account_id: value || undefined })"
          >
            <el-option
              v-if="accountFilter && !accountMap.has(accountFilter)"
              :label="accountFilter"
              :value="accountFilter"
            />
            <el-option
              v-for="account in accounts"
              :key="account.id"
              :label="
                account.email
                  ? `${account.name || account.id} · ${account.email}`
                  : account.name || account.id
              "
              :value="account.id"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="任务状态">
          <el-select
            :model-value="statusFilter"
            placeholder="全部状态"
            clearable
            aria-label="筛选任务状态"
            data-testid="tasks-status-filter"
            @change="value => changeFilters({ status: value || undefined })"
          >
            <el-option
              v-for="option in statusOptions"
              :key="option.value"
              :label="option.label"
              :value="option.value"
            />
          </el-select>
        </el-form-item>
        <el-button
          class="tasks-reset"
          data-testid="tasks-reset-filters"
          @click="changeFilters({ account_id: undefined, status: undefined })"
        >
          重置筛选
        </el-button>
      </el-form>
      <el-alert
        v-if="accountError"
        title="账号列表未能更新，可继续按任务状态筛选"
        :description="accountError"
        type="warning"
        :closable="false"
        show-icon
        data-testid="tasks-accounts-error"
      />
    </section>

    <section class="panel-card tasks-table-card">
      <el-alert
        v-if="listError"
        title="任务列表未能更新"
        :description="listError"
        type="error"
        :closable="false"
        show-icon
        data-testid="tasks-list-error"
      />
      <PureTableBar title="任务列表" :columns="columns" @refresh="loadJobs">
        <template #buttons>
          <span class="panel-muted tasks-count" data-testid="tasks-total">
            共 {{ total === null ? "—" : numberText(total) }} 条
          </span>
        </template>
        <template #default="{ size, dynamicColumns }">
          <pure-table
            :data="visibleJobs"
            :columns="dynamicColumns"
            :loading="listLoading"
            :size="size"
            row-key="id"
            align-whole="left"
            data-testid="tasks-table"
          >
            <template #job="{ row }">
              <strong class="tasks-cell-title">{{
                kindNames[row.kind]
              }}</strong>
              <div class="cell-secondary mono">{{ row.id }}</div>
            </template>
            <template #account="{ row }">
              <span>{{ accountName(row.account_id) }}</span>
              <div class="cell-secondary">
                {{
                  accountMap.get(row.account_id)?.email ||
                  accountMap.get(row.account_id)?.name ||
                  row.account_id
                }}
              </div>
            </template>
            <template #status="{ row }">
              <JobStatus :status="row.status" />
            </template>
            <template #stage="{ row }">
              <span>{{ stageText(row.stage) }}</span>
              <div class="cell-secondary tasks-message">
                {{ row.message || "—" }}
              </div>
              <div v-if="row.error" class="tasks-error-text">
                {{ row.error.code }}：{{ row.error.message }}
              </div>
              <div
                v-if="cancelRequested.has(row.id) && !terminal(row)"
                class="cell-secondary"
              >
                已请求取消，等待后台确认
              </div>
            </template>
            <template #createdAt="{ row }">
              {{ dateText(row.created_at) }}
            </template>
            <template #actions="{ row }">
              <div class="inline-items tasks-row-actions">
                <el-button
                  link
                  type="primary"
                  :data-testid="`task-detail-${row.id}`"
                  @click="openDetail(row.id)"
                >
                  详情
                </el-button>
                <router-link
                  v-if="successfulSearch(row)"
                  :to="{ path: '/search', query: { job: row.id } }"
                  class="tasks-link"
                  :data-testid="`task-result-${row.id}`"
                >
                  结果
                </router-link>
                <el-button
                  v-if="!terminal(row)"
                  link
                  type="warning"
                  :loading="cancelling[row.id]"
                  :disabled="cancelRequested.has(row.id)"
                  :data-testid="`task-cancel-${row.id}`"
                  @click="cancelJob(row)"
                >
                  {{ cancelRequested.has(row.id) ? "取消中" : "取消" }}
                </el-button>
                <el-button
                  v-else
                  link
                  type="danger"
                  :loading="deleting[row.id]"
                  :disabled="Boolean(retryingId || exporting[row.id])"
                  :data-testid="`task-delete-${row.id}`"
                  @click="deleteJob(row)"
                >
                  删除
                </el-button>
              </div>
            </template>
            <template #empty>
              <el-empty
                :description="
                  listError
                    ? '暂时无法读取任务列表'
                    : accountFilter || statusFilter
                      ? '没有符合筛选条件的任务'
                      : '还没有后台任务'
                "
                :image-size="90"
              />
            </template>
          </pure-table>
        </template>
      </PureTableBar>
      <div class="tasks-table-footer">
        <p class="panel-muted" aria-live="polite">
          {{
            tasks.active.length
              ? `正在跟踪 ${numberText(tasks.active.length)} 个后台任务`
              : "当前没有正在跟踪的后台任务"
          }}
        </p>
        <div class="panel-pagination tasks-pagination">
          <el-pagination
            v-if="total !== null"
            :current-page="currentPage"
            :page-size="pageSize"
            :page-sizes="pageSizes"
            :total="total ?? 0"
            :disabled="listLoading"
            :pager-count="5"
            layout="total, sizes, prev, pager, next"
            background
            data-testid="tasks-pagination"
            @update:current-page="
              page =>
                updateQuery({ page: page === 1 ? undefined : String(page) })
            "
            @update:page-size="
              size => updateQuery({ limit: String(size), page: undefined })
            "
          />
        </div>
      </div>
    </section>

    <el-drawer
      :model-value="pageActive && Boolean(selectedId)"
      title="任务详情"
      size="min(760px, 100vw)"
      destroy-on-close
      data-testid="task-detail-drawer"
      @update:model-value="value => !value && closeDetail()"
    >
      <div class="tasks-detail">
        <div class="panel-toolbar tasks-detail-toolbar">
          <span class="panel-muted mono">{{ selectedId }}</span>
          <el-button
            size="small"
            :loading="detailLoading || accountLoading"
            data-testid="task-detail-refresh"
            @click="
              loadDetail(selectedId);
              loadAccounts();
            "
          >
            刷新详情
          </el-button>
        </div>
        <el-alert
          v-if="tasks.pollingError || restoreError"
          title="任务状态同步提示"
          :description="tasks.pollingError || restoreError"
          type="warning"
          :closable="false"
          show-icon
          data-testid="task-detail-polling-error"
        />
        <el-alert
          v-if="detailError"
          title="任务详情未能更新"
          :description="detailError"
          type="error"
          :closable="false"
          show-icon
          data-testid="task-detail-error"
        />
        <el-skeleton v-if="detailLoading && !selectedJob" :rows="7" animated />
        <template v-if="selectedJob">
          <JobProgress :job="selectedJob" data-testid="task-detail-progress" />
          <el-alert
            v-if="cancelRequested.has(selectedJob.id) && !terminal(selectedJob)"
            title="取消请求已发送，正在等待后台确认"
            description="任务状态会继续同步，后台确认结束后才会停止。"
            type="info"
            :closable="false"
            show-icon
            data-testid="task-cancel-pending"
          />
          <el-descriptions :column="1" border class="tasks-descriptions">
            <el-descriptions-item label="所属账号">
              {{ accountName(selectedJob.account_id) }}
              <div class="cell-secondary mono">
                {{ selectedJob.account_id }}
              </div>
            </el-descriptions-item>
            <el-descriptions-item label="当前阶段">
              {{ stageText(selectedJob.stage) }}
              <span
                v-if="stageNames[selectedJob.stage]"
                class="panel-muted mono"
              >
                （{{ selectedJob.stage }}）
              </span>
            </el-descriptions-item>
            <el-descriptions-item label="创建时间">
              {{ dateText(selectedJob.created_at) }}
            </el-descriptions-item>
            <el-descriptions-item label="更新时间">
              {{ dateText(selectedJob.updated_at) }}
            </el-descriptions-item>
            <el-descriptions-item label="结束时间">
              {{ dateText(selectedJob.finished_at) }}
            </el-descriptions-item>
          </el-descriptions>

          <div class="inline-items tasks-detail-actions">
            <el-button
              v-if="!terminal(selectedJob)"
              type="warning"
              plain
              :loading="cancelling[selectedJob.id]"
              :disabled="cancelRequested.has(selectedJob.id)"
              data-testid="task-detail-cancel"
              @click="cancelJob(selectedJob)"
            >
              {{
                cancelRequested.has(selectedJob.id)
                  ? "正在等待取消"
                  : "取消任务"
              }}
            </el-button>
            <template v-if="successfulSearch(selectedJob)">
              <router-link
                :to="{ path: '/search', query: { job: selectedJob.id } }"
                data-testid="task-detail-result"
              >
                <el-button type="primary">查看查询结果</el-button>
              </router-link>
              <el-button
                :loading="exporting[selectedJob.id] === 'csv'"
                :disabled="
                  Boolean(exporting[selectedJob.id] || deleting[selectedJob.id])
                "
                data-testid="task-export-csv"
                @click="exportJob(selectedJob, 'csv')"
              >
                导出 CSV
              </el-button>
              <el-button
                :loading="exporting[selectedJob.id] === 'json'"
                :disabled="
                  Boolean(exporting[selectedJob.id] || deleting[selectedJob.id])
                "
                data-testid="task-export-json"
                @click="exportJob(selectedJob, 'json')"
              >
                导出 JSON
              </el-button>
            </template>
            <el-button
              v-if="terminal(selectedJob)"
              type="danger"
              plain
              :loading="deleting[selectedJob.id]"
              :disabled="Boolean(retryingId || exporting[selectedJob.id])"
              data-testid="task-detail-delete"
              @click="deleteJob(selectedJob)"
            >
              删除任务
            </el-button>
          </div>

          <el-alert
            v-if="selectedJob.error?.code === 'download_pending'"
            title="下载文件仍在生成"
            description="使用原参数重新提交后，后端会尝试继续等待已有下载；这会创建一条新任务记录。"
            type="warning"
            :closable="false"
            show-icon
          />
          <section v-if="selectedJob.kind === 'search'" class="tasks-request">
            <h3>查询参数</h3>
            <p v-if="recoveryLoading" class="panel-muted" role="status">
              正在从已保存结果读取查询参数…
            </p>
            <el-alert
              v-if="recoveryError"
              title="原始参数读取失败"
              :description="recoveryError"
              type="warning"
              :closable="false"
              show-icon
            >
              <el-button
                text
                type="primary"
                data-testid="task-recover-parameters"
                @click="recoverRequest"
              >
                重新读取已保存结果
              </el-button>
            </el-alert>
            <template v-if="selectedRequest">
              <ValueViewer :value="selectedRequest" label="原始查询参数" />
              <template v-if="terminal(selectedJob)">
                <p class="panel-muted tasks-retry-hint">
                  重新提交会创建新任务，可能消耗查询或下载额度。
                </p>
                <p
                  v-if="retryBlockedReason(selectedJob)"
                  class="panel-muted tasks-retry-hint"
                  data-testid="task-retry-blocked"
                >
                  {{ retryBlockedReason(selectedJob) }}
                </p>
                <el-button
                  type="primary"
                  plain
                  :loading="retryingId === selectedJob.id"
                  :disabled="
                    Boolean(
                      retryBlockedReason(selectedJob) ||
                        retryingId ||
                        deleting[selectedJob.id]
                    )
                  "
                  data-testid="task-retry-search"
                  @click="retrySearch(selectedJob)"
                >
                  {{ retryLabel(selectedJob) }}
                </el-button>
              </template>
            </template>
            <div
              v-else-if="!recoveryLoading"
              class="tasks-missing-request"
              data-testid="task-missing-request"
            >
              <p class="panel-muted">
                未找到完整的原始查询参数，无法直接重试。可前往搜索页填写新查询。
              </p>
              <router-link to="/search" class="tasks-link"
                >打开搜索页</router-link
              >
            </div>
          </section>
          <ValueViewer
            v-if="selectedJob.result"
            :value="selectedJob.result"
            label="任务返回数据"
            data-testid="task-result-summary"
          />
        </template>
        <el-empty
          v-else-if="!detailLoading"
          description="未能载入此任务，请检查任务 ID 或刷新重试"
          :image-size="100"
        />
      </div>
    </el-drawer>
  </PanelPage>
</template>

<style scoped>
.tasks-filters {
  display: flex;
  flex-wrap: wrap;
  gap: 16px;
  align-items: flex-end;
}

.tasks-filters :deep(.el-form-item) {
  width: 240px;
  max-width: 100%;
  margin-bottom: 0;
}

.tasks-filters :deep(.el-select) {
  width: 100%;
}

.tasks-filter-card > .el-alert {
  margin-top: 16px;
}

.tasks-table-card {
  min-width: 0;
}

.tasks-cell-title {
  font-weight: 500;
}

.tasks-message,
.tasks-error-text {
  overflow-wrap: anywhere;
  white-space: pre-wrap;
}

.tasks-error-text {
  margin-top: 4px;
  font-size: 12px;
  line-height: 1.6;
  color: var(--el-color-danger);
}

.tasks-link {
  font-size: 13px;
  color: var(--el-color-primary);
}

.tasks-link:hover {
  text-decoration: underline;
}

.tasks-row-actions :deep(.el-button + .el-button),
.tasks-detail-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.tasks-table-footer {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  align-items: center;
  justify-content: space-between;
  margin-top: 18px;
}

.tasks-pagination {
  max-width: 100%;
  margin-top: 0;
}

.tasks-detail {
  display: flex;
  flex-direction: column;
  gap: 18px;
  min-width: 0;
}

.tasks-detail-toolbar {
  margin-bottom: 0;
}

.tasks-detail-toolbar .mono {
  overflow-wrap: anywhere;
}

.tasks-descriptions :deep(.el-descriptions__label) {
  width: 100px;
}

.tasks-request h3 {
  margin-bottom: 12px;
  font-size: 15px;
  font-weight: 600;
  color: var(--el-text-color-primary);
}

.tasks-retry-hint {
  margin-bottom: 10px;
}

.tasks-missing-request {
  padding: 14px;
  line-height: 1.8;
  background: var(--el-fill-color-light);
  border-radius: 8px;
}

@media (width <= 768px) {
  .tasks-filters :deep(.el-form-item) {
    flex: 1 1 180px;
    width: auto;
  }

  .tasks-table-footer {
    align-items: flex-start;
  }

  .tasks-pagination {
    justify-content: flex-start;
    width: 100%;
  }
}
</style>
