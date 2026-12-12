<script setup lang="ts">
import { computed, ref } from "vue";
import dayjs from "dayjs";
import type { Account } from "@/api/panel";
import { downloadBlob } from "@/utils/download";
import { notifyError, numberText } from "@/utils/panel";

const props = defineProps<{
  accounts: Account[];
  filtered: Account[];
  selected: Account[];
  disabled: boolean;
}>();

const open = ref(false);
const scope = ref<"selected" | "filtered" | "accounts">("accounts");
const rows = computed(() => props[scope.value]);

function showExport() {
  scope.value = props.selected.length
    ? "selected"
    : props.filtered.length < props.accounts.length
      ? "filtered"
      : "accounts";
  open.value = true;
}

function exportAccounts() {
  if (props.disabled || !rows.value.length) return;
  try {
    const stamp = dayjs().format("YYYYMMDD_HHmmss");
    const text = rows.value
      .map(account =>
        [
          account.email,
          account.password,
          account.access_token,
          account.refresh_token
        ].join("---")
      )
      .join("\r\n");
    downloadBlob(
      new Blob([text], { type: "text/plain;charset=utf-8" }),
      `fofa_accounts_${stamp}.txt`
    );
    open.value = false;
  } catch (error) {
    notifyError(error);
  }
}
</script>

<template>
  <el-button
    :disabled="disabled || !accounts.length"
    data-testid="accounts-export-open"
    @click="showExport"
    >导出账号</el-button
  >
  <el-dialog
    v-model="open"
    title="导出账号"
    width="min(500px, calc(100vw - 32px))"
    data-testid="accounts-export-dialog"
  >
    <el-form label-position="top">
      <el-form-item label="导出范围">
        <el-radio-group v-model="scope" aria-label="导出范围">
          <el-radio value="selected" :disabled="!selected.length"
            >已选（{{ numberText(selected.length) }}）</el-radio
          >
          <el-radio value="filtered" :disabled="!filtered.length"
            >筛选结果（{{ numberText(filtered.length) }}）</el-radio
          >
          <el-radio value="accounts"
            >全部（{{ numberText(accounts.length) }}）</el-radio
          >
        </el-radio-group>
      </el-form-item>
      <el-form-item label="TXT 格式（每行一个账号）">
        <span class="mono">账号---密码---Access token---Refresh token</span>
      </el-form-item>
    </el-form>
    <template #footer>
      <el-button @click="open = false">取消</el-button>
      <el-button
        type="primary"
        :disabled="disabled || !rows.length"
        data-testid="accounts-export-submit"
        @click="exportAccounts"
        >导出 {{ numberText(rows.length) }} 个账号</el-button
      >
    </template>
  </el-dialog>
</template>
