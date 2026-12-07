import { ElMessage } from "element-plus";
import type { Job } from "@/api/panel";

export const statusNames: Record<Job["status"], string> = {
  queued: "排队中",
  running: "执行中",
  succeeded: "已完成",
  failed: "失败",
  cancelled: "已取消"
};
export const kindNames: Record<Job["kind"], string> = {
  login: "账号登录",
  quota: "刷新额度",
  search: "搜索查询"
};
export const statusColors: Record<
  Job["status"],
  "info" | "primary" | "success" | "danger" | "warning"
> = {
  queued: "info",
  running: "primary",
  succeeded: "success",
  failed: "danger",
  cancelled: "warning"
};
export const terminal = (job: Job) =>
  ["succeeded", "failed", "cancelled"].includes(job.status);
export const cellText = (value: unknown): string =>
  value == null
    ? ""
    : typeof value === "string"
      ? value
      : JSON.stringify(value);
export const pretty = (value: unknown): string =>
  value == null
    ? ""
    : typeof value === "string"
      ? value
      : JSON.stringify(value, null, 2);
export function dateText(value?: string | null) {
  if (!value || value.startsWith("0001-")) return "—";
  const date = new Date(value);
  return Number.isNaN(date.getTime())
    ? "—"
    : date.toLocaleString("zh-CN", { hour12: false });
}
export const numberText = (value?: number | null) =>
  value == null ? "未刷新" : value.toLocaleString("zh-CN");
function overlayTarget(): HTMLElement {
  const target =
    document.fullscreenElement ||
    document.webkitFullscreenElement ||
    document.mozFullScreenElement ||
    document.msFullscreenElement;
  return target instanceof HTMLElement ? target : document.body;
}
export function notifyError(error: unknown) {
  if (error === "cancel" || error === "close") return;
  ElMessage.error({
    message: error instanceof Error ? error.message : "操作失败，请稍后重试",
    appendTo: overlayTarget()
  });
}
export function notifyWarning(message: string) {
  ElMessage.warning({ message, appendTo: overlayTarget() });
}

function copyWithSelection(value: string): boolean {
  if (typeof document.execCommand !== "function") return false;

  const activeElement =
    document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null;
  const selection = document.getSelection();
  const ranges: Range[] = [];
  if (selection) {
    for (let i = 0; i < selection.rangeCount; i++) {
      ranges.push(selection.getRangeAt(i).cloneRange());
    }
  }

  const textarea = document.createElement("textarea");
  textarea.value = value;
  textarea.readOnly = true;
  textarea.tabIndex = -1;
  textarea.style.cssText =
    "position:fixed;top:0;left:0;opacity:0;pointer-events:none;";
  // Keep focus inside an open dialog when its focus trap is active.
  const target =
    activeElement?.closest('dialog, [role="dialog"], [role="alertdialog"]') ??
    overlayTarget();
  target.appendChild(textarea);
  try {
    textarea.focus({ preventScroll: true });
    textarea.select();
    textarea.setSelectionRange(0, value.length);
    return document.execCommand("copy");
  } finally {
    textarea.remove();
    activeElement?.focus({ preventScroll: true });
    if (selection) {
      selection.removeAllRanges();
      ranges.forEach(range => selection.addRange(range));
    }
  }
}

export async function copyText(value: string) {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(value);
      ElMessage.success({ message: "已复制", appendTo: overlayTarget() });
      return;
    }
  } catch {
    // The API can exist while clipboard permission is denied.
  }

  // Run synchronously on HTTP so copying retains the click's user activation.
  try {
    if (copyWithSelection(value)) {
      ElMessage.success({ message: "已复制", appendTo: overlayTarget() });
      return;
    }
  } catch {
    // Some browsers also block selection-based copying.
  }
  notifyWarning("浏览器未允许复制，请选中文本手动复制");
}
