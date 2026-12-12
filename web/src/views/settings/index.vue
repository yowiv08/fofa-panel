<script setup lang="ts">
import {
  computed,
  nextTick,
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  onMounted,
  reactive,
  ref
} from "vue";
import {
  ElMessage,
  ElMessageBox,
  type FormInstance,
  type FormRules
} from "element-plus";
import {
  api,
  type CredentialsChange,
  type Settings,
  type SettingsPatch
} from "@/api/panel";
import { getSession } from "@/utils/session";
import { notifyError } from "@/utils/panel";
import PanelPage from "@/components/PanelPage.vue";

defineOptions({ name: "Settings" });

const savedSettings = ref<Settings | null>(null);
const loading = ref(false);
const saving = ref(false);
const migrating = ref(false);
const loadError = ref("");
const saveError = ref("");
const migrateError = ref("");
const formRef = ref<FormInstance>();
const queryFormRef = ref<FormInstance>();
const form = reactive({
  max_concurrent_tasks: 5,
  query_threshold: 50,
  max_page_size: 3000,
  same_origin_only: true,
  captcha_provider: "yescaptcha" as "yescaptcha" | "custom",
  captcha_url: "",
  captcha_method: "POST" as "GET" | "POST" | "PUT" | "PATCH" | "DELETE",
  captcha_response_field: "",
  captcha_headers: "{}",
  captcha_body: "",
  captcha_timeout: 60,
  yescaptcha_key: "",
  yescaptcha_endpoint: "international" as NonNullable<
    SettingsPatch["yescaptcha_endpoint"]
  >,
  proxy_url: "",
  download_origins: ""
});
const currentUsername = ref(getSession().user?.username || "");
const credentialsFormRef = ref<FormInstance>();
const credentialsSaving = ref(false);
const credentialsError = ref("");
const credentialsForm = reactive<CredentialsChange>({
  username: currentUsername.value,
  password: "",
  current_password: ""
});
const credentialsDirty = computed(
  () =>
    credentialsForm.username.trim() !== currentUsername.value ||
    !!credentialsForm.password ||
    !!credentialsForm.current_password
);

const originLines = (text: string) =>
  text
    .split(/\r?\n/)
    .map(line => line.trim())
    .filter(Boolean);
function editableSettings(): SettingsPatch {
  let headers: Record<string, string> = {};
  try {
    headers = JSON.parse(form.captcha_headers || "{}");
  } catch {
    /* form rules report invalid JSON */
  }
  return {
    max_concurrent_tasks: form.max_concurrent_tasks ?? 5,
    query_threshold: form.query_threshold,
    max_page_size: form.max_page_size,
    same_origin_only: form.same_origin_only,
    captcha_provider: form.captcha_provider,
    captcha_api: {
      url: form.captcha_url.trim(),
      method: form.captcha_method,
      response_field: form.captcha_response_field.trim(),
      headers,
      body: form.captcha_body,
      timeout_seconds: form.captcha_timeout
    },
    yescaptcha_key: form.yescaptcha_key.trim(),
    yescaptcha_endpoint: form.yescaptcha_endpoint,
    proxy_url: form.proxy_url.trim(),
    download_origins: [...new Set(originLines(form.download_origins))]
  };
}
const dirty = computed(() => {
  if (!savedSettings.value) return false;
  try {
    JSON.parse(form.captcha_headers || "{}");
  } catch {
    return true;
  }
  const next = editableSettings();
  return (
    next.max_concurrent_tasks !==
      (savedSettings.value.max_concurrent_tasks ?? 5) ||
    next.query_threshold !== (savedSettings.value.query_threshold ?? 50) ||
    next.max_page_size !== (savedSettings.value.max_page_size ?? 3000) ||
    next.same_origin_only !== (savedSettings.value.same_origin_only ?? true) ||
    next.captcha_provider !==
      (savedSettings.value.captcha_provider || "yescaptcha") ||
    JSON.stringify(next.captcha_api) !==
      JSON.stringify({
        url: "",
        method: "POST",
        response_field: "",
        headers: {},
        body: "",
        timeout_seconds: 60,
        ...savedSettings.value.captcha_api
      }) ||
    next.yescaptcha_key !== (savedSettings.value.yescaptcha_key || "") ||
    next.yescaptcha_endpoint !==
      (savedSettings.value.yescaptcha_endpoint || "international") ||
    next.proxy_url !== (savedSettings.value.proxy_url || "") ||
    JSON.stringify(next.download_origins) !==
      JSON.stringify(savedSettings.value.download_origins || [])
  );
});
const configured = computed(
  () =>
    savedSettings.value?.captcha_configured ??
    Boolean(savedSettings.value?.yescaptcha_key)
);
const databaseStatus = computed(() => savedSettings.value?.database ?? null);
const byteLength = (value: string) => new TextEncoder().encode(value).length;
const errorText = (error: unknown) =>
  error instanceof Error ? error.message : "操作失败，请稍后重试";

const rules: FormRules = {
  query_threshold: [
    {
      validator: (_rule, value: number | undefined, callback) =>
        callback(
          !Number.isSafeInteger(value) || value < 1
            ? new Error("请输入正整数")
            : undefined
        ),
      trigger: "blur"
    }
  ],
  max_page_size: [
    {
      validator: (_rule, value: number | undefined, callback) =>
        callback(
          !Number.isSafeInteger(value) || value < 1
            ? new Error("请输入正整数")
            : undefined
        ),
      trigger: "blur"
    }
  ],
  max_concurrent_tasks: [
    {
      validator: (_rule, value: number | undefined, callback) =>
        callback(
          value != null && (!Number.isSafeInteger(value) || value < 0)
            ? new Error("请输入非负整数，0 表示不限制")
            : undefined
        ),
      trigger: "blur"
    }
  ],
  captcha_url: [
    {
      validator: (_rule, value: string, callback) => {
        if (form.captcha_provider !== "custom") return callback();
        try {
          const url = new URL(value.trim());
          if (
            !["http:", "https:"].includes(url.protocol) ||
            !url.hostname ||
            url.username ||
            url["pass" + "word"] ||
            url.hash
          )
            throw new Error();
          callback();
        } catch {
          callback(new Error("请输入有效的 HTTP 或 HTTPS API 地址"));
        }
      },
      trigger: "blur"
    }
  ],
  captcha_headers: [
    {
      validator: (_rule, value: string, callback) => {
        try {
          const headers = JSON.parse(value || "{}");
          if (
            !headers ||
            typeof headers !== "object" ||
            Array.isArray(headers) ||
            Object.values(headers).some(value => typeof value !== "string")
          )
            throw new Error();
          callback();
        } catch {
          callback(new Error("请求头须为 JSON 对象，值须为字符串"));
        }
      },
      trigger: "blur"
    }
  ],
  yescaptcha_key: [
    {
      validator: (_rule, value: string, callback) =>
        callback(
          byteLength(value.trim()) > 512
            ? new Error("YesCaptcha Key 最多 512 字节")
            : undefined
        ),
      trigger: "blur"
    }
  ],
  yescaptcha_endpoint: [
    { required: true, message: "请选择 YesCaptcha 服务区域", trigger: "change" }
  ],
  proxy_url: [
    {
      validator: (_rule, value: string, callback) => {
        if (!value.trim()) {
          callback();
          return;
        }
        try {
          const url = new URL(value.trim());
          if (
            !["http:", "https:", "socks5:", "socks5h:"].includes(
              url.protocol
            ) ||
            !url.hostname ||
            url.search ||
            url.hash ||
            (url.pathname && url.pathname !== "/")
          )
            throw new Error();
          callback();
        } catch {
          callback(
            new Error(
              "请输入有效的 HTTP、HTTPS 或 SOCKS5 代理地址，不含路径、查询参数或片段"
            )
          );
        }
      },
      trigger: "blur"
    }
  ],
  download_origins: [
    {
      validator: (_rule, value: string, callback) => {
        const origins = originLines(value);
        if (new Set(origins).size > 16) {
          callback(new Error("最多配置 16 个下载 origin"));
          return;
        }
        for (let index = 0; index < origins.length; index++) {
          try {
            const url = new URL(origins[index]);
            if (
              url.protocol !== "https:" ||
              !url.hostname ||
              url.username ||
              url["pass" + "word"] ||
              url.search ||
              url.hash ||
              url.pathname !== "/"
            )
              throw new Error();
          } catch {
            callback(
              new Error(
                `第 ${index + 1} 个非空行须为完整 HTTPS origin，不含账号、密码、路径或参数`
              )
            );
            return;
          }
        }
        callback();
      },
      trigger: "blur"
    }
  ]
};

const credentialsRules: FormRules = {
  username: [
    {
      validator: (_rule, value: string, callback) => {
        const username = value.trim();
        callback(
          !username || [...username].length > 64 || /\p{Cc}/u.test(username)
            ? new Error("用户名须为 1–64 个字符，不能包含控制字符")
            : undefined
        );
      },
      trigger: "blur"
    }
  ],
  current_password: [
    { required: true, message: "请输入当前密码", trigger: "blur" }
  ],
  password: [
    {
      validator: (_rule, value: string, callback) => {
        const length = [...value].length;
        callback(
          length < 8 || length > 128 || !value.trim() || /\p{Cc}/u.test(value)
            ? new Error("密码须为 8–128 个字符，不能全为空白或包含控制字符")
            : undefined
        );
      },
      trigger: "blur"
    }
  ]
};

function fillForm(settings: Settings) {
  form.max_concurrent_tasks = settings.max_concurrent_tasks ?? 5;
  form.query_threshold = settings.query_threshold ?? 50;
  form.max_page_size = settings.max_page_size ?? 3000;
  form.same_origin_only = settings.same_origin_only ?? true;
  form.captcha_provider = settings.captcha_provider || "yescaptcha";
  form.captcha_url = settings.captcha_api?.url || "";
  form.captcha_method = settings.captcha_api?.method || "POST";
  form.captcha_response_field = settings.captcha_api?.response_field || "";
  form.captcha_headers = JSON.stringify(
    settings.captcha_api?.headers || {},
    null,
    2
  );
  form.captcha_body = settings.captcha_api?.body || "";
  form.captcha_timeout = settings.captcha_api?.timeout_seconds || 60;
  form.yescaptcha_key = settings.yescaptcha_key || "";
  form.yescaptcha_endpoint = settings.yescaptcha_endpoint || "international";
  form.proxy_url = settings.proxy_url || "";
  form.download_origins = (settings.download_origins || []).join("\n");
}

async function resetForm() {
  if (!savedSettings.value || loading.value || saving.value || migrating.value)
    return;
  fillForm(savedSettings.value);
  saveError.value = "";
  await nextTick();
  formRef.value?.clearValidate();
  queryFormRef.value?.clearValidate();
}

let loadRequest: Promise<void> | undefined;
let pageActive = false;

function loadSettings(): Promise<void> {
  if (loadRequest) return loadRequest;
  if (saving.value || dirty.value || credentialsSaving.value || migrating.value)
    return Promise.resolve();
  loading.value = true;
  loadError.value = "";
  loadRequest = api
    .settings()
    .then(settings => {
      // No editable form is shown until the complete existing values arrive.
      savedSettings.value = settings;
      fillForm(settings);
      saveError.value = "";
      migrateError.value = "";
    })
    .catch(error => {
      loadError.value = errorText(error);
      notifyError(error);
    })
    .finally(() => {
      loading.value = false;
      loadRequest = undefined;
    });
  return loadRequest;
}

async function saveSettings() {
  if (
    !savedSettings.value ||
    !formRef.value ||
    !queryFormRef.value ||
    loading.value ||
    saving.value ||
    migrating.value ||
    credentialsSaving.value ||
    !dirty.value
  )
    return;
  saving.value = true;
  saveError.value = "";
  try {
    const valid = await Promise.all([
      formRef.value.validate().catch(() => false),
      queryFormRef.value.validate().catch(() => false)
    ]);
    if (valid.some(value => !value)) return;
    // Keep read-only status fields out of PATCH.
    const settings = await api.patchSettings(editableSettings());
    savedSettings.value = settings;
    fillForm(settings);
    ElMessage.success("设置已保存");
  } catch (error) {
    saveError.value = errorText(error);
    notifyError(error);
  } finally {
    saving.value = false;
  }
}

function readSession() {
  const followsCurrentUsername =
    credentialsForm.username.trim() === currentUsername.value;
  currentUsername.value = getSession().user?.username || "";
  if (followsCurrentUsername && !credentialsSaving.value) {
    credentialsForm.username = currentUsername.value;
  }
}

async function resetCredentials() {
  if (credentialsSaving.value) return;
  credentialsForm.username = currentUsername.value;
  credentialsForm.password = "";
  credentialsForm.current_password = "";
  credentialsError.value = "";
  await nextTick();
  credentialsFormRef.value?.clearValidate();
}

async function changeCredentials() {
  if (
    credentialsSaving.value ||
    loading.value ||
    saving.value ||
    migrating.value ||
    !credentialsFormRef.value
  )
    return;
  credentialsSaving.value = true;
  credentialsError.value = "";
  try {
    if (!(await credentialsFormRef.value.validate().catch(() => false))) return;
    const body: CredentialsChange = {
      username: credentialsForm.username.trim(),
      password: credentialsForm.password,
      current_password: credentialsForm.current_password
    };
    const session = await api.changeCredentials(body);
    currentUsername.value = session.user?.username || "";
    credentialsForm.username = currentUsername.value;
    credentialsForm.password = "";
    credentialsForm.current_password = "";
    await nextTick();
    credentialsFormRef.value?.clearValidate();
    ElMessage.success("管理员用户名和密码已更新");
  } catch (error) {
    credentialsError.value = errorText(error);
    notifyError(error);
  } finally {
    credentialsSaving.value = false;
  }
}

async function migrateDatabase() {
  if (
    migrating.value ||
    loading.value ||
    saving.value ||
    credentialsSaving.value ||
    !databaseStatus.value?.needs_migration
  )
    return;
  migrating.value = true;
  migrateError.value = "";
  try {
    const versionChanged =
      databaseStatus.value.current_version !==
      databaseStatus.value.target_version;
    await ElMessageBox.confirm(
      versionChanged
        ? `将数据库从 v${databaseStatus.value.current_version} 迁移到 v${databaseStatus.value.target_version}，是否继续？`
        : "将补全当前版本缺失的数据表，是否继续？",
      "迁移数据库",
      {
        type: "warning",
        confirmButtonText: "开始迁移",
        cancelButtonText: "取消"
      }
    );
    const result = await api.migrateDatabase();
    if (savedSettings.value) {
      savedSettings.value = {
        ...savedSettings.value,
        database: {
          current_version: result.current_version,
          target_version: result.target_version,
          needs_migration: result.needs_migration,
          pending_steps: result.pending_steps
        }
      };
    }
    ElMessage.success(
      result.migrated
        ? `数据库已迁移到 v${result.current_version}`
        : "数据库已是最新版本"
    );
  } catch (error) {
    if (error !== "cancel" && error !== "close") {
      migrateError.value = errorText(error);
      notifyError(error);
    }
  } finally {
    migrating.value = false;
  }
}

function activate() {
  if (pageActive) return;
  pageActive = true;
  readSession();
  void loadSettings();
}
onMounted(() => {
  window.addEventListener("fofa:session-changed", readSession);
  window.addEventListener("fofa:disconnected", readSession);
  activate();
});
onActivated(activate);
onDeactivated(() => {
  pageActive = false;
});
onBeforeUnmount(() => {
  pageActive = false;
  window.removeEventListener("fofa:session-changed", readSession);
  window.removeEventListener("fofa:disconnected", readSession);
});
</script>

<template>
  <PanelPage
    title="面板设置"
    description="配置查询规则、任务并发、验证码服务、FOFA 请求代理与下载域名，管理管理员账号及数据库迁移。"
  >
    <template #actions>
      <el-tag
        v-if="dirty"
        type="warning"
        effect="plain"
        data-testid="settings-dirty"
        >有未保存的修改</el-tag
      >
      <el-button
        :loading="loading"
        :disabled="saving || dirty || credentialsSaving || migrating"
        data-testid="settings-refresh"
        @click="loadSettings"
        >重新读取</el-button
      >
    </template>

    <el-alert
      v-if="loadError"
      :title="`设置读取失败：${loadError}`"
      :description="
        savedSettings
          ? '保留上次读取的设置，可重新读取后再修改。'
          : '成功读取现有设置后才能编辑和保存，请重试。'
      "
      type="error"
      show-icon
      :closable="false"
      data-testid="settings-load-error"
    />

    <el-alert
      v-if="databaseStatus?.needs_migration"
      :title="
        databaseStatus.current_version !== databaseStatus.target_version
          ? `当前数据库为 v${databaseStatus.current_version}，可手动迁移到 v${databaseStatus.target_version}`
          : '检测到数据库缺少扩展数据表，可手动执行迁移'
      "
      description="启动时不会自动迁移旧库；请确认无运行中任务后，在右侧“数据库迁移”中点击迁移。"
      type="warning"
      show-icon
      :closable="false"
      data-testid="settings-database-notice"
    />

    <div class="settings-layout">
      <section
        v-loading="loading && !!savedSettings"
        class="panel-card settings-form-card"
        aria-label="服务设置"
        data-testid="settings-form-card"
      >
        <div class="panel-toolbar">
          <h2>服务设置</h2>
          <el-tag
            v-if="savedSettings"
            :type="configured ? 'success' : 'info'"
            effect="plain"
            data-testid="settings-configured"
            >{{ configured ? "验证码服务已配置" : "验证码服务未配置" }}</el-tag
          >
        </div>
        <el-skeleton
          v-if="loading && !savedSettings"
          :rows="10"
          animated
          aria-label="正在读取已有设置"
          data-testid="settings-loading"
        />
        <el-empty v-else-if="!savedSettings" description="尚未读取到服务设置"
          ><el-button
            type="primary"
            data-testid="settings-retry"
            @click="loadSettings"
            >重新读取设置</el-button
          ></el-empty
        >
        <el-form
          v-else
          ref="formRef"
          :model="form"
          :rules="rules"
          label-position="top"
          :disabled="loading || saving || migrating"
          data-testid="settings-form"
          @submit.prevent="saveSettings"
        >
          <el-alert
            v-if="saveError"
            :title="saveError"
            type="error"
            show-icon
            :closable="false"
            class="settings-error"
            data-testid="settings-save-error"
          />
          <el-form-item label="验证码服务" prop="captcha_provider">
            <el-radio-group
              v-model="form.captcha_provider"
              data-testid="settings-captcha-provider"
            >
              <el-radio value="yescaptcha">YesCaptcha</el-radio>
              <el-radio value="custom">自定义 API</el-radio>
            </el-radio-group>
          </el-form-item>
          <template v-if="form.captcha_provider === 'yescaptcha'">
            <el-form-item
              label="YesCaptcha Key"
              prop="yescaptcha_key"
              for="settings-yescaptcha-key"
            >
              <el-input
                id="settings-yescaptcha-key"
                v-model="form.yescaptcha_key"
                type="text"
                autocomplete="off"
                maxlength="512"
                placeholder="输入 YesCaptcha Key"
                data-testid="settings-yescaptcha-key"
              />
            </el-form-item>
            <el-form-item
              label="YesCaptcha 服务区域"
              prop="yescaptcha_endpoint"
              for="settings-yescaptcha-endpoint"
            >
              <el-radio-group
                id="settings-yescaptcha-endpoint"
                v-model="form.yescaptcha_endpoint"
                aria-label="YesCaptcha 服务区域"
                data-testid="settings-yescaptcha-endpoint"
              >
                <el-radio
                  value="international"
                  data-testid="settings-endpoint-international"
                  >国际服务</el-radio
                >
                <el-radio
                  value="domestic"
                  data-testid="settings-endpoint-domestic"
                  >国内服务</el-radio
                >
              </el-radio-group>
              <p class="field-hint">根据后端所在网络选择服务区域。</p>
            </el-form-item>
          </template>
          <template v-else>
            <el-form-item label="API 地址" prop="captcha_url">
              <el-input
                v-model="form.captcha_url"
                placeholder="https://captcha.example.com/token"
                data-testid="settings-captcha-url"
              />
            </el-form-item>
            <el-form-item label="请求方法" prop="captcha_method">
              <el-select
                v-model="form.captcha_method"
                data-testid="settings-captcha-method"
              >
                <el-option
                  v-for="method in ['GET', 'POST', 'PUT', 'PATCH', 'DELETE']"
                  :key="method"
                  :label="method"
                  :value="method"
                />
              </el-select>
            </el-form-item>
            <el-form-item label="响应字段" prop="captcha_response_field">
              <el-input
                v-model="form.captcha_response_field"
                placeholder="data.token"
                data-testid="settings-captcha-response-field"
              />
              <p class="field-hint">
                支持 data.token、data[0].token；纯文本或 JSON 字符串响应留空。
              </p>
            </el-form-item>
            <el-form-item label="请求头（JSON）" prop="captcha_headers">
              <el-input
                v-model="form.captcha_headers"
                type="textarea"
                :rows="4"
                spellcheck="false"
                data-testid="settings-captcha-headers"
              />
            </el-form-item>
            <el-form-item label="请求体" prop="captcha_body">
              <el-input
                v-model="form.captcha_body"
                type="textarea"
                :rows="6"
                spellcheck="false"
                data-testid="settings-captcha-body"
              />
              <p v-pre class="field-hint">
                地址、请求头和请求体可用 {{ website_url }}、{{
                  website_key
                }}、{{ page_action }}。
              </p>
            </el-form-item>
            <el-form-item label="超时（秒）" prop="captcha_timeout">
              <el-input-number
                v-model="form.captcha_timeout"
                :min="1"
                :max="120"
              />
            </el-form-item>
          </template>
          <el-form-item
            label="并发任务上限"
            prop="max_concurrent_tasks"
            for="settings-max-concurrent-tasks"
          >
            <el-input-number
              id="settings-max-concurrent-tasks"
              v-model="form.max_concurrent_tasks"
              :min="0"
              :max="Number.MAX_SAFE_INTEGER"
              :precision="0"
              controls-position="right"
              data-testid="settings-max-concurrent-tasks"
            />
            <p class="field-hint">
              默认 5，0 表示不限制。超出上限的任务自动排队，保存后立即生效。
            </p>
          </el-form-item>
          <el-form-item
            label="同源访问限制"
            prop="same_origin_only"
            for="settings-same-origin-only"
          >
            <el-switch
              id="settings-same-origin-only"
              v-model="form.same_origin_only"
              active-text="开启"
              inactive-text="关闭"
              data-testid="settings-same-origin-only"
            />
            <p class="field-hint">
              默认开启。关闭后允许跨站请求，接口仍需登录或 API Token。
            </p>
          </el-form-item>
          <el-form-item
            label="FOFA 请求代理"
            prop="proxy_url"
            for="settings-proxy-url"
          >
            <el-input
              id="settings-proxy-url"
              v-model="form.proxy_url"
              type="text"
              autocomplete="off"
              placeholder="留空使用直连"
              data-testid="settings-proxy-url"
            />
            <p class="field-hint">
              支持 HTTP、HTTPS、SOCKS5 /
              SOCKS5H；可包含完整用户名和密码。留空并保存恢复直连。
            </p>
          </el-form-item>
          <el-form-item
            label="额外允许的下载 origin（每行一个）"
            prop="download_origins"
            for="settings-download-origins"
          >
            <el-input
              id="settings-download-origins"
              v-model="form.download_origins"
              type="textarea"
              :rows="6"
              placeholder="https://static.fofa.info"
              data-testid="settings-download-origins"
            />
            <p class="field-hint">
              填写官网返回的完整 HTTPS origin，最多 16
              个，不含路径、参数或登录信息。空行和重复行会被忽略；留空清除额外配置。
            </p>
          </el-form-item>
          <p class="field-hint settings-effect">
            修改验证码或连接配置会取消相关任务；调整并发上限、查询规则或同源访问限制时，已提交的任务继续执行。
          </p>
          <div class="settings-save-bar">
            <el-button
              type="primary"
              native-type="submit"
              :loading="saving"
              :disabled="!dirty || loading || credentialsSaving || migrating"
              data-testid="settings-save"
              >保存设置</el-button
            >
            <el-button
              :disabled="!dirty || saving || loading || migrating"
              data-testid="settings-reset"
              @click="resetForm"
              >撤销修改</el-button
            >
            <span class="panel-muted" aria-live="polite">{{
              saving
                ? "正在保存…"
                : dirty
                  ? "修改尚未保存"
                  : "当前显示已保存的设置"
            }}</span>
          </div>
        </el-form>
      </section>

      <aside class="settings-sidebar">
        <section
          class="panel-card"
          aria-label="管理员账号"
          data-testid="settings-credentials"
        >
          <h2>管理员账号</h2>
          <p class="settings-current-admin">
            当前管理员：<strong data-testid="settings-current-username">{{
              currentUsername || "尚未读取"
            }}</strong>
          </p>
          <el-alert
            v-if="credentialsError"
            :title="credentialsError"
            type="error"
            show-icon
            :closable="false"
            class="settings-error"
            data-testid="credentials-error"
          />
          <el-form
            ref="credentialsFormRef"
            :model="credentialsForm"
            :rules="credentialsRules"
            label-position="top"
            :disabled="credentialsSaving || migrating"
            @submit.prevent="changeCredentials"
          >
            <el-form-item
              label="新用户名"
              prop="username"
              for="credentials-username"
            >
              <el-input
                id="credentials-username"
                v-model="credentialsForm.username"
                type="text"
                autocomplete="username"
                placeholder="输入管理员用户名"
                data-testid="credentials-username"
              />
            </el-form-item>
            <el-form-item
              label="当前密码"
              prop="current_password"
              for="credentials-current-password"
            >
              <el-input
                id="credentials-current-password"
                v-model="credentialsForm.current_password"
                type="text"
                autocomplete="off"
                placeholder="输入当前密码以确认修改"
                data-testid="credentials-current-password"
              />
            </el-form-item>
            <el-form-item
              label="新密码"
              prop="password"
              for="credentials-password"
            >
              <el-input
                id="credentials-password"
                v-model="credentialsForm.password"
                type="text"
                autocomplete="off"
                placeholder="输入 8–128 个字符的新密码"
                data-testid="credentials-password"
              />
            </el-form-item>
            <p class="field-hint settings-effect">
              保存后使用新用户名和密码登录，当前登录状态会自动更新。
            </p>
            <div class="settings-save-bar">
              <el-button
                native-type="submit"
                type="primary"
                :loading="credentialsSaving"
                :disabled="!credentialsDirty || loading || saving || migrating"
                data-testid="credentials-submit"
                >更新管理员账号</el-button
              >
              <el-button
                :disabled="!credentialsDirty || credentialsSaving || migrating"
                data-testid="credentials-reset"
                @click="resetCredentials"
                >撤销修改</el-button
              >
            </div>
          </el-form>
        </section>
        <section
          v-if="savedSettings"
          class="panel-card"
          aria-label="后端查询规则"
        >
          <h2>后端查询规则</h2>
          <el-form
            ref="queryFormRef"
            :model="form"
            :rules="rules"
            label-position="top"
            :disabled="loading || saving || migrating"
            @submit.prevent="saveSettings"
          >
            <el-form-item
              label="直接查询阈值（条）"
              prop="query_threshold"
              for="settings-query-threshold"
            >
              <el-input-number
                id="settings-query-threshold"
                v-model="form.query_threshold"
                :min="1"
                :precision="0"
                controls-position="right"
                data-testid="settings-query-threshold"
              />
              <p class="field-hint">
                默认 50，超过阈值时使用下载；账号剩余额度低于阈值时自动停用。
              </p>
            </el-form-item>
            <el-form-item
              label="每页条数上限（条）"
              prop="max_page_size"
              for="settings-max-page-size"
            >
              <el-input-number
                id="settings-max-page-size"
                v-model="form.max_page_size"
                :min="1"
                :precision="0"
                controls-position="right"
                data-testid="settings-max-page-size"
              />
              <p class="field-hint">默认 3000，可自行调大。</p>
            </el-form-item>
            <div class="settings-save-bar">
              <el-button
                type="primary"
                native-type="submit"
                :loading="saving"
                :disabled="!dirty || loading || credentialsSaving || migrating"
                data-testid="settings-query-save"
                >保存设置</el-button
              >
              <el-button
                :disabled="!dirty || saving || loading || migrating"
                data-testid="settings-query-reset"
                @click="resetForm"
                >撤销修改</el-button
              >
            </div>
          </el-form>
        </section>
        <section
          v-if="databaseStatus"
          class="panel-card"
          aria-label="数据库迁移"
          data-testid="settings-database"
        >
          <div class="panel-toolbar">
            <h2>数据库迁移</h2>
            <el-tag
              :type="databaseStatus.needs_migration ? 'warning' : 'success'"
              effect="plain"
              data-testid="settings-database-status"
              >{{
                databaseStatus.needs_migration ? "待迁移" : "已是最新"
              }}</el-tag
            >
          </div>
          <dl class="settings-db-meta">
            <div>
              <dt>当前版本</dt>
              <dd data-testid="settings-database-current">
                v{{ databaseStatus.current_version }}
              </dd>
            </div>
            <div>
              <dt>目标版本</dt>
              <dd data-testid="settings-database-target">
                v{{ databaseStatus.target_version }}
              </dd>
            </div>
          </dl>
          <el-alert
            v-if="migrateError"
            :title="migrateError"
            type="error"
            show-icon
            :closable="false"
            class="settings-error"
            data-testid="settings-database-error"
          />
          <ul
            v-if="databaseStatus.pending_steps.length"
            class="settings-db-steps"
            data-testid="settings-database-steps"
          >
            <li v-for="step in databaseStatus.pending_steps" :key="step.id">
              <strong>{{ step.title }}</strong>
              <span>{{ step.description }}</span>
            </li>
          </ul>
          <p v-else class="field-hint settings-effect">
            当前数据库结构已是最新版本，无需迁移。
          </p>
          <div class="settings-save-bar">
            <el-button
              type="primary"
              :loading="migrating"
              :disabled="
                !databaseStatus.needs_migration ||
                loading ||
                saving ||
                credentialsSaving
              "
              data-testid="settings-database-migrate"
              @click="migrateDatabase"
              >迁移数据库</el-button
            >
          </div>
        </section>
      </aside>
    </div>
  </PanelPage>
</template>

<style scoped>
.settings-layout {
  display: grid;
  grid-template-columns: minmax(0, 1.5fr) minmax(300px, 1fr);
  gap: 20px;
  align-items: start;
}

.settings-form-card {
  min-width: 0;
}

.settings-layout .panel-toolbar h2 {
  margin-bottom: 0;
}

.settings-layout :deep(.el-form-item__content) {
  display: block;
}

.settings-sidebar {
  display: grid;
  gap: 20px;
  min-width: 0;
}

.settings-error {
  margin-bottom: 18px;
}

.settings-effect {
  margin-bottom: 18px;
}

.settings-save-bar {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  align-items: center;
}

.settings-save-bar :deep(.el-button + .el-button) {
  margin-left: 0;
}

.settings-current-admin {
  margin-bottom: 18px;
  font-size: 13px;
  color: var(--el-text-color-secondary);
  overflow-wrap: anywhere;
}

.settings-current-admin strong {
  color: var(--el-text-color-primary);
}

.settings-db-meta {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  padding: 12px;
  margin: 0 0 16px;
  background: var(--el-fill-color-light);
  border: 1px solid var(--el-border-color-lighter);
  border-radius: 8px;
}

.settings-db-meta dt {
  font-size: 12px;
  color: var(--el-text-color-secondary);
}

.settings-db-meta dd {
  margin: 4px 0 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--el-text-color-primary);
}

.settings-db-steps {
  display: grid;
  gap: 10px;
  padding: 0;
  margin: 0 0 18px;
  list-style: none;
}

.settings-db-steps li {
  display: grid;
  gap: 4px;
  padding: 10px 12px;
  background: var(--el-fill-color-blank);
  border: 1px solid var(--el-border-color-lighter);
  border-radius: 8px;
}

.settings-db-steps strong {
  font-size: 13px;
  color: var(--el-text-color-primary);
}

.settings-db-steps span {
  font-size: 12px;
  line-height: 1.6;
  color: var(--el-text-color-secondary);
  overflow-wrap: anywhere;
}

@media (width <= 1050px) {
  .settings-layout {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
