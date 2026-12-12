<script setup lang="ts">
import { computed, h, onActivated, onMounted, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { ElButton, type Column } from "element-plus";
import { usePanelFullscreen } from "@/utils/fullscreen";
import {
  api,
  downloadExport,
  type Account,
  type PoolSummary,
  type SearchRequest,
  type SearchResult
} from "@/api/panel";
import { useTaskStore } from "@/store/modules/tasks";
import { sessionScope } from "@/utils/session";
import { storageLocal } from "@/utils/storage";
import {
  cellText,
  dateText,
  notifyError,
  notifyWarning,
  numberText,
  terminal
} from "@/utils/panel";
import PanelPage from "@/components/PanelPage.vue";
import JobProgress from "@/components/JobProgress.vue";
import ValueViewer from "@/components/ValueViewer.vue";
import SearchIcon from "~icons/ri/search-line";
import DownloadIcon from "~icons/ri/download-2-line";
import ColumnsIcon from "~icons/ri/layout-column-line";
import FullscreenIcon from "~icons/ri/fullscreen-line";

defineOptions({ name: "FofaSearch" });
const route = useRoute();
const router = useRouter();
const tasks = useTaskStore();
const accounts = ref<Account[]>([]);
const pool = ref<PoolSummary | null>(null);
const queryRules = ref<{ threshold: number; maxPageSize: number } | null>(null);
const starting = ref(false);
const loadingResult = ref(false);
const exporting = ref("");
const errorMessage = ref("");
const jobId = ref("");
const result = ref<SearchResult | null>(null);
const resultJobId = ref("");
const visibleFields = ref<string[]>([]);
const resultPane = ref<HTMLElement>();
const { isFullscreen, toggle } = usePanelFullscreen(resultPane);
const rowHeight = ref(44);
const detailIndex = ref<number | null>(null);
let resultGeneration = 0;
const storageKey = `fofa-panel.search:${sessionScope()}`;
const defaults = {
  account_id: "",
  query: "",
  fields: ["host", "ip", "port", "title"],
  page: 1,
  size: 50,
  full: false
};
const saved = storageLocal().getItem<Record<string, any>>(storageKey) ?? {};
const form = reactive({
  ...defaults,
  ...saved.form,
  fields: Array.isArray(saved.form?.fields)
    ? saved.form.fields
    : defaults.fields
});
const selectedAccount = computed(() =>
  accounts.value.find(account => account.id === form.account_id)
);
const currentJob = computed(() => tasks.jobs[jobId.value]);
const running = computed(() => currentJob.value && !terminal(currentJob.value));
const mode = computed(() =>
  queryRules.value
    ? form.size > queryRules.value.threshold
      ? "download"
      : "direct"
    : null
);
const fieldOptions = computed(() =>
  Array.from(
    new Set([
      ...defaults.fields,
      "domain",
      "country",
      "city",
      "protocol",
      "server",
      "header",
      "body",
      "cert",
      "banner",
      "tls.version",
      "cert.subject.org",
      ...(selectedAccount.value?.quota?.fields?.map(item => item.field) || []),
      ...form.fields
    ])
  )
);
const fieldForbidden = (field: string) =>
  mode.value === "download" &&
  selectedAccount.value?.quota?.fields?.some(
    item => item.field === field && item.have_perm === false
  );
const canStart = computed(
  () =>
    !!queryRules.value &&
    !starting.value &&
    (form.account_id
      ? selectedAccount.value?.enabled &&
        selectedAccount.value?.logged_in &&
        !tasks.busy(form.account_id)
      : accounts.value.some(
          account =>
            account.enabled && account.logged_in && !tasks.busy(account.id)
        ))
);

function persist() {
  storageLocal().setItem(storageKey, { form, job: jobId.value });
}
watch(form, persist, { deep: true });
watch(jobId, persist);
function setForm(request: SearchRequest) {
  Object.assign(form, {
    ...defaults,
    ...request,
    fields: request.fields?.slice() || defaults.fields.slice()
  });
}
function requestFromResult(value: SearchResult): SearchRequest {
  return {
    account_id:
      tasks.requests[resultJobId.value || jobId.value]?.account_id ?? "",
    query: value.query,
    fields: value.fields.slice(),
    page: value.page,
    size: value.size,
    full: value.full
  };
}
function requestFromForm(): SearchRequest {
  return {
    account_id: form.account_id,
    query: form.query.trim(),
    fields: form.fields.slice(),
    page: form.page,
    size: form.size,
    full: form.full
  };
}
let contextRequest: Promise<void> | undefined;
function loadAccounts() {
  if (contextRequest) return contextRequest;
  contextRequest = Promise.all([api.accounts(), api.pool(), api.settings()])
    .then(([listed, summary, settings]) => {
      accounts.value = listed.accounts;
      pool.value = summary;
      queryRules.value = {
        threshold: settings.query_threshold ?? 50,
        maxPageSize: settings.max_page_size ?? 3000
      };
      if (!accounts.value.some(account => account.id === form.account_id))
        form.account_id = "";
    })
    .catch(notifyError)
    .finally(() => {
      contextRequest = undefined;
    });
  return contextRequest;
}
watch(() => tasks.completedVersion, loadAccounts);
onActivated(loadAccounts);

async function fetchResult(id: string) {
  const generation = ++resultGeneration;
  loadingResult.value = true;
  try {
    const value = await api.result(id);
    if (generation !== resultGeneration || jobId.value !== id) return;
    result.value = value;
    resultJobId.value = id;
    visibleFields.value = value.fields.slice();
    setForm(requestFromResult(value));
    errorMessage.value = "";
  } catch (error) {
    if (generation === resultGeneration)
      errorMessage.value =
        error instanceof Error ? error.message : "结果读取失败";
  } finally {
    if (generation === resultGeneration) loadingResult.value = false;
  }
}
watch(
  () => currentJob.value?.status,
  status => {
    if (status === "succeeded" && resultJobId.value !== jobId.value)
      fetchResult(jobId.value);
  }
);
async function openJob(id: string) {
  if (id === jobId.value && tasks.jobs[id]) {
    if (tasks.jobs[id].status === "succeeded" && !result.value)
      await fetchResult(id);
    return;
  }
  resultGeneration++;
  jobId.value = id;
  result.value = null;
  resultJobId.value = "";
  loadingResult.value = false;
  errorMessage.value = "";
  try {
    const job = await tasks.load(id);
    if (jobId.value !== id) return;
    if (job.kind !== "search") {
      errorMessage.value = "此任务没有搜索结果，请在任务管理中查看";
      return;
    }
    if (tasks.requests[id]) setForm(tasks.requests[id]);
    if (
      job.status === "succeeded" &&
      resultJobId.value !== id &&
      !loadingResult.value
    )
      await fetchResult(id);
  } catch (error) {
    if (jobId.value === id)
      errorMessage.value =
        error instanceof Error ? error.message : "任务读取失败";
  }
}
watch(
  () => [route.name, route.query.job],
  () => {
    if (route.name === "FofaSearch" && typeof route.query.job === "string")
      openJob(route.query.job);
  },
  { immediate: true }
);
onMounted(async () => {
  await loadAccounts();
  try {
    await tasks.restore();
  } catch (error) {
    notifyError(error);
  }
  if (!route.query.job && saved.job) await openJob(saved.job);
});

async function submit(request = requestFromForm(), resume = false) {
  if (starting.value) return;
  if (!queryRules.value) {
    notifyWarning("请先刷新查询设置");
    return;
  }
  if (
    !Number.isSafeInteger(request.size) ||
    request.size < 1 ||
    request.size > queryRules.value.maxPageSize
  ) {
    notifyWarning(
      `每页条数须在 1–${numberText(queryRules.value.maxPageSize)} 之间`
    );
    return;
  }
  if (!request.query.trim()) {
    notifyWarning("请输入 FOFA 查询语句");
    return;
  }
  const account = accounts.value.find(item => item.id === request.account_id);
  const availableForRequest = (item: Account) =>
    item.logged_in && (item.enabled || (resume && item.quota_disabled));
  if (request.account_id && (!account || !availableForRequest(account))) {
    notifyWarning("请选择已启用且已登录的账号");
    return;
  }
  if (!request.account_id && !accounts.value.some(availableForRequest)) {
    notifyWarning("账号池中没有已启用且已登录的账号");
    return;
  }
  if (!resume && account && tasks.busy(account.id)) {
    notifyWarning("该账号已有任务正在执行，请等待或在任务管理中取消");
    return;
  }
  if (!request.fields?.length) {
    notifyWarning("请至少选择一个字段");
    return;
  }
  if (
    (request.fields.includes("body") && request.size > 500) ||
    (request.fields.some(field => ["cert", "banner"].includes(field)) &&
      request.size > 2000)
  ) {
    notifyWarning("body 最多 500 条，cert/banner 最多 2000 条");
    return;
  }
  starting.value = true;
  errorMessage.value = "";
  try {
    const job = await tasks.submitSearch(request);
    resultGeneration++;
    result.value = null;
    resultJobId.value = "";
    jobId.value = job.id;
    await router.replace({ path: "/search/index", query: { job: job.id } });
    // An idempotent retry may immediately return a completed job.
    if (job.status === "succeeded") await fetchResult(job.id);
  } catch (error) {
    errorMessage.value = error instanceof Error ? error.message : "提交失败";
  } finally {
    starting.value = false;
  }
}
async function resumeSubmission() {
  if (!tasks.pending) return;
  const request = JSON.parse(JSON.stringify(tasks.pending.request));
  setForm(request);
  await submit(request, true);
}
async function retryTask() {
  const request = tasks.requests[jobId.value];
  if (request) {
    setForm(request);
    await submit(request);
  }
}
async function cancelTask() {
  try {
    await tasks.cancel(jobId.value);
  } catch (error) {
    notifyError(error);
  }
}
async function goPage(page: number) {
  if (
    !result.value ||
    page === result.value.page ||
    starting.value ||
    running.value
  )
    return;
  const request = { ...requestFromResult(result.value), page };
  setForm(request);
  await submit(request);
}
async function exportFile(format: "csv" | "json") {
  if (!resultJobId.value || exporting.value) return;
  exporting.value = format;
  try {
    await downloadExport(resultJobId.value, format);
  } catch (error) {
    notifyError(error);
  } finally {
    exporting.value = "";
  }
}
const tableData = computed(
  () =>
    result.value?.results.map((values, index) => ({
      id: index,
      index: (result.value.page - 1) * result.value.size + index + 1,
      values
    })) || []
);
const tableColumns = computed<Column[]>(() => {
  if (!result.value) return [];
  return [
    { key: "__index", dataKey: "index", title: "#", width: 72, fixed: true },
    ...result.value.fields.flatMap((field, index) =>
      visibleFields.value.includes(field)
        ? [
            {
              key: field,
              dataKey: field,
              title: field,
              width: [
                "title",
                "host",
                "header",
                "body",
                "cert",
                "banner"
              ].includes(field)
                ? 290
                : field === "port"
                  ? 92
                  : 190,
              cellRenderer: ({ rowData }) => {
                const text = cellText(rowData.values[index]);
                return h(
                  "span",
                  { class: "result-cell", title: text.slice(0, 500) },
                  text.slice(0, 1000) || "—"
                );
              }
            }
          ]
        : []
    ),
    {
      key: "__actions",
      title: "操作",
      width: 80,
      fixed: "right",
      cellRenderer: ({ rowData }) =>
        h(
          ElButton,
          {
            link: true,
            type: "primary",
            onClick: () => (detailIndex.value = rowData.id)
          },
          () => "详情"
        )
    }
  ] as Column[];
});
</script>

<template>
  <PanelPage
    title="搜索与结果"
    description="使用账号的 FOFA Web 登录态检索资产，查询结果自动保存。"
  >
    <template #actions
      ><el-button @click="loadAccounts">刷新账号与设置</el-button
      ><el-button @click="router.push('/tasks')">任务管理</el-button></template
    >
    <div class="panel-card search-form-card">
      <div class="search-card-title">
        <div class="inline-items">
          <IconifyIconOffline :icon="SearchIcon" />
          <h2>创建资产查询</h2>
        </div>
        <el-tag
          v-if="queryRules"
          :type="mode === 'direct' ? 'primary' : 'warning'"
          effect="plain"
          data-testid="search-mode"
          >{{
            mode === "direct"
              ? `直接查询 · ≤ ${numberText(queryRules.threshold)} 条`
              : `官网下载 · > ${numberText(queryRules.threshold)} 条`
          }}</el-tag
        >
      </div>
      <el-form label-position="top" @submit.prevent="submit()">
        <div class="query-account-row">
          <el-form-item label="查询语句" class="query-field"
            ><el-input
              v-model="form.query"
              type="textarea"
              :rows="3"
              placeholder='例如：domain="example.com"'
              class="query-editor"
              data-testid="search-query"
              @keydown.ctrl.enter.prevent="submit()"
            />
            <div class="field-hint">
              支持 FOFA 搜索语法 · Ctrl + Enter 提交
            </div></el-form-item
          >
          <div class="account-field">
            <el-form-item label="使用账号"
              ><el-select
                v-model="form.account_id"
                placeholder="选择 FOFA 账号"
                filterable
                style="width: 100%"
                data-testid="search-account"
                ><el-option label="自动账号池" value="" />
                <el-option
                  v-for="account in accounts"
                  :key="account.id"
                  :value="account.id"
                  :label="account.name || account.email || account.id"
                  :disabled="!account.enabled"
                  ><div class="account-option">
                    <span>{{
                      account.name || account.email || account.id
                    }}</span
                    ><small>{{
                      !account.enabled
                        ? "已停用"
                        : account.logged_in
                          ? "有登录态"
                          : "未登录"
                    }}</small>
                  </div></el-option
                ></el-select
              ></el-form-item
            >
            <div class="account-quota">
              <span>可用数据额度</span
              ><strong>{{
                numberText(
                  form.account_id
                    ? selectedAccount?.quota?.available
                    : pool?.remaining_data
                )
              }}</strong
              ><small v-if="!form.account_id"
                >{{ pool?.available_accounts ?? 0 }} 个可用账号</small
              ><small v-else-if="selectedAccount?.quota"
                >更新于 {{ dateText(selectedAccount.quota.checked_at) }}</small
              ><router-link v-else to="/accounts"
                >前往账号管理登录 / 刷新额度 →</router-link
              >
            </div>
          </div>
        </div>
        <div class="search-options">
          <el-form-item label="返回字段" class="fields-select"
            ><el-select
              v-model="form.fields"
              multiple
              filterable
              allow-create
              default-first-option
              collapse-tags
              collapse-tags-tooltip
              :max-collapse-tags="4"
              style="width: 100%"
              data-testid="search-fields"
              ><el-option
                v-for="field in fieldOptions"
                :key="field"
                :label="field + (fieldForbidden(field) ? '（无下载权限）' : '')"
                :value="field"
                :disabled="fieldForbidden(field)" /></el-select
          ></el-form-item>
          <el-form-item label="每页条数"
            ><el-input-number
              v-model="form.size"
              :min="1"
              :max="queryRules?.maxPageSize"
              :precision="0"
              :step="1"
              controls-position="right"
              data-testid="search-size"
          /></el-form-item>
          <el-form-item label="页码"
            ><el-input-number
              v-model="form.page"
              :min="1"
              :max="1000000"
              controls-position="right"
              data-testid="search-page"
          /></el-form-item>
          <el-form-item label="数据范围"
            ><el-switch
              v-model="form.full"
              active-text="全部"
              inactive-text="最近一年"
              data-testid="search-full"
          /></el-form-item>
        </div>
        <div class="search-submit-row">
          <div class="search-estimate">
            请求 {{ form.size }} 条 · 第 {{ form.page }} 页
          </div>
          <el-button
            type="primary"
            native-type="submit"
            :loading="starting"
            :disabled="!canStart"
            size="large"
            data-testid="start-search"
            ><IconifyIconOffline
              :icon="SearchIcon"
              class="mr-2"
            />开始搜索</el-button
          >
        </div>
      </el-form>
    </div>
    <el-alert v-if="tasks.pending" type="warning" :closable="false" show-icon
      ><template #title
        >有 {{ tasks.pendingCount }} 次提交尚未确认结果</template
      >
      <div class="inline-items">
        <span>恢复会沿用原幂等键，避免重复创建同一任务。</span
        ><el-button
          size="small"
          :loading="starting"
          data-testid="resume-submission"
          @click="resumeSubmission"
          >恢复上次提交</el-button
        >
      </div></el-alert
    >
    <el-alert
      v-if="errorMessage"
      type="error"
      :title="errorMessage"
      show-icon
      :closable="false"
      data-testid="search-error"
    />
    <el-alert
      v-if="tasks.pollingError"
      type="warning"
      :title="tasks.pollingError"
      description="后台任务仍在执行，页面将继续尝试读取状态。"
      :closable="false"
    />
    <JobProgress
      v-if="currentJob"
      :job="currentJob"
      cancellable
      @cancel="cancelTask"
    />
    <div v-if="currentJob?.status === 'failed'" class="inline-items">
      <el-button
        v-if="tasks.requests[jobId]"
        :disabled="starting || tasks.busy(currentJob.account_id)"
        data-testid="retry-search"
        @click="retryTask"
        >{{
          currentJob.error?.code === "download_pending"
            ? "继续等待下载"
            : "重新提交查询"
        }}</el-button
      ><el-button
        v-if="
          ['session_expired', 'not_logged_in'].includes(currentJob.error?.code)
        "
        @click="router.push('/accounts')"
        >前往账号管理重新登录</el-button
      ><el-button @click="router.push('/tasks')">查看任务详情</el-button>
    </div>

    <div
      ref="resultPane"
      v-loading="loadingResult"
      class="panel-card result-panel"
    >
      <div class="panel-toolbar">
        <div class="result-heading">
          <h2>查询结果</h2>
          <template v-if="result"
            ><el-tag
              size="small"
              :type="result.mode === 'direct' ? 'primary' : 'warning'"
              >{{ result.mode === "direct" ? "直接查询" : "官网下载" }}</el-tag
            ><el-tag v-if="result.reused_download" size="small" type="success"
              >已复用下载</el-tag
            ><span class="panel-muted" data-testid="result-count"
              >{{ result.mode === "download" ? "已下载" : "总计" }}
              {{ numberText(result.total) }} 条 · 本页
              {{ result.returned }} 条</span
            ></template
          >
        </div>
        <div v-if="result" class="inline-items">
          <el-popover
            placement="bottom"
            :width="230"
            trigger="click"
            :append-to="isFullscreen ? resultPane : 'body'"
            ><template #reference
              ><el-button :icon="ColumnsIcon" aria-label="结果列设置"
                >列设置</el-button
              ></template
            ><el-checkbox-group
              v-model="visibleFields"
              class="columns-checklist"
              ><el-checkbox
                v-for="field in result.fields"
                :key="field"
                :value="field"
                >{{ field }}</el-checkbox
              ></el-checkbox-group
            ></el-popover
          ><el-select
            v-model="rowHeight"
            :append-to="isFullscreen ? resultPane : 'body'"
            style="width: 90px"
            aria-label="表格密度"
            ><el-option label="紧凑" :value="36" /><el-option
              label="默认"
              :value="44" /><el-option label="宽松" :value="54" /></el-select
          ><el-button
            :icon="FullscreenIcon"
            :title="isFullscreen ? '退出全屏' : '全屏表格'"
            @click="toggle"
          /><el-button
            :loading="loadingResult"
            @click="fetchResult(resultJobId)"
            >重读结果</el-button
          ><el-button
            :icon="DownloadIcon"
            :loading="exporting === 'csv'"
            data-testid="export-csv"
            @click="exportFile('csv')"
            >CSV</el-button
          ><el-button
            :loading="exporting === 'json'"
            data-testid="export-json"
            @click="exportFile('json')"
            >JSON</el-button
          >
        </div>
      </div>
      <template v-if="result"
        ><div class="result-query mono">{{ result.query }}</div>
        <el-alert
          v-for="warning in result.warnings || []"
          :key="warning"
          :title="warning"
          type="warning"
          :closable="false"
          class="mb-3"
        />
        <div
          v-if="result.returned"
          class="result-grid"
          :class="{ 'result-grid-full': isFullscreen }"
          data-testid="result-table"
        >
          <el-auto-resizer
            ><template #default="{ height, width }"
              ><el-table-v2
                :columns="tableColumns"
                :data="tableData"
                :width="width"
                :height="height"
                :row-height="rowHeight"
                :header-height="44"
                row-key="id"
                fixed /></template
          ></el-auto-resizer>
        </div>
        <el-empty v-else description="本页没有匹配的资产" />
        <div class="result-footer">
          <span class="panel-muted"
            >翻页会发起查询或读取下载 · 导出当前页已保存的数据</span
          ><el-pagination
            v-if="result.mode === 'direct'"
            :current-page="result.page"
            :page-size="result.size"
            :total="result.total"
            :disabled="starting || Boolean(running)"
            layout="total, prev, pager, next, jumper"
            @current-change="goPage"
          />
          <div v-else class="inline-items" data-testid="download-pagination">
            <el-button
              :disabled="result.page <= 1 || starting || Boolean(running)"
              @click="goPage(result.page - 1)"
              >上一页</el-button
            >
            <span class="panel-muted">第 {{ result.page }} 页</span>
            <el-button
              :disabled="
                result.returned < result.size || starting || Boolean(running)
              "
              @click="goPage(result.page + 1)"
              >下一页</el-button
            >
          </div>
        </div></template
      >
      <el-empty
        v-else
        :description="
          running
            ? '查询正在进行，完成后将在这里显示结果'
            : '输入查询语句，开始你的第一次资产检索'
        "
        :image-size="110"
        ><el-button
          v-if="currentJob?.status === 'succeeded'"
          @click="fetchResult(jobId)"
          >重新读取结果</el-button
        ><span v-else class="panel-muted"
          >也可以从任务管理打开已保存的查询。</span
        ></el-empty
      >
    </div>
    <el-drawer
      :model-value="detailIndex !== null"
      append-to-body
      :append-to="isFullscreen ? resultPane : 'body'"
      :title="`资产详情 · 第 ${detailIndex === null || !result ? '' : (result.page - 1) * result.size + detailIndex + 1} 条`"
      size="620px"
      @close="detailIndex = null"
      ><template v-if="detailIndex !== null && result"
        ><ValueViewer
          v-for="(field, index) in result.fields"
          :key="field"
          :label="field"
          :value="result.results[detailIndex]?.[index]" /></template
    ></el-drawer>
  </PanelPage>
</template>

<style scoped>
.search-card-title {
  display: flex;
  justify-content: space-between;
  align-items: center;
  margin-bottom: 22px;
  gap: 12px;
}
.search-card-title h2 {
  margin: 0;
}
.search-card-title .inline-items {
  font-size: 19px;
  color: var(--el-color-primary);
}
.search-card-title h2 {
  color: var(--el-text-color-primary);
}
.query-account-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 285px;
  gap: 24px;
}
.query-field {
  min-width: 0;
}
.query-editor :deep(textarea) {
  font-family: Consolas, monospace;
  font-size: 14px;
  line-height: 1.7;
  padding: 12px 14px;
}
.account-option {
  display: flex;
  justify-content: space-between;
  gap: 20px;
}
.account-option small {
  color: var(--el-text-color-secondary);
}
.account-quota {
  border-radius: 7px;
  background: var(--el-fill-color-light);
  padding: 10px 12px;
  display: flex;
  align-items: baseline;
  gap: 12px;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--el-text-color-secondary);
  margin-top: -3px;
}
.account-quota strong {
  font-size: 20px;
  color: var(--el-text-color-primary);
  margin-left: auto;
}
.account-quota small {
  font-size: 10px;
  width: 100%;
}
.account-quota a {
  font-size: 11px;
  color: var(--el-color-primary);
}
.search-options {
  display: flex;
  gap: 18px;
  flex-wrap: wrap;
  align-items: flex-start;
}
.fields-select {
  flex: 1;
  min-width: 260px;
}
.search-options :deep(.el-input-number) {
  width: 115px;
}
.search-submit-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 24px;
  padding-top: 14px;
  border-top: 1px solid var(--el-border-color-lighter);
}
.search-estimate {
  font-size: 12px;
  line-height: 1.8;
  color: var(--el-text-color-secondary);
  max-width: 760px;
}
.search-submit-row .el-button {
  min-width: 132px;
  flex-shrink: 0;
}
.result-heading {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}
.result-heading h2 {
  margin: 0;
}
.result-query {
  font-size: 12px;
  background: var(--el-fill-color-light);
  border-radius: 5px;
  padding: 9px 12px;
  margin-bottom: 14px;
  color: var(--el-text-color-regular);
  overflow-wrap: anywhere;
}
.result-grid {
  height: 480px;
  min-width: 0;
}
.result-grid-full {
  height: calc(100vh - 200px);
}
.result-panel:fullscreen {
  padding: 28px;
  overflow: auto;
  background: var(--el-bg-color);
}
.result-footer {
  display: flex;
  justify-content: space-between;
  gap: 16px;
  align-items: center;
  flex-wrap: wrap;
  margin-top: 18px;
  overflow-x: auto;
}
.columns-checklist {
  display: flex;
  flex-direction: column;
  max-height: 360px;
  overflow: auto;
}
.result-grid :deep(.result-cell) {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-family: Consolas, monospace;
  font-size: 12px;
}
.result-grid :deep(.el-table-v2__header-cell) {
  background: var(--el-fill-color-light);
  font-size: 12px;
}
.result-grid :deep(.el-table-v2__row) {
  color: var(--el-text-color-regular);
}
@media (max-width: 1100px) {
  .query-account-row {
    grid-template-columns: minmax(0, 1fr);
  }
  .account-field {
    display: flex;
    align-items: center;
    gap: 18px;
  }
  .account-field .el-form-item {
    min-width: 230px;
    flex: 1;
  }
  .account-quota {
    flex: 1;
  }
  .result-grid {
    height: 420px;
  }
}
@media (max-width: 650px) {
  .account-field {
    display: block;
  }
  .search-submit-row {
    align-items: stretch;
    flex-direction: column;
    gap: 12px;
  }
  .search-card-title {
    align-items: flex-start;
    flex-direction: column;
  }
  .fields-select {
    min-width: 100%;
  }
}
</style>
