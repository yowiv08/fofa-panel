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
export function notifyError(error: unknown) {
  if (error === "cancel" || error === "close") return;
  ElMessage.error(
    error instanceof Error ? error.message : "操作失败，请稍后重试"
  );
}
export async function copyText(value: string) {
  try {
    await navigator.clipboard.writeText(value);
    ElMessage.success("已复制");
  } catch {
    ElMessage.warning("浏览器未允许复制，请选中文本手动复制");
  }
}
