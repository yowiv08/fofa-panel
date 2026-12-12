<script setup lang="ts">
import {
  computed,
  nextTick,
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  onMounted,
  reactive,
  ref,
  watch
} from "vue";
import {
  ElMessage,
  ElMessageBox,
  type FormInstance,
  type FormRules
} from "element-plus";
import { useMediaQuery } from "@vueuse/core";
import { PureTable, type TableColumns } from "@pureadmin/table";
import {
  api,
  type Account,
  type AccountCreate,
  type AccountImportResult,
  type AccountLoginInput,
  type AccountPatch,
  type Download,
  type Job
} from "@/api/panel";
import { useTaskStore } from "@/store/modules/tasks";
import {
  dateText,
  kindNames,
  notifyError,
  numberText,
  terminal
} from "@/utils/panel";
import PanelPage from "@/components/PanelPage.vue";
import JobProgress from "@/components/JobProgress.vue";
import JobStatus from "@/components/JobStatus.vue";
import ValueViewer from "@/components/ValueViewer.vue";
import { PureTableBar } from "@/components/RePureTableBar";
import AccountExport from "./AccountExport.vue";

defineOptions({ name: "Accounts" });

const tasks = useTaskStore();
const narrowScreen = useMediaQuery("(max-width: 767px)");
const accounts = ref<Account[]>([]);
const loading = ref(false);
const loaded = ref(false);
const loadError = ref("");
const actionError = ref("");
const restoreError = ref("");
const restoring = ref(false);
const pending = reactive<Record<string, string>>({});
const keyword = ref("");
const enabledFilter = ref("all");
const sessionFilter = ref("all");
const page = ref(1);
const pageSize = ref(10);
const focusedJobId = ref("");
const cancelling = reactive(new Set<string>());
const cancelRequested = reactive(new Set<string>());
const selectedIDs = reactive(new Set<string>());
const batchOpen = ref(false);
const batchTargets = ref<string[]>([]);
const batchOnlyMissing = ref(true);
const batchSubmitting = ref(false);
const batchError = ref("");
const batchCancelling = ref(false);
const batchPage = ref(1);

const hasSession = (account: Account) =>
  Boolean(account.access_token && account.refresh_token);
const canPasswordLogin = (account?: Account | null) =>
  Boolean(account?.email && account?.password);
const accountLabel = (account?: Account | null) =>
  account?.name || account?.email || account?.id || "";
const accountSelectLabel = (account: Account) =>
  account.email || account.name || account.id;
const sessionAllowed = (account: Account) =>
  account.enabled || account.quota_disabled;
const errorText = (error: unknown) =>
  error instanceof Error ? error.message : "操作失败，请稍后重试";
const byteLength = (value: string) => new TextEncoder().encode(value).length;
const invalidSessionToken = (value: string) =>
  !value || byteLength(value) > 8192 || /[\s\0-\x1f\x7f]/.test(value);

function parseTokenText(raw: string): {
  email?: string;
  password?: string;
  access_token: string;
  refresh_token: string;
} | null {
  const line = raw.trim();
  if (!line.includes("---")) return null;
  const parts = line.split("---");
  if (parts.length >= 4) {
    const email = parts[0].trim();
    const password = parts.slice(1, -2).join("---").trim();
    const access = parts[parts.length - 2].trim();
    const refresh = parts[parts.length - 1].trim();
    if (access && refresh) {
      return {
        email: email || undefined,
        password: password || undefined,
        access_token: access,
        refresh_token: refresh
      };
    }
    return null;
  }
  if (parts.length === 2) {
    const left = parts[0].trim();
    const right = parts[1].trim();
    if (left && right && !left.includes("@")) {
      return { access_token: left, refresh_token: right };
    }
  }
  return null;
}
const filteredAccounts = computed(() => {
  const query = keyword.value.trim().toLocaleLowerCase();
  return accounts.value.filter(
    account =>
      (!query ||
        [account.name, account.email, account.id].some(value =>
          value.toLocaleLowerCase().includes(query)
        )) &&
      (enabledFilter.value === "all" ||
        account.enabled === (enabledFilter.value === "enabled")) &&
      (sessionFilter.value === "all" ||
        hasSession(account) === (sessionFilter.value === "saved"))
  );
});
const pageAccounts = computed(() =>
  filteredAccounts.value.slice(
    (page.value - 1) * pageSize.value,
    page.value * pageSize.value
  )
);
const enabledCount = computed(
  () => accounts.value.filter(account => account.enabled).length
);
const sessionCount = computed(() => accounts.value.filter(hasSession).length);
const latestJobs = computed(() => {
  const result: Record<string, Job> = {};
  for (const job of Object.values(tasks.jobs)) {
    const previous = result[job.account_id];
    if (
      !previous ||
      (!terminal(job) && terminal(previous)) ||
      (terminal(job) === terminal(previous) &&
        job.created_at > previous.created_at)
    ) {
      result[job.account_id] = job;
    }
  }
  return result;
});
const focusedJob = computed(() => tasks.jobs[focusedJobId.value]);
const missingCandidates = computed(() =>
  filteredAccounts.value.filter(
    account => !hasSession(account) && canBatchLogin(account)
  )
);
const selectedAccounts = computed(() =>
  accounts.value.filter(account => selectedIDs.has(account.id))
);
const selectedLoginAccounts = computed(() =>
  selectedAccounts.value.filter(canBatchLogin)
);
const batchCandidates = computed(() =>
  selectedAccounts.value.length
    ? selectedLoginAccounts.value
    : missingCandidates.value
);
const pageSelectedCount = computed(
  () => pageAccounts.value.filter(account => selectedIDs.has(account.id)).length
);
const batchJobs = computed(() =>
  (tasks.loginBatch?.job_ids || [])
    .map(id => tasks.jobs[id])
    .filter((job): job is Job => !!job)
);
const activeBatchJobs = computed(() =>
  batchJobs.value.filter(job => !terminal(job))
);
const batchCounts = computed(() => ({
  queued: batchJobs.value.filter(job => job.status === "queued").length,
  running: batchJobs.value.filter(job => job.status === "running").length,
  succeeded: batchJobs.value.filter(job => job.status === "succeeded").length,
  failed: batchJobs.value.filter(job => job.status === "failed").length,
  cancelled: batchJobs.value.filter(job => job.status === "cancelled").length,
  skipped: tasks.loginBatch?.skipped.length || 0
}));
const batchProgress = computed(() => {
  const count = tasks.loginBatch?.job_ids.length || 0;
  return count
    ? Math.round((100 * batchJobs.value.filter(terminal).length) / count)
    : 100;
});
const pageBatchJobs = computed(() =>
  batchJobs.value.slice((batchPage.value - 1) * 10, batchPage.value * 10)
);
const accountNames = computed(
  () =>
    new Map(accounts.value.map(account => [account.id, accountLabel(account)]))
);
const batchBlocked = computed(
  () =>
    !loaded.value ||
    restoring.value ||
    importing.value ||
    editorSaving.value ||
    batchSubmitting.value ||
    !!tasks.pendingBatch
);

function canBatchLogin(account: Account) {
  return (
    sessionAllowed(account) &&
    canPasswordLogin(account) &&
    !accountBusy(account.id)
  );
}
function selectPage(value: boolean) {
  pageAccounts.value.forEach(account =>
    value ? selectedIDs.add(account.id) : selectedIDs.delete(account.id)
  );
}
function selectFiltered() {
  filteredAccounts.value.forEach(account => selectedIDs.add(account.id));
}
function showBatch(ids?: string[], onlyMissing = true) {
  if (batchBlocked.value) return;
  batchTargets.value = ids || batchCandidates.value.map(account => account.id);
  if (!batchTargets.value.length) {
    ElMessage.info("没有可登录的账号");
    return;
  }
  batchOnlyMissing.value = ids
    ? onlyMissing
    : selectedAccounts.value.length === 0;
  batchError.value = "";
  batchOpen.value = true;
}
async function submitBatch(resume = false) {
  if (batchSubmitting.value) return;
  if (
    !resume &&
    (batchTargets.value.length < 1 || batchTargets.value.length > 1000)
  ) {
    batchError.value = "每次请选择 1–1000 个账号";
    return;
  }
  batchSubmitting.value = true;
  batchError.value = "";
  try {
    const accepted = await tasks.startBatch(
      resume
        ? undefined
        : {
            account_ids: batchTargets.value,
            only_missing: batchOnlyMissing.value
          }
    );
    batchOpen.value = false;
    importOpen.value = false;
    selectedIDs.clear();
    batchPage.value = 1;
    ElMessage.success(
      `已提交 ${accepted.jobs.length} 个登录任务，跳过 ${accepted.skipped.length} 个账号`
    );
    await refreshPage(true);
  } catch (error) {
    batchError.value = errorText(error);
    notifyError(error);
  } finally {
    batchSubmitting.value = false;
  }
}
async function cancelBatch() {
  if (batchCancelling.value) return;
  batchCancelling.value = true;
  batchError.value = "";
  try {
    const ids = activeBatchJobs.value.map(job => job.id);
    await tasks.cancelMany(ids);
    ids.forEach(id => cancelRequested.add(id));
    ElMessage.success("已发送取消请求");
  } catch (error) {
    batchError.value = errorText(error);
    notifyError(error);
  } finally {
    batchCancelling.value = false;
  }
}

watch([keyword, enabledFilter, sessionFilter, pageSize], () => {
  page.value = 1;
});
watch(
  () => filteredAccounts.value.length,
  length => {
    page.value = Math.min(
      page.value,
      Math.max(1, Math.ceil(length / pageSize.value))
    );
  }
);

function resetFilters() {
  keyword.value = "";
  enabledFilter.value = "all";
  sessionFilter.value = "all";
}

const columns: TableColumns[] = [
  {
    label: "选择",
    slot: "selection",
    headerSlot: "selectionHeader",
    width: 55
  },
  { label: "账号", prop: "name", slot: "account", minWidth: 230 },
  { label: "启用", prop: "enabled", slot: "enabled", width: 85 },
  { label: "保存的会话", slot: "session", minWidth: 135 },
  { label: "可用数据额度", slot: "quota", minWidth: 155 },
  { label: "最近任务", slot: "job", minWidth: 155 },
  {
    label: "最近登录时间",
    prop: "login_at",
    minWidth: 175,
    formatter: row => dateText(row.login_at)
  },
  { label: "操作", slot: "actions", width: 255, fixed: "right" }
];

function responsiveColumns(value: TableColumns[]) {
  return narrowScreen.value
    ? value.map(column => ({ ...column, fixed: undefined }))
    : value;
}

let pageActive = false;
let listRequest: Promise<void> | undefined;
let listRefreshQueued = false;
let restoreRequest: Promise<void> | undefined;

// Mounted and activated share a request. A task finishing during that request
// schedules one fresh read so an older response cannot hide its result.
function loadAccounts(afterChange = false): Promise<void> {
  if (listRequest) {
    if (afterChange) listRefreshQueued = true;
    return listRequest;
  }
  loading.value = true;
  listRequest = (async () => {
    do {
      listRefreshQueued = false;
      loadError.value = "";
      try {
        const result = await api.accounts();
        accounts.value = result.accounts;
        for (const id of selectedIDs) {
          if (!accountNames.value.has(id)) selectedIDs.delete(id);
        }
        loaded.value = true;
      } catch (error) {
        loadError.value = errorText(error);
        notifyError(error);
      }
    } while (listRefreshQueued);
  })().finally(() => {
    loading.value = false;
    listRequest = undefined;
  });
  return listRequest;
}

function restoreTasks(): Promise<void> {
  if (restoreRequest) return restoreRequest;
  restoring.value = true;
  restoreError.value = "";
  restoreRequest = tasks
    .restore()
    .catch(error => {
      restoreError.value = errorText(error);
      notifyError(error);
    })
    .finally(() => {
      restoring.value = false;
      restoreRequest = undefined;
    });
  return restoreRequest;
}

async function refreshPage(afterChange = false) {
  await Promise.all([
    loadAccounts(afterChange),
    afterChange ? Promise.resolve() : restoreTasks(),
    drawerOpen.value && detail.value
      ? loadDetail(detail.value.id, afterChange)
      : Promise.resolve()
  ]);
}

function activate() {
  if (pageActive) return;
  pageActive = true;
  void refreshPage();
}

onMounted(activate);
onActivated(activate);
onDeactivated(() => {
  pageActive = false;
});
onBeforeUnmount(() => {
  pageActive = false;
  detailGeneration++;
});
watch(
  () => tasks.completedVersion,
  () => {
    if (pageActive) void refreshPage(true);
  }
);

const importOpen = ref(false);
const importText = ref("");
const importPlaceholder = [
  "邮箱---密码",
  "邮箱\t密码",
  "账号---密码---Access token---Refresh token",
  "Access token---Refresh token"
].join("\n");
const importing = ref(false);
const importError = ref("");
const importResult = ref<AccountImportResult | null>(null);
const importLoginIDs = computed(() =>
  importResult.value
    ? (importResult.value.login_account_ids ?? importResult.value.account_ids)
    : []
);
const importBlocked = computed(
  () =>
    restoring.value ||
    tasks.active.length > 0 ||
    Object.keys(pending).length > 0 ||
    importing.value ||
    batchSubmitting.value ||
    editorSaving.value
);
const accountBusy = (id: string) =>
  restoring.value || importing.value || Boolean(pending[id]) || tasks.busy(id);

function showImport() {
  if (importBlocked.value) return;
  importText.value = "";
  importError.value = "";
  importResult.value = null;
  importOpen.value = true;
}

async function importAccounts() {
  if (importBlocked.value) return;
  importError.value = "";
  importResult.value = null;
  if (!importText.value.trim()) {
    importError.value = "请输入要导入的账号，每行一个。";
    return;
  }
  if (importText.value.trim().split(/\r?\n/).length > 1000) {
    importError.value = "每次最多导入 1000 行，请分批导入。";
    return;
  }
  importing.value = true;
  try {
    const result = await api.importAccounts(importText.value.trim());
    importResult.value = result;
    importText.value = "";
    ElMessage.success(
      result.with_session
        ? `导入完成：新增 ${result.created} 个，匹配已有 ${result.matched} 个，已带令牌 ${result.with_session} 个`
        : `导入完成：新增 ${result.created} 个，匹配已有 ${result.matched} 个`
    );
    await refreshPage(true);
  } catch (error) {
    importError.value = errorText(error);
    notifyError(error);
  } finally {
    importing.value = false;
  }
}

function rememberAccount(account: Account) {
  const index = accounts.value.findIndex(item => item.id === account.id);
  if (index === -1) accounts.value.push(account);
  else accounts.value[index] = account;
  if (detail.value?.id === account.id) detail.value = account;
}

async function mutateAccount(
  account: Account,
  operation: string,
  action: () => Promise<Account | void>,
  success: string | ((saved: Account | void) => string)
) {
  if (accountBusy(account.id)) return;
  pending[account.id] = operation;
  actionError.value = "";
  try {
    const saved = await action();
    if (saved) rememberAccount(saved);
    if (operation === "delete") {
      selectedIDs.delete(account.id);
      accounts.value = accounts.value.filter(item => item.id !== account.id);
      if (detail.value?.id === account.id) drawerOpen.value = false;
    }
    ElMessage.success(typeof success === "function" ? success(saved) : success);
    await refreshPage(true);
  } catch (error) {
    if (error !== "cancel" && error !== "close") {
      actionError.value = errorText(error);
      notifyError(error);
    }
  } finally {
    delete pending[account.id];
  }
}

function setEnabled(account: Account, enabled: boolean) {
  return mutateAccount(
    account,
    "enabled",
    () => api.patchAccount(account.id, { enabled }),
    saved =>
      enabled
        ? saved && saved.enabled
          ? "账号已启用"
          : "额度不足，账号保持停用"
        : "账号已停用"
  );
}

function clearSession(account: Account) {
  return mutateAccount(
    account,
    "clear",
    async () => {
      await ElMessageBox.confirm(
        `清除「${accountLabel(account)}」保存的登录令牌、用户信息和额度？之后需要重新登录。`,
        "清除会话",
        {
          type: "warning",
          confirmButtonText: "清除会话",
          cancelButtonText: "取消",
          confirmButtonClass: "el-button--danger"
        }
      );
      return api.clearSession(account.id);
    },
    "已清除保存的会话"
  );
}

function deleteAccount(account: Account) {
  return mutateAccount(
    account,
    "delete",
    async () => {
      await ElMessageBox.confirm(
        account.email
          ? `删除「${accountLabel(account)}」（${account.email}）及其保存的凭据和下载记录？此操作无法撤销。`
          : `删除「${accountLabel(account)}」及其保存的凭据和下载记录？此操作无法撤销。`,
        "删除账号",
        {
          type: "warning",
          confirmButtonText: "删除账号",
          cancelButtonText: "取消",
          confirmButtonClass: "el-button--danger"
        }
      );
      await api.deleteAccount(account.id);
    },
    "账号已删除"
  );
}

function handleCommand(command: string, account: Account) {
  if (command === "edit") showEditor(account);
  if (command === "clear") void clearSession(account);
  if (command === "delete") void deleteAccount(account);
}

const editorOpen = ref(false);
const editorSaving = ref(false);
const editorError = ref("");
const editingAccount = ref<Account | null>(null);
const editorRef = ref<FormInstance>();
const editor = reactive({
  name: "",
  email: "",
  password: "",
  access_token: "",
  refresh_token: "",
  enabled: true
});
const editorHasTokens = computed(() =>
  Boolean(editor.access_token.trim() && editor.refresh_token.trim())
);
const editorEmailPattern = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

function handleEditorTokenInput(value: string) {
  const parsed = parseTokenText(value);
  if (!parsed) return;
  editor.access_token = parsed.access_token;
  editor.refresh_token = parsed.refresh_token;
  if (parsed.email && !editor.email.trim()) editor.email = parsed.email;
  if (parsed.password && !editor.password) editor.password = parsed.password;
}

const editorRules: FormRules = {
  name: [
    {
      validator: (_rule, value: string, callback) =>
        callback(
          byteLength(value.trim()) > 128
            ? new Error("名称最多 128 字节")
            : undefined
        ),
      trigger: "blur"
    }
  ],
  email: [
    {
      validator: (_rule, value: string, callback) => {
        const trimmed = value.trim();
        const needEmail =
          Boolean(editor.password) ||
          (!editorHasTokens.value &&
            (!editingAccount.value || Boolean(editingAccount.value.email)));
        if (!trimmed) {
          callback(needEmail ? new Error("请输入 FOFA 登录邮箱") : undefined);
          return;
        }
        callback(
          !editorEmailPattern.test(trimmed) || byteLength(trimmed) > 254
            ? new Error("请输入有效的邮箱地址")
            : undefined
        );
      },
      trigger: "blur"
    }
  ],
  password: [
    {
      validator: (_rule, value: string, callback) => {
        const needPassword =
          !editorHasTokens.value &&
          (!editingAccount.value || Boolean(editingAccount.value.password));
        if (!value) {
          callback(needPassword ? new Error("请输入密码") : undefined);
          return;
        }
        callback(
          byteLength(value) > 4096 || /[\0\r\n]/.test(value)
            ? new Error("密码最多 4096 字节，不能包含换行符")
            : undefined
        );
      },
      trigger: "blur"
    }
  ],
  access_token: [
    {
      validator: (_rule, value: string, callback) => {
        const access = value.trim();
        const refresh = editor.refresh_token.trim();
        if (!access && !refresh) {
          callback();
          return;
        }
        if (!access || !refresh) {
          callback(
            new Error("Access token 和 Refresh token 须同时填写或同时留空")
          );
          return;
        }
        callback(
          invalidSessionToken(access)
            ? new Error("Access token 格式无效，不能包含空白或控制字符")
            : undefined
        );
      },
      trigger: "blur"
    }
  ],
  refresh_token: [
    {
      validator: (_rule, value: string, callback) => {
        const access = editor.access_token.trim();
        const refresh = value.trim();
        if (!access && !refresh) {
          callback();
          return;
        }
        if (!access || !refresh) {
          callback(
            new Error("Access token 和 Refresh token 须同时填写或同时留空")
          );
          return;
        }
        callback(
          invalidSessionToken(refresh)
            ? new Error("Refresh token 格式无效，不能包含空白或控制字符")
            : undefined
        );
      },
      trigger: "blur"
    }
  ]
};

async function showEditor(account?: Account) {
  if (account && accountBusy(account.id)) return;
  editingAccount.value = account ? { ...account } : null;
  Object.assign(editor, {
    name: account?.name || "",
    email: account?.email || "",
    password: account?.password || "",
    access_token: account?.access_token || "",
    refresh_token: account?.refresh_token || "",
    enabled: account?.enabled ?? true
  });
  editorError.value = "";
  editorOpen.value = true;
  await nextTick();
  editorRef.value?.clearValidate();
}

async function saveAccount() {
  if (editorSaving.value || importing.value || !editorRef.value) return;
  const original = editingAccount.value;
  if (original && accountBusy(original.id)) {
    editorError.value = "该账号正在执行操作，请等待完成后再保存。";
    return;
  }
  editorSaving.value = true;
  editorError.value = "";
  try {
    if (!(await editorRef.value.validate().catch(() => false))) return;
    const input: AccountCreate = {
      name: editor.name.trim(),
      email: editor.email.trim(),
      password: editor.password,
      access_token: editor.access_token.trim(),
      refresh_token: editor.refresh_token.trim(),
      enabled: editor.enabled
    };
    let saved: Account;
    if (original) {
      pending[original.id] = "edit";
      const patch: AccountPatch = {};
      if (input.name !== original.name) patch.name = input.name;
      if (input.email !== original.email) patch.email = input.email;
      if (input.password !== original.password) patch.password = input.password;
      if (
        input.access_token !== original.access_token ||
        input.refresh_token !== original.refresh_token
      ) {
        patch.access_token = input.access_token;
        patch.refresh_token = input.refresh_token;
      }
      if (input.enabled !== original.enabled) patch.enabled = input.enabled;
      if (!Object.keys(patch).length) {
        editorOpen.value = false;
        return;
      }
      saved = await api.patchAccount(original.id, patch);
    } else {
      saved = await api.createAccount(input);
    }
    rememberAccount(saved);
    editorOpen.value = false;
    ElMessage.success(original ? "账号已保存" : "账号已添加");
    await refreshPage(true);
  } catch (error) {
    editorError.value = errorText(error);
    notifyError(error);
  } finally {
    if (original) delete pending[original.id];
    editorSaving.value = false;
  }
}

const loginOpen = ref(false);
const loginAccount = ref<Account | null>(null);
const loginMode = ref<"password" | "token">("password");
const loginToken = ref("");
const loginAccessToken = ref("");
const loginRefreshToken = ref("");
const loginSubmitting = ref(false);
const loginError = ref("");

function handleLoginTokenInput(value: string) {
  const parsed = parseTokenText(value);
  if (!parsed) return;
  loginAccessToken.value = parsed.access_token;
  loginRefreshToken.value = parsed.refresh_token;
}

function showLogin(account: Account) {
  if (accountBusy(account.id) || !sessionAllowed(account)) return;
  loginAccount.value = account;
  loginMode.value = canPasswordLogin(account) ? "password" : "token";
  loginToken.value = "";
  loginAccessToken.value = "";
  loginRefreshToken.value = "";
  loginError.value = "";
  loginOpen.value = true;
}

async function startAccountJob(
  kind: "login" | "quota",
  account: Account,
  input?: string | AccountLoginInput
) {
  if (accountBusy(account.id) || !sessionAllowed(account)) return false;
  pending[account.id] = kind;
  actionError.value = "";
  try {
    const job = await tasks.startAccount(kind, account.id, input);
    focusedJobId.value = job.id;
    ElMessage.success(`${kindNames[kind]}任务已提交`);
    if (terminal(job)) await refreshPage(true);
    return true;
  } catch (error) {
    actionError.value = errorText(error);
    notifyError(error);
    return false;
  } finally {
    delete pending[account.id];
  }
}

async function submitLogin() {
  if (loginSubmitting.value || !loginAccount.value) return;
  const account = accounts.value.find(
    item => item.id === loginAccount.value.id
  );
  if (!account || !sessionAllowed(account) || accountBusy(account.id)) {
    loginError.value = "账号不可用或正在执行操作，请刷新列表后重试。";
    return;
  }
  if (loginMode.value === "token") {
    const access = loginAccessToken.value.trim();
    const refresh = loginRefreshToken.value.trim();
    if (invalidSessionToken(access) || invalidSessionToken(refresh)) {
      loginError.value = "请填写有效的 Access token 和 Refresh token。";
      return;
    }
    loginSubmitting.value = true;
    loginError.value = "";
    try {
      if (
        await startAccountJob("login", account, {
          access_token: access,
          refresh_token: refresh
        })
      ) {
        loginOpen.value = false;
      } else {
        loginError.value =
          actionError.value || "账号正在执行操作，请稍后重试。";
      }
    } finally {
      loginSubmitting.value = false;
    }
    return;
  }
  const token = loginToken.value.trim();
  if (byteLength(token) > 16384) {
    loginError.value = "验证码 token 最多 16384 字节。";
    return;
  }
  loginSubmitting.value = true;
  loginError.value = "";
  // A submitted captcha token is single-use, even if the request is interrupted.
  loginToken.value = "";
  try {
    if (await startAccountJob("login", account, token || undefined))
      loginOpen.value = false;
    else
      loginError.value = actionError.value || "账号正在执行操作，请稍后重试。";
  } finally {
    loginSubmitting.value = false;
  }
}

async function cancelJob(job: Job) {
  if (terminal(job) || cancelling.has(job.id) || cancelRequested.has(job.id))
    return;
  cancelling.add(job.id);
  actionError.value = "";
  try {
    await tasks.cancel(job.id);
    cancelRequested.add(job.id);
    ElMessage.success("已发送取消请求");
  } catch (error) {
    actionError.value = errorText(error);
    notifyError(error);
  } finally {
    cancelling.delete(job.id);
  }
}

const drawerOpen = ref(false);
const detail = ref<Account | null>(null);
const detailTab = ref("overview");
const detailLoading = ref(false);
const detailError = ref("");
const downloadsError = ref("");
const downloads = ref<Download[]>([]);
const downloadPage = ref(1);
const pageDownloads = computed(() =>
  downloads.value.slice((downloadPage.value - 1) * 10, downloadPage.value * 10)
);
const detailJob = computed(
  () => detail.value && latestJobs.value[detail.value.id]
);
const downloadNames: Record<NonNullable<Download["state"]>, string> = {
  submitting: "提交中",
  submitted: "生成中",
  ready: "已就绪",
  failed: "失败"
};
const downloadColumns: TableColumns[] = [
  { label: "下载记录", slot: "download", minWidth: 200 },
  { label: "状态", slot: "state", width: 100 },
  { label: "导出上限 / 总数", slot: "counts", minWidth: 145 },
  { label: "创建 / 到期时间", slot: "dates", minWidth: 175 }
];
let detailGeneration = 0;
let detailRequest: { id: string; promise: Promise<void> } | undefined;
let detailRefreshQueued = false;

function showDetail(account: Account, tab = "overview") {
  if (detail.value?.id !== account.id || !drawerOpen.value) {
    detailGeneration++;
    detailRequest = undefined;
    downloads.value = [];
    detailError.value = "";
    downloadsError.value = "";
    downloadPage.value = 1;
  }
  detail.value = account;
  detailTab.value = tab;
  drawerOpen.value = true;
  void loadDetail(account.id);
}

function loadDetail(id: string, afterChange = false): Promise<void> {
  if (detailRequest?.id === id) {
    if (afterChange) detailRefreshQueued = true;
    return detailRequest.promise;
  }
  const generation = ++detailGeneration;
  detailLoading.value = true;
  const promise = (async () => {
    do {
      detailRefreshQueued = false;
      const [accountResult, downloadsResult] = await Promise.allSettled([
        api.account(id),
        api.downloads(id)
      ]);
      if (generation !== detailGeneration || !drawerOpen.value) return;
      detailError.value = "";
      downloadsError.value = "";
      if (accountResult.status === "fulfilled") {
        detail.value = accountResult.value;
      } else {
        detailError.value = errorText(accountResult.reason);
        notifyError(accountResult.reason);
      }
      if (downloadsResult.status === "fulfilled") {
        downloads.value = [...downloadsResult.value.downloads].sort((a, b) =>
          (b.created_at || "").localeCompare(a.created_at || "")
        );
        downloadPage.value = Math.min(
          downloadPage.value,
          Math.max(1, Math.ceil(downloads.value.length / 10))
        );
      } else {
        downloadsError.value = errorText(downloadsResult.reason);
        notifyError(downloadsResult.reason);
      }
    } while (detailRefreshQueued);
  })().finally(() => {
    if (generation === detailGeneration) {
      detailLoading.value = false;
      detailRequest = undefined;
    }
  });
  detailRequest = { id, promise };
  return promise;
}

watch(drawerOpen, open => {
  if (!open) {
    detailGeneration++;
    detailRequest = undefined;
    detailLoading.value = false;
  }
});

function downloadHref(link?: string) {
  if (!link) return undefined;
  try {
    const url = new URL(link);
    return ["http:", "https:"].includes(url.protocol) &&
      !url.username &&
      !url.password
      ? url.href
      : undefined;
  } catch {
    return undefined;
  }
}
</script>

<template>
  <PanelPage
    title="账号管理"
    description="管理 FOFA 账号、登录会话与数据额度。登录和额度刷新在后台任务中执行。"
  >
    <template #actions>
      <el-button
        data-testid="accounts-refresh"
        :loading="loading || restoring"
        @click="refreshPage()"
        >刷新列表</el-button
      >
      <el-button
        data-testid="accounts-import-open"
        :disabled="importBlocked"
        @click="showImport"
        >批量导入</el-button
      >
      <AccountExport
        :accounts="accounts"
        :filtered="filteredAccounts"
        :selected="selectedAccounts"
        :disabled="loading || !!loadError || importing || editorSaving"
      />
      <el-button
        type="primary"
        plain
        data-testid="accounts-batch-login-open"
        :disabled="batchBlocked || !batchCandidates.length"
        @click="showBatch()"
        >批量登录</el-button
      >
      <el-button
        type="primary"
        data-testid="accounts-add"
        :disabled="importing"
        @click="showEditor()"
        >添加账号</el-button
      >
    </template>

    <el-alert
      v-if="loadError"
      :title="`账号列表读取失败：${loadError}`"
      type="error"
      show-icon
      :closable="false"
      data-testid="accounts-load-error"
    />
    <el-alert
      v-if="restoreError"
      :title="`运行中任务恢复失败：${restoreError}`"
      description="请刷新列表重试；后台任务可能仍在执行。"
      type="error"
      show-icon
      :closable="false"
    />
    <el-alert
      v-if="actionError"
      :title="actionError"
      type="error"
      show-icon
      data-testid="accounts-action-error"
      @close="actionError = ''"
    />
    <el-alert
      v-if="tasks.pollingError"
      :title="tasks.pollingError"
      description="任务状态暂时无法更新，恢复连接后会继续读取。"
      type="warning"
      show-icon
      :closable="false"
    />

    <el-alert
      v-if="tasks.pendingBatch"
      title="批量登录提交结果待确认"
      type="warning"
      :closable="false"
      show-icon
      data-testid="batch-login-pending"
    >
      <el-button :loading="batchSubmitting" @click="submitBatch(true)"
        >恢复本次提交</el-button
      >
    </el-alert>
    <el-alert
      v-if="batchError && !batchOpen"
      :title="batchError"
      type="error"
      :closable="false"
      show-icon
    />

    <section
      v-if="tasks.loginBatch && activeBatchJobs.length"
      class="panel-card"
      aria-label="批量登录进度"
      data-testid="batch-login-progress"
    >
      <div class="panel-toolbar">
        <h2>批量登录</h2>
        <el-button
          v-if="activeBatchJobs.length"
          :loading="batchCancelling"
          @click="cancelBatch"
          >取消未完成任务</el-button
        >
      </div>
      <div class="inline-items batch-counts" aria-live="polite">
        <span>等待 {{ numberText(batchCounts.queued) }}</span>
        <span>登录中 {{ numberText(batchCounts.running) }}</span>
        <span>成功 {{ numberText(batchCounts.succeeded) }}</span>
        <span>失败 {{ numberText(batchCounts.failed) }}</span>
        <span>已取消 {{ numberText(batchCounts.cancelled) }}</span>
        <span>跳过 {{ numberText(batchCounts.skipped) }}</span>
      </div>
      <el-progress :percentage="batchProgress" :stroke-width="8" />
      <el-collapse class="batch-details">
        <el-collapse-item title="各账号登录结果" name="results">
          <el-table :data="pageBatchJobs" row-key="id" size="small">
            <el-table-column label="账号" min-width="200">
              <template #default="{ row }">{{
                accountNames.get(row.account_id) || row.account_id
              }}</template>
            </el-table-column>
            <el-table-column label="状态" width="100"
              ><template #default="{ row }"
                ><JobStatus :status="row.status" /></template
            ></el-table-column>
            <el-table-column label="详情" min-width="180"
              ><template #default="{ row }">{{
                row.message
              }}</template></el-table-column
            >
          </el-table>
          <el-pagination
            v-if="batchJobs.length > 10"
            v-model:current-page="batchPage"
            :page-size="10"
            :total="batchJobs.length"
            layout="total, prev, pager, next"
            class="panel-pagination"
          />
          <ul v-if="tasks.loginBatch.skipped.length" class="batch-skipped">
            <li
              v-for="(item, index) in tasks.loginBatch.skipped"
              :key="`${item.account_id}-${index}`"
            >
              {{ accountNames.get(item.account_id) || item.account_id }}：{{
                item.reason
              }}
            </li>
          </ul>
        </el-collapse-item>
      </el-collapse>
    </section>

    <section
      v-if="focusedJob"
      class="panel-card"
      aria-label="最近提交的账号任务"
      data-testid="accounts-current-job"
    >
      <div class="panel-toolbar">
        <strong>{{
          accountLabel(
            accounts.find(account => account.id === focusedJob.account_id)
          ) || focusedJob.account_id
        }}</strong>
        <router-link to="/tasks" class="accounts-link"
          >查看全部任务</router-link
        >
      </div>
      <JobProgress
        :job="focusedJob"
        :cancellable="
          !cancelling.has(focusedJob.id) && !cancelRequested.has(focusedJob.id)
        "
        @cancel="cancelJob(focusedJob)"
      />
      <p
        v-if="cancelRequested.has(focusedJob.id) && !terminal(focusedJob)"
        class="field-hint"
      >
        取消请求已发送，等待后台确认。
      </p>
    </section>

    <section class="panel-card accounts-list" aria-label="账号列表">
      <el-form class="accounts-filters" :inline="true" @submit.prevent>
        <el-form-item label="搜索账号" for="accounts-keyword">
          <el-input
            id="accounts-keyword"
            v-model="keyword"
            placeholder="名称、邮箱或账号 ID"
            clearable
            data-testid="accounts-filter"
          />
        </el-form-item>
        <el-form-item label="启用状态" for="accounts-enabled-filter">
          <el-select
            id="accounts-enabled-filter"
            v-model="enabledFilter"
            class="accounts-select"
            data-testid="accounts-enabled-filter"
          >
            <el-option label="全部" value="all" /><el-option
              label="已启用"
              value="enabled"
            /><el-option label="已停用" value="disabled" />
          </el-select>
        </el-form-item>
        <el-form-item label="保存的会话" for="accounts-session-filter">
          <el-select
            id="accounts-session-filter"
            v-model="sessionFilter"
            class="accounts-select"
            data-testid="accounts-session-filter"
          >
            <el-option label="全部" value="all" /><el-option
              label="已登录"
              value="saved"
            /><el-option label="未登录" value="missing" />
          </el-select>
        </el-form-item>
        <el-form-item
          ><el-button data-testid="accounts-filter-reset" @click="resetFilters"
            >重置</el-button
          ></el-form-item
        >
      </el-form>
      <div class="panel-toolbar">
        <div class="inline-items panel-muted" aria-live="polite">
          <span>共 {{ numberText(accounts.length) }} 个账号</span
          ><span>已启用 {{ numberText(enabledCount) }}</span
          ><span>已登录 {{ numberText(sessionCount) }}</span>
        </div>
        <span v-if="tasks.active.length" class="panel-muted"
          >有任务执行中，相关账号操作暂不可用；完成后可批量导入。</span
        >
      </div>
      <div class="inline-items batch-toolbar">
        <el-button
          :disabled="batchBlocked || !selectedLoginAccounts.length"
          data-testid="accounts-login-selected"
          @click="showBatch()"
          >登录所选（{{ selectedLoginAccounts.length }}）</el-button
        >
        <el-button
          :disabled="batchBlocked || !missingCandidates.length"
          data-testid="accounts-login-missing"
          @click="showBatch(missingCandidates.map(account => account.id))"
          >登录未登录账号（{{ missingCandidates.length }}）</el-button
        >
        <el-button
          text
          :disabled="!filteredAccounts.length || batchSubmitting"
          @click="selectFiltered"
          >选择全部筛选结果</el-button
        >
        <el-button v-if="selectedIDs.size" text @click="selectedIDs.clear()"
          >清空选择（{{ numberText(selectedIDs.size) }}）</el-button
        >
      </div>
      <PureTableBar
        title="账号列表"
        :columns="columns"
        data-testid="accounts-table"
        @refresh="refreshPage()"
      >
        <template #default="{ size, dynamicColumns }">
          <PureTable
            :data="pageAccounts"
            :columns="responsiveColumns(dynamicColumns)"
            :size="size"
            :loading="loading"
            row-key="id"
            table-layout="auto"
          >
            <template #selectionHeader>
              <el-checkbox
                :model-value="
                  pageAccounts.length > 0 &&
                  pageSelectedCount === pageAccounts.length
                "
                :indeterminate="
                  pageSelectedCount > 0 &&
                  pageSelectedCount < pageAccounts.length
                "
                :disabled="!pageAccounts.length || batchSubmitting"
                aria-label="选择当前页"
                @change="value => selectPage(Boolean(value))"
              />
            </template>
            <template #selection="{ row }">
              <el-checkbox
                :model-value="selectedIDs.has(row.id)"
                :disabled="batchSubmitting"
                :aria-label="`选择 ${accountSelectLabel(row)}`"
                @change="
                  value =>
                    value ? selectedIDs.add(row.id) : selectedIDs.delete(row.id)
                "
              />
            </template>
            <template #account="{ row }">
              <el-button
                link
                type="primary"
                class="account-name"
                :data-testid="`account-detail-${row.id}`"
                @click="showDetail(row)"
                >{{ accountLabel(row) }}</el-button
              >
              <div class="cell-secondary">{{ row.email || "令牌账号" }}</div>
              <div v-if="row.last_error" class="account-error">
                {{ row.last_error }}
              </div>
            </template>
            <template #enabled="{ row }">
              <el-switch
                :model-value="row.enabled"
                :loading="pending[row.id] === 'enabled'"
                :disabled="accountBusy(row.id)"
                :aria-label="`启用账号 ${accountSelectLabel(row)}`"
                :data-testid="`account-enabled-${row.id}`"
                @change="value => setEnabled(row, Boolean(value))"
              />
            </template>
            <template #session="{ row }"
              ><el-tag
                :type="hasSession(row) ? 'info' : 'warning'"
                effect="plain"
                >{{ hasSession(row) ? "已登录" : "未登录" }}</el-tag
              ></template
            >
            <template #quota="{ row }">
              <strong>{{ numberText(row.quota?.available) }}</strong>
              <div v-if="row.quota_disabled" class="cell-secondary">
                额度不足，已停用
              </div>
              <div class="cell-secondary">
                {{
                  row.quota ? dateText(row.quota.checked_at) : "登录后可刷新"
                }}
              </div>
            </template>
            <template #job="{ row }">
              <template v-if="latestJobs[row.id]">
                <el-button
                  text
                  :aria-label="`查看 ${accountSelectLabel(row)} 的最近任务`"
                  @click="showDetail(row)"
                  ><JobStatus :status="latestJobs[row.id].status"
                /></el-button>
                <div class="cell-secondary">
                  {{ kindNames[latestJobs[row.id].kind] }}
                </div>
              </template>
              <span v-else class="panel-muted">—</span>
            </template>
            <template #actions="{ row }">
              <div class="account-actions">
                <el-button
                  link
                  type="primary"
                  :data-testid="`account-login-${row.id}`"
                  :disabled="accountBusy(row.id) || !sessionAllowed(row)"
                  @click="showLogin(row)"
                  >登录</el-button
                >
                <el-button
                  link
                  type="primary"
                  :data-testid="`account-quota-${row.id}`"
                  :disabled="
                    accountBusy(row.id) ||
                    !sessionAllowed(row) ||
                    !hasSession(row)
                  "
                  @click="startAccountJob('quota', row)"
                  >刷新额度</el-button
                >
                <el-button
                  link
                  type="primary"
                  :data-testid="`account-downloads-${row.id}`"
                  @click="showDetail(row, 'downloads')"
                  >下载记录</el-button
                >
                <el-dropdown
                  trigger="click"
                  :disabled="accountBusy(row.id)"
                  @command="command => handleCommand(command, row)"
                >
                  <el-button
                    link
                    :disabled="accountBusy(row.id)"
                    :aria-label="`${accountSelectLabel(row)} 的更多操作`"
                    :data-testid="`account-more-${row.id}`"
                    >更多</el-button
                  >
                  <template #dropdown>
                    <el-dropdown-menu>
                      <el-dropdown-item
                        command="edit"
                        :data-testid="`account-edit-${row.id}`"
                        >编辑账号</el-dropdown-item
                      >
                      <el-dropdown-item
                        command="clear"
                        :data-testid="`account-clear-${row.id}`"
                        >清除会话</el-dropdown-item
                      >
                      <el-dropdown-item
                        command="delete"
                        divided
                        :data-testid="`account-delete-${row.id}`"
                        ><span class="account-error"
                          >删除账号</span
                        ></el-dropdown-item
                      >
                    </el-dropdown-menu>
                  </template>
                </el-dropdown>
              </div>
            </template>
            <template #empty>
              <el-empty
                :description="
                  loadError
                    ? '列表读取失败，请刷新重试'
                    : !loaded
                      ? '正在读取账号'
                      : accounts.length
                        ? '没有符合筛选条件的账号'
                        : '暂无账号，添加或批量导入后开始使用'
                "
              />
            </template>
          </PureTable>
        </template>
      </PureTableBar>
      <div class="panel-pagination">
        <el-pagination
          v-model:current-page="page"
          v-model:page-size="pageSize"
          :page-sizes="[10, 20, 50, 100]"
          :total="filteredAccounts.length"
          layout="total, sizes, prev, pager, next"
          background
          data-testid="accounts-pagination"
        />
      </div>
    </section>

    <el-dialog
      v-model="editorOpen"
      :title="editingAccount ? '编辑账号' : '添加账号'"
      width="560px"
      class="account-dialog"
      :close-on-click-modal="!editorSaving"
      :close-on-press-escape="!editorSaving"
      :show-close="!editorSaving"
      destroy-on-close
      data-testid="account-editor"
    >
      <el-alert
        v-if="editorError"
        :title="editorError"
        type="error"
        show-icon
        :closable="false"
        class="dialog-alert"
        data-testid="account-editor-error"
      />
      <el-form
        ref="editorRef"
        :model="editor"
        :rules="editorRules"
        label-position="top"
        :disabled="editorSaving || importing"
        @submit.prevent="saveAccount"
      >
        <el-form-item label="账号名称" prop="name" for="account-name"
          ><el-input
            id="account-name"
            v-model="editor.name"
            placeholder="可选，留空自动使用邮箱或令牌账号名"
            maxlength="128"
            data-testid="account-name"
        /></el-form-item>
        <el-form-item label="FOFA 登录邮箱" prop="email" for="account-email"
          ><el-input
            id="account-email"
            v-model="editor.email"
            type="text"
            inputmode="email"
            autocomplete="off"
            placeholder="使用令牌导入时可留空"
            maxlength="254"
            data-testid="account-email"
        /></el-form-item>
        <el-form-item label="密码" prop="password" for="account-password"
          ><el-input
            id="account-password"
            v-model="editor.password"
            type="text"
            autocomplete="off"
            placeholder="使用令牌导入时可留空"
            maxlength="4096"
            data-testid="account-password"
        /></el-form-item>
        <el-form-item
          label="Access token（可选）"
          prop="access_token"
          for="account-access-token-input"
          ><el-input
            id="account-access-token-input"
            v-model="editor.access_token"
            type="textarea"
            :rows="2"
            autocomplete="off"
            maxlength="8192"
            placeholder="可直接粘贴 Access token---Refresh token 或 账号---密码---Access token---Refresh token"
            data-testid="account-access-token-input"
            @input="handleEditorTokenInput"
        /></el-form-item>
        <el-form-item
          label="Refresh token（可选）"
          prop="refresh_token"
          for="account-refresh-token-input"
          ><el-input
            id="account-refresh-token-input"
            v-model="editor.refresh_token"
            type="textarea"
            :rows="2"
            autocomplete="off"
            maxlength="8192"
            placeholder="与 Access token 同时填写"
            data-testid="account-refresh-token-input"
        /></el-form-item>
        <el-form-item label="启用账号" for="account-form-enabled"
          ><el-switch
            id="account-form-enabled"
            v-model="editor.enabled"
            aria-label="启用账号"
            data-testid="account-form-enabled"
        /></el-form-item>
        <p class="field-hint">
          {{
            editingAccount
              ? "修改邮箱或密码且未填写新令牌时，会重置保存的会话、额度和下载记录。"
              : "填写 Access token 和 Refresh token 后无需邮箱和密码，保存即可直接使用。"
          }}
        </p>
        <div class="dialog-actions">
          <el-button :disabled="editorSaving" @click="editorOpen = false"
            >取消</el-button
          ><el-button
            type="primary"
            native-type="submit"
            :loading="editorSaving"
            data-testid="account-save"
            >保存账号</el-button
          >
        </div>
      </el-form>
    </el-dialog>

    <el-dialog
      v-model="importOpen"
      title="批量导入账号"
      width="640px"
      class="account-dialog"
      :close-on-click-modal="!importing"
      :close-on-press-escape="!importing"
      :show-close="!importing"
      data-testid="accounts-import-dialog"
    >
      <el-alert
        v-if="importError"
        :title="importError"
        type="error"
        show-icon
        :closable="false"
        class="dialog-alert"
        data-testid="accounts-import-error"
      />
      <el-alert
        v-if="importResult"
        :title="
          importResult.with_session
            ? `导入完成：新增 ${importResult.created} 个，匹配已有 ${importResult.matched} 个，已带令牌 ${importResult.with_session} 个`
            : `导入完成：新增 ${importResult.created} 个，匹配已有 ${importResult.matched} 个`
        "
        type="success"
        show-icon
        :closable="false"
        class="dialog-alert"
        data-testid="accounts-import-result"
      />
      <el-form label-position="top" @submit.prevent="importAccounts">
        <el-form-item
          label="账号文本（每行一个，最多 1000 行）"
          for="accounts-import-text"
        >
          <el-input
            id="accounts-import-text"
            v-model="importText"
            type="textarea"
            :rows="9"
            :disabled="importing"
            :placeholder="importPlaceholder"
            data-testid="accounts-import-text"
          />
          <p class="field-hint">
            支持 邮箱---密码、邮箱 Tab 密码、账号---密码---Access
            token---Refresh token 和 Access token---Refresh
            token。带令牌导入后可直接搜索或刷新额度，无需重新登录。
          </p>
        </el-form-item>
        <p v-if="importBlocked && !importing" class="field-hint">
          有账号正在执行操作，请等待完成后再导入。
        </p>
        <div class="dialog-actions">
          <el-button
            v-if="importLoginIDs.length"
            type="success"
            :disabled="batchBlocked || importing"
            data-testid="accounts-import-login"
            @click="showBatch(importLoginIDs)"
            >登录本次导入</el-button
          >
          <el-button :disabled="importing" @click="importOpen = false">{{
            importResult ? "完成" : "取消"
          }}</el-button
          ><el-button
            type="primary"
            native-type="submit"
            :loading="importing"
            :disabled="importBlocked || !importText.trim()"
            data-testid="accounts-import-submit"
            >开始导入</el-button
          >
        </div>
      </el-form>
    </el-dialog>

    <el-dialog
      v-model="batchOpen"
      title="批量登录"
      width="min(520px, calc(100vw - 32px))"
      :close-on-click-modal="!batchSubmitting"
      :close-on-press-escape="!batchSubmitting"
      :show-close="!batchSubmitting"
      data-testid="batch-login-dialog"
    >
      <p>已选择 {{ numberText(batchTargets.length) }} 个账号。</p>
      <el-checkbox v-model="batchOnlyMissing" :disabled="batchSubmitting"
        >仅登录未登录账号</el-checkbox
      >
      <el-alert
        v-if="batchError"
        :title="batchError"
        type="error"
        :closable="false"
        show-icon
        class="dialog-alert"
      />
      <div class="dialog-actions">
        <el-button :disabled="batchSubmitting" @click="batchOpen = false"
          >取消</el-button
        >
        <el-button
          type="primary"
          :loading="batchSubmitting"
          :disabled="!!tasks.pendingBatch"
          data-testid="batch-login-submit"
          @click="submitBatch()"
          >开始登录</el-button
        >
        <el-button
          v-if="tasks.pendingBatch"
          :loading="batchSubmitting"
          @click="submitBatch(true)"
          >恢复本次提交</el-button
        >
      </div>
    </el-dialog>

    <el-dialog
      v-model="loginOpen"
      title="登录 FOFA 账号"
      width="560px"
      class="account-dialog"
      :close-on-click-modal="!loginSubmitting"
      :close-on-press-escape="!loginSubmitting"
      :show-close="!loginSubmitting"
      data-testid="account-login-dialog"
      @closed="
        loginToken = '';
        loginAccessToken = '';
        loginRefreshToken = '';
      "
    >
      <p class="login-identity">{{ accountLabel(loginAccount) }}</p>
      <el-alert
        v-if="loginError"
        :title="loginError"
        type="error"
        show-icon
        :closable="false"
        class="dialog-alert"
        data-testid="account-login-error"
      />
      <el-form label-position="top" @submit.prevent="submitLogin">
        <el-form-item v-if="canPasswordLogin(loginAccount)" label="登录方式">
          <el-radio-group
            v-model="loginMode"
            :disabled="loginSubmitting"
            data-testid="account-login-mode"
          >
            <el-radio-button value="password">账号密码登录</el-radio-button>
            <el-radio-button value="token">令牌登录</el-radio-button>
          </el-radio-group>
        </el-form-item>
        <template v-if="loginMode === 'password'">
          <el-form-item
            label="本次 Turnstile 验证码 token（可选）"
            for="account-login-token"
          >
            <el-input
              id="account-login-token"
              v-model="loginToken"
              type="textarea"
              :rows="4"
              :disabled="loginSubmitting"
              maxlength="16384"
              placeholder="留空使用设置中的验证码服务"
              data-testid="account-login-token"
            />
            <p class="field-hint">
              留空使用已配置的验证码服务；手动填写时，每次登录使用新的 Token。
            </p>
          </el-form-item>
        </template>
        <template v-else>
          <el-form-item label="Access token" for="account-login-access-token">
            <el-input
              id="account-login-access-token"
              v-model="loginAccessToken"
              type="textarea"
              :rows="3"
              :disabled="loginSubmitting"
              maxlength="8192"
              placeholder="可直接粘贴 Access token---Refresh token 或 账号---密码---Access token---Refresh token"
              data-testid="account-login-access-token"
              @input="handleLoginTokenInput"
            />
          </el-form-item>
          <el-form-item label="Refresh token" for="account-login-refresh-token">
            <el-input
              id="account-login-refresh-token"
              v-model="loginRefreshToken"
              type="textarea"
              :rows="3"
              :disabled="loginSubmitting"
              maxlength="8192"
              placeholder="输入 Refresh token"
              data-testid="account-login-refresh-token"
            />
            <p class="field-hint">
              提交后会校验令牌并读取最新额度，无需过验证码。
            </p>
          </el-form-item>
        </template>
        <div class="dialog-actions">
          <el-button :disabled="loginSubmitting" @click="loginOpen = false"
            >取消</el-button
          ><el-button
            type="primary"
            native-type="submit"
            :loading="loginSubmitting"
            :disabled="!!loginAccount && accountBusy(loginAccount.id)"
            data-testid="account-login-submit"
            >{{
              loginMode === "token" ? "验证并保存令牌" : "提交登录任务"
            }}</el-button
          >
        </div>
      </el-form>
    </el-dialog>

    <el-drawer
      v-model="drawerOpen"
      :title="detail ? `账号详情 · ${accountLabel(detail)}` : '账号详情'"
      size="min(820px, 100vw)"
      data-testid="account-detail-drawer"
    >
      <template v-if="detail">
        <div class="panel-toolbar">
          <div class="inline-items">
            <el-tag :type="detail.enabled ? 'success' : 'info'">{{
              detail.enabled ? "已启用" : "已停用"
            }}</el-tag
            ><el-tag type="info" effect="plain">{{
              hasSession(detail) ? "已登录" : "未登录"
            }}</el-tag>
          </div>
          <el-button
            :loading="detailLoading"
            data-testid="account-detail-refresh"
            @click="loadDetail(detail.id)"
            >刷新详情</el-button
          >
        </div>
        <el-alert
          v-if="detailError"
          :title="`详情读取失败：${detailError}`"
          description="下方保留上次读取的数据，可刷新重试。"
          type="error"
          :closable="false"
          show-icon
          class="dialog-alert"
        />
        <el-alert
          v-if="detail.last_error"
          :title="detail.last_error"
          type="error"
          :closable="false"
          show-icon
          class="dialog-alert"
        />
        <JobProgress
          v-if="detailJob"
          :job="detailJob"
          :cancellable="
            !cancelling.has(detailJob.id) && !cancelRequested.has(detailJob.id)
          "
          @cancel="cancelJob(detailJob)"
        />
        <el-tabs v-model="detailTab" data-testid="account-detail-tabs">
          <el-tab-pane label="账号与额度" name="overview">
            <el-descriptions :column="1" border>
              <el-descriptions-item label="账号 ID"
                ><span class="mono">{{ detail.id }}</span></el-descriptions-item
              >
              <el-descriptions-item label="账号名称">{{
                detail.name
              }}</el-descriptions-item>
              <el-descriptions-item label="邮箱">{{
                detail.email || "—"
              }}</el-descriptions-item>
              <el-descriptions-item label="最近登录">{{
                dateText(detail.login_at)
              }}</el-descriptions-item>
              <el-descriptions-item label="创建时间">{{
                dateText(detail.created_at)
              }}</el-descriptions-item>
              <el-descriptions-item label="更新时间">{{
                dateText(detail.updated_at)
              }}</el-descriptions-item>
              <el-descriptions-item label="可用数据额度">{{
                numberText(detail.quota?.available)
              }}</el-descriptions-item>
              <el-descriptions-item
                v-if="detail.quota_disabled"
                label="账号状态"
              >
                额度不足，已自动停用
              </el-descriptions-item>
              <el-descriptions-item label="实时余额">{{
                numberText(detail.quota?.free_num)
              }}</el-descriptions-item>
              <el-descriptions-item label="额度读取时间">{{
                dateText(detail.quota?.checked_at)
              }}</el-descriptions-item>
            </el-descriptions>
            <p class="field-hint detail-hint">
              保存了令牌不代表当前 FOFA
              会话有效。额度为上次读取的值，请按需刷新。
            </p>
            <div class="inline-items detail-hint">
              <el-button
                type="primary"
                :disabled="accountBusy(detail.id) || !sessionAllowed(detail)"
                @click="showLogin(detail)"
                >登录账号</el-button
              >
              <el-button
                :disabled="
                  accountBusy(detail.id) ||
                  !sessionAllowed(detail) ||
                  !hasSession(detail)
                "
                @click="startAccountJob('quota', detail)"
                >刷新额度</el-button
              >
              <el-button
                :disabled="accountBusy(detail.id)"
                @click="showEditor(detail)"
                >编辑账号</el-button
              >
              <el-button
                type="danger"
                plain
                :disabled="accountBusy(detail.id)"
                @click="clearSession(detail)"
                >清除会话</el-button
              >
            </div>
            <ValueViewer
              :value="detail.quota"
              label="额度与字段权限"
              data-testid="account-quota-detail"
            />
          </el-tab-pane>
          <el-tab-pane label="凭据与用户信息" name="credentials">
            <ValueViewer
              :value="detail.password"
              label="密码"
              data-testid="account-password-detail"
            />
            <ValueViewer
              :value="detail.access_token"
              label="Access token"
              data-testid="account-access-token"
            />
            <ValueViewer
              :value="detail.refresh_token"
              label="Refresh token"
              data-testid="account-refresh-token"
            />
            <ValueViewer
              :value="detail.user_info"
              label="user_info"
              data-testid="account-user-info"
            />
          </el-tab-pane>
          <el-tab-pane
            :label="`下载记录（${downloads.length}）`"
            name="downloads"
            data-testid="account-downloads-table"
          >
            <el-alert
              v-if="downloadsError"
              :title="`下载记录读取失败：${downloadsError}`"
              description="请使用上方“刷新详情”重试。"
              type="error"
              :closable="false"
              show-icon
              class="dialog-alert"
            />
            <PureTable
              :data="pageDownloads"
              :columns="downloadColumns"
              :loading="detailLoading"
            >
              <template #download="{ row }">
                <div>{{ row.name || "未命名下载" }}</div>
                <div class="cell-secondary mono">
                  {{ row.task_id || "尚未生成任务 ID" }}
                </div>
                <el-popover
                  placement="bottom-start"
                  width="460"
                  trigger="click"
                >
                  <template #reference
                    ><el-button link type="primary"
                      >查看记录</el-button
                    ></template
                  >
                  <ValueViewer :value="row" label="下载记录" />
                </el-popover>
                <a
                  v-if="downloadHref(row.link)"
                  :href="downloadHref(row.link)"
                  target="_blank"
                  rel="noopener noreferrer"
                  class="accounts-link download-link"
                  >打开下载链接</a
                >
                <div v-if="row.error" class="account-error">
                  {{ row.error }}
                </div>
              </template>
              <template #state="{ row }"
                ><el-tag
                  :type="
                    row.state === 'failed'
                      ? 'danger'
                      : row.state === 'ready'
                        ? 'success'
                        : 'info'
                  "
                  >{{ downloadNames[row.state] || row.state || "—" }}</el-tag
                ></template
              >
              <template #counts="{ row }"
                >{{ row.limit == null ? "—" : numberText(row.limit) }} /
                {{ row.total == null ? "—" : numberText(row.total) }}</template
              >
              <template #dates="{ row }"
                ><div>{{ dateText(row.created_at) }}</div>
                <div class="cell-secondary">
                  到期 {{ dateText(row.expires_at) }}
                </div></template
              >
              <template #empty
                ><el-empty
                  :description="
                    downloadsError ? '下载记录读取失败' : '暂无下载记录'
                  "
              /></template>
            </PureTable>
            <div v-if="downloads.length > 10" class="panel-pagination">
              <el-pagination
                v-model:current-page="downloadPage"
                :page-size="10"
                :total="downloads.length"
                layout="total, prev, pager, next"
              />
            </div>
          </el-tab-pane>
        </el-tabs>
      </template>
    </el-drawer>
  </PanelPage>
</template>

<style scoped>
.accounts-list {
  min-width: 0;
}

.batch-toolbar,
.batch-counts {
  margin-bottom: 14px;
}

.batch-toolbar {
  flex-wrap: wrap;
}

.batch-details {
  margin-top: 12px;
}

.batch-skipped {
  padding-left: 20px;
  line-height: 1.8;
  color: var(--el-text-color-secondary);
}

.accounts-filters {
  display: flex;
  flex-wrap: wrap;
  gap: 0 16px;
}

.accounts-filters :deep(.el-form-item) {
  margin-right: 0;
  margin-bottom: 12px;
}

.accounts-select {
  width: 145px;
}

.accounts-filters :deep(.el-input) {
  width: 235px;
}

.account-name {
  max-width: 100%;
  height: auto;
  text-align: left;
  overflow-wrap: anywhere;
  white-space: normal;
}

.account-error {
  font-size: 12px;
  color: var(--el-color-danger);
  overflow-wrap: anywhere;
}

.account-actions {
  display: flex;
  gap: 10px;
  align-items: center;
  white-space: nowrap;
}

.account-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.accounts-link {
  font-size: 13px;
  color: var(--el-color-primary);
}

.accounts-link:hover {
  text-decoration: underline;
}

.dialog-alert,
.detail-hint,
.login-identity {
  margin-bottom: 16px;
}

.dialog-actions {
  display: flex;
  gap: 8px;
  justify-content: flex-end;
  margin-top: 22px;
}

.detail-hint {
  margin-top: 16px;
}

.download-link {
  display: inline-block;
  margin-left: 12px;
}

:global(.account-dialog) {
  max-width: calc(100vw - 32px);
}

@media (width <= 600px) {
  .accounts-filters :deep(.el-form-item) {
    width: 100%;
  }

  .accounts-filters :deep(.el-form-item__content) {
    min-width: 0;
  }

  .accounts-filters :deep(.el-input),
  .accounts-select {
    width: 100%;
  }
}
</style>
