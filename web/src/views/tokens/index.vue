<script setup lang="ts">
import { computed, nextTick, onActivated, onMounted, reactive, ref } from "vue";
import { useNow } from "@vueuse/core";
import {
  ElMessage,
  ElMessageBox,
  type FormInstance,
  type FormRules
} from "element-plus";
import { api, type APIToken, type APITokenCreate } from "@/api/panel";
import { copyText, dateText, notifyError, numberText } from "@/utils/panel";
import PanelPage from "@/components/PanelPage.vue";
defineOptions({ name: "ApiTokens" });
const errorText = (error: unknown) =>
  error instanceof Error ? error.message : "操作失败，请稍后重试";
const tokens = ref<APIToken[]>([]);
const tokensLoaded = ref(false);
const tokensLoading = ref(false);
const tokensLoadError = ref("");
const tokenError = ref("");
const tokenPending = ref("");
const tokenFormRef = ref<FormInstance>();
const editorOpen = ref(false);
const editingId = ref("");
const editorError = ref("");
const tokenForm = reactive<{
  name: string;
  expires_at: Date | null;
  request_limit: number | undefined;
  data_limit: number | undefined;
}>({ name: "", expires_at: null, request_limit: 0, data_limit: 0 });
const tokensBusy = computed(() => tokensLoading.value || !!tokenPending.value);
const savingToken = computed(() => tokenPending.value === "save");
const now = useNow({ interval: 1000 });
const expiryShortcuts = [1, 7, 30, 90].map(days => ({
  text: `${days} 天`,
  value: () => new Date(Date.now() + days * 86400000)
}));
const limitRule = {
  validator: (_rule, value: number | undefined, callback) =>
    callback(
      value != null && (!Number.isSafeInteger(value) || value < 0)
        ? new Error("请输入非负整数，0 表示不限")
        : undefined
    ),
  trigger: "blur"
};

const tokenRules: FormRules = {
  name: [
    {
      validator: (_rule, value: string, callback) => {
        const name = value.trim();
        callback(
          !name || [...name].length > 128 || /\p{Cc}/u.test(name)
            ? new Error("Token 名称须为 1–128 个字符，不能包含控制字符")
            : undefined
        );
      },
      trigger: "blur"
    }
  ],
  expires_at: [
    {
      validator: (_rule, value: Date | null, callback) =>
        callback(
          value && Number.isNaN(value.getTime())
            ? new Error("请选择有效的日期时间")
            : undefined
        ),
      trigger: "change"
    }
  ],
  request_limit: [limitRule],
  data_limit: [limitRule]
};

const statusLabels: Record<APIToken["status"], string> = {
  active: "已启用",
  disabled: "已停用",
  expired: "已过期",
  request_exhausted: "次数已用完",
  data_exhausted: "查询量已用完"
};
function tokenStatus(token: APIToken): APIToken["status"] {
  if (!token.enabled) return "disabled";
  if (token.expires_at && Date.parse(token.expires_at) <= now.value.getTime())
    return "expired";
  if (token.remaining_requests === 0) return "request_exhausted";
  if (token.remaining_data === 0) return "data_exhausted";
  return "active";
}
function tokenColor(token: APIToken) {
  const status = tokenStatus(token);
  return status === "active"
    ? "success"
    : status === "disabled"
      ? "info"
      : "danger";
}
const remainingText = (value: number | null) =>
  value == null ? "不限" : numberText(value);
function replaceToken(token: APIToken) {
  tokens.value = tokens.value.map(item =>
    item.id === token.id ? token : item
  );
}

async function openEditor(token?: APIToken) {
  if (tokensBusy.value || !tokensLoaded.value) return;
  editingId.value = token?.id || "";
  tokenForm.name = token?.name || "";
  tokenForm.expires_at = token?.expires_at ? new Date(token.expires_at) : null;
  tokenForm.request_limit = token?.request_limit || 0;
  tokenForm.data_limit = token?.data_limit || 0;
  editorError.value = "";
  editorOpen.value = true;
  await nextTick();
  tokenFormRef.value?.clearValidate();
}

let tokensRequest: Promise<void> | undefined;

function loadTokens(): Promise<void> {
  if (tokensRequest) return tokensRequest;
  if (tokenPending.value) return Promise.resolve();
  tokensLoading.value = true;
  tokensLoadError.value = "";
  // List reads and mutations share one lock, so a late list response cannot
  // replace the result of a successful create, toggle or delete.
  tokensRequest = api
    .tokens()
    .then(result => {
      tokens.value = result.tokens;
      tokensLoaded.value = true;
    })
    .catch(error => {
      tokensLoadError.value = errorText(error);
      notifyError(error);
    })
    .finally(() => {
      tokensLoading.value = false;
      tokensRequest = undefined;
    });
  return tokensRequest;
}

async function saveToken() {
  if (tokensBusy.value || !tokensLoaded.value || !tokenFormRef.value) return;
  tokenPending.value = "save";
  editorError.value = "";
  try {
    if (!(await tokenFormRef.value.validate().catch(() => false))) return;
    const body: APITokenCreate = {
      name: tokenForm.name.trim(),
      expires_at: tokenForm.expires_at?.toISOString() || "",
      request_limit: tokenForm.request_limit ?? 0,
      data_limit: tokenForm.data_limit ?? 0
    };
    if (editingId.value) {
      replaceToken(await api.patchToken(editingId.value, body));
      ElMessage.success("Token 设置已更新");
    } else {
      tokens.value = [await api.createToken(body), ...tokens.value];
      ElMessage.success("API Token 已生成");
    }
    editorOpen.value = false;
  } catch (error) {
    editorError.value = errorText(error);
    notifyError(error);
  } finally {
    tokenPending.value = "";
  }
}

async function toggleToken(token: APIToken) {
  if (tokensBusy.value) return;
  tokenPending.value = `toggle:${token.id}`;
  tokenError.value = "";
  try {
    const updated = await api.patchToken(token.id, { enabled: !token.enabled });
    replaceToken(updated);
    ElMessage.success(
      updated.enabled ? "API Token 已启用" : "API Token 已停用"
    );
  } catch (error) {
    tokenError.value = errorText(error);
    notifyError(error);
  } finally {
    tokenPending.value = "";
  }
}

async function resetUsage(token: APIToken) {
  if (tokensBusy.value || token.pending_requests > 0) return;
  tokenPending.value = `reset:${token.id}`;
  tokenError.value = "";
  try {
    await ElMessageBox.confirm(
      `将「${token.name}」的累计请求次数和查询量清零，是否继续？`,
      "重置用量",
      { type: "warning", confirmButtonText: "重置", cancelButtonText: "取消" }
    );
    replaceToken(await api.resetTokenUsage(token.id));
    ElMessage.success("用量已重置");
  } catch (error) {
    if (error !== "cancel" && error !== "close") {
      tokenError.value = errorText(error);
      notifyError(error);
    }
  } finally {
    tokenPending.value = "";
  }
}

async function deleteToken(token: APIToken) {
  if (tokensBusy.value) return;
  tokenPending.value = `delete:${token.id}`;
  tokenError.value = "";
  try {
    await ElMessageBox.confirm(
      `确定删除 API Token「${token.name}」吗？删除后无法恢复，使用此 Token 的请求将不再被授权。`,
      "删除 API Token",
      { type: "warning", confirmButtonText: "删除", cancelButtonText: "取消" }
    );
    await api.deleteToken(token.id);
    tokens.value = tokens.value.filter(item => item.id !== token.id);
    ElMessage.success("API Token 已删除");
  } catch (error) {
    if (error !== "cancel" && error !== "close") {
      tokenError.value = errorText(error);
      notifyError(error);
    }
  } finally {
    tokenPending.value = "";
  }
}

onMounted(loadTokens);
onActivated(loadTokens);
</script>
<template>
  <PanelPage title="API Token">
    <section class="panel-card token-card" aria-label="API Token 管理">
      <div class="panel-toolbar">
        <div class="inline-items">
          <h2>API Token</h2>
          <el-tag v-if="tokensLoaded" effect="plain" type="info"
            >{{ numberText(tokens.length) }} 个</el-tag
          >
        </div>
        <div class="inline-items">
          <el-button
            :loading="tokensLoading"
            :disabled="!!tokenPending"
            data-testid="token-refresh"
            @click="loadTokens"
            >刷新列表</el-button
          >
          <el-button
            type="primary"
            :disabled="tokensBusy || !tokensLoaded"
            data-testid="token-open-create"
            @click="openEditor()"
            >生成 Token</el-button
          >
        </div>
      </div>
      <el-alert
        v-if="tokensLoadError"
        :title="`API Token 列表读取失败：${tokensLoadError}`"
        :description="
          tokensLoaded
            ? '保留上次读取的列表，请刷新后重试。'
            : '请刷新列表后再生成 Token。'
        "
        type="error"
        show-icon
        :closable="false"
        class="token-error"
        data-testid="token-load-error"
      />
      <el-alert
        v-if="tokenError"
        :title="tokenError"
        type="error"
        show-icon
        :closable="false"
        class="token-error"
        data-testid="token-error"
      />
      <div
        v-loading="tokensLoading && tokensLoaded"
        data-testid="token-list"
        :aria-busy="tokensLoading"
      >
        <el-skeleton
          v-if="tokensLoading && !tokensLoaded"
          :rows="5"
          animated
          aria-label="正在读取 API Token 列表"
        />
        <el-empty
          v-else-if="!tokensLoaded"
          description="尚未读取到 API Token 列表，请点击刷新列表"
        />
        <el-empty
          v-else-if="tokens.length === 0"
          description="还没有 API Token"
        />
        <ul v-else class="token-list">
          <li
            v-for="token in tokens"
            :key="token.id"
            class="token-record"
            :aria-labelledby="`token-heading-${token.id}`"
            :data-testid="`token-row-${token.id}`"
          >
            <div class="token-record-header">
              <div class="token-record-name">
                <h3 :id="`token-heading-${token.id}`">{{ token.name }}</h3>
                <el-tag :type="tokenColor(token)" effect="plain">{{
                  statusLabels[tokenStatus(token)]
                }}</el-tag>
              </div>
              <div class="inline-items token-actions">
                <el-button
                  size="small"
                  :disabled="tokensBusy"
                  :data-testid="`token-edit-${token.id}`"
                  @click="openEditor(token)"
                  >修改</el-button
                >
                <el-button
                  size="small"
                  :disabled="tokensBusy || token.pending_requests > 0"
                  :loading="tokenPending === `reset:${token.id}`"
                  :data-testid="`token-reset-${token.id}`"
                  @click="resetUsage(token)"
                  >重置用量</el-button
                >
                <el-button
                  size="small"
                  :type="token.enabled ? 'warning' : 'primary'"
                  plain
                  :loading="tokenPending === `toggle:${token.id}`"
                  :disabled="tokensBusy"
                  :aria-label="`${token.enabled ? '停用' : '启用'} API Token ${token.name}`"
                  :data-testid="`token-toggle-${token.id}`"
                  @click="toggleToken(token)"
                  >{{ token.enabled ? "停用" : "启用" }}</el-button
                >
                <el-button
                  size="small"
                  type="danger"
                  plain
                  :loading="tokenPending === `delete:${token.id}`"
                  :disabled="tokensBusy"
                  :aria-label="`删除 API Token ${token.name}`"
                  :data-testid="`token-delete-${token.id}`"
                  @click="deleteToken(token)"
                  >删除</el-button
                >
              </div>
            </div>
            <div class="token-value-bar">
              <code class="mono token-value" aria-label="API Token">{{
                token.token
              }}</code>
              <el-button
                size="small"
                :aria-label="`复制 API Token ${token.name}`"
                :data-testid="`token-copy-${token.id}`"
                @click="copyText(token.token)"
                >复制</el-button
              >
            </div>
            <dl class="token-metrics" :data-testid="`token-usage-${token.id}`">
              <div>
                <dt>有效期</dt>
                <dd>
                  {{
                    token.expires_at ? dateText(token.expires_at) : "永久有效"
                  }}
                </dd>
              </div>
              <div>
                <dt>请求次数</dt>
                <dd>
                  <strong>{{ numberText(token.used_requests) }}</strong> /
                  {{
                    token.request_limit
                      ? numberText(token.request_limit)
                      : "不限"
                  }}
                </dd>
                <dd class="panel-muted">
                  剩余 {{ remainingText(token.remaining_requests) }}
                </dd>
              </div>
              <div>
                <dt>查询量（条）</dt>
                <dd>
                  <strong>{{ numberText(token.used_data) }}</strong> /
                  {{ token.data_limit ? numberText(token.data_limit) : "不限" }}
                </dd>
                <dd class="panel-muted">
                  剩余 {{ remainingText(token.remaining_data)
                  }}<span v-if="token.reserved_data">
                    · 处理中 {{ numberText(token.reserved_data) }} 条</span
                  >
                </dd>
              </div>
            </dl>
            <dl class="token-times">
              <div>
                <dt>创建时间</dt>
                <dd>{{ dateText(token.created_at) }}</dd>
              </div>
              <div>
                <dt>更新时间</dt>
                <dd>{{ dateText(token.updated_at) }}</dd>
              </div>
              <div>
                <dt>最近使用</dt>
                <dd>
                  {{
                    token.last_used_at
                      ? dateText(token.last_used_at)
                      : "尚未使用"
                  }}
                </dd>
              </div>
            </dl>
          </li>
        </ul>
      </div>
    </section>
    <el-dialog
      v-model="editorOpen"
      :title="editingId ? '修改 Token' : '生成 Token'"
      width="min(600px, calc(100vw - 32px))"
      :close-on-click-modal="!savingToken"
      :close-on-press-escape="!savingToken"
      :show-close="!savingToken"
      class="token-dialog"
      data-testid="token-editor"
    >
      <el-alert
        v-if="editorError"
        :title="editorError"
        type="error"
        show-icon
        :closable="false"
        class="token-error"
      />
      <el-form
        ref="tokenFormRef"
        :model="tokenForm"
        :rules="tokenRules"
        label-position="top"
        :disabled="savingToken"
        @submit.prevent="saveToken"
      >
        <el-form-item label="Token 名称" prop="name" for="token-name">
          <el-input
            id="token-name"
            v-model="tokenForm.name"
            autocomplete="off"
            placeholder="例如：资产同步脚本"
            data-testid="token-name"
          />
        </el-form-item>
        <el-form-item label="有效期" prop="expires_at" for="token-expires-at">
          <el-date-picker
            id="token-expires-at"
            v-model="tokenForm.expires_at"
            type="datetime"
            placeholder="永久有效"
            format="YYYY-MM-DD HH:mm:ss"
            :shortcuts="expiryShortcuts"
            clearable
            data-testid="token-expires-at"
          />
        </el-form-item>
        <div class="token-limit-fields">
          <el-form-item
            label="请求次数上限"
            prop="request_limit"
            for="token-request-limit"
          >
            <el-input-number
              id="token-request-limit"
              v-model="tokenForm.request_limit"
              :min="0"
              :max="Number.MAX_SAFE_INTEGER"
              :precision="0"
              controls-position="right"
              data-testid="token-request-limit"
            />
          </el-form-item>
          <el-form-item
            label="查询量上限（条）"
            prop="data_limit"
            for="token-data-limit"
          >
            <el-input-number
              id="token-data-limit"
              v-model="tokenForm.data_limit"
              :min="0"
              :max="Number.MAX_SAFE_INTEGER"
              :precision="0"
              controls-position="right"
              data-testid="token-data-limit"
            />
          </el-form-item>
        </div>
        <p class="field-hint token-policy-hint">
          0 表示不限。查询量按成功返回的数据条数累计，包含复用的下载。
        </p>
        <div class="token-editor-actions">
          <el-button :disabled="savingToken" @click="editorOpen = false"
            >取消</el-button
          >
          <el-button
            native-type="submit"
            type="primary"
            :loading="savingToken"
            :disabled="tokensLoading"
            data-testid="token-create"
            >{{ editingId ? "保存修改" : "生成 Token" }}</el-button
          >
        </div>
      </el-form>
    </el-dialog>
  </PanelPage>
</template>
<style scoped>
.token-error {
  margin-bottom: 18px;
}
.token-card .panel-toolbar h2 {
  margin-bottom: 0;
}

.token-list {
  display: grid;
  gap: 14px;
  padding: 0;
  margin: 0;
  list-style: none;
}

.token-record {
  min-width: 0;
  padding: 18px;
  border: 1px solid var(--el-border-color-lighter);
  border-radius: 8px;
}

.token-record-header,
.token-record-name {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  align-items: center;
}

.token-record-header {
  justify-content: space-between;
}

.token-record-name {
  min-width: 0;
}

.token-record-name h3 {
  font-size: 14px;
  font-weight: 600;
  overflow-wrap: anywhere;
}

.token-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.token-value-bar {
  display: flex;
  gap: 12px;
  align-items: flex-start;
  padding: 12px;
  margin-top: 14px;
  background: var(--el-fill-color-light);
  border-radius: 6px;
}

.token-value {
  flex: 1;
  min-width: 0;
  font-size: 13px;
  line-height: 1.8;
  overflow-wrap: anywhere;
  white-space: pre-wrap;
}

.token-times,
.token-metrics {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 14px;
  margin-top: 14px;
  font-size: 12px;
  line-height: 1.8;
}

.token-times dt,
.token-metrics dt {
  color: var(--el-text-color-secondary);
}

.token-times dd,
.token-metrics dd {
  margin: 0;
  overflow-wrap: anywhere;
}

.token-metrics {
  padding-block: 6px 14px;
  border-bottom: 1px solid var(--el-border-color-lighter);
  font-size: 13px;
}
.token-limit-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px;
}
:deep(.el-date-editor.el-input),
.token-limit-fields :deep(.el-input-number) {
  width: 100%;
}
.token-policy-hint {
  margin-top: 0;
  margin-bottom: 20px;
}
.token-editor-actions {
  display: flex;
  justify-content: flex-end;
}

@media (width <= 600px) {
  .token-record {
    padding: 12px;
  }

  .token-times,
  .token-metrics,
  .token-limit-fields {
    grid-template-columns: minmax(0, 1fr);
    gap: 8px;
  }
}
</style>
