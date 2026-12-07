#!/usr/bin/env node
/**
 * Real FOFA UI verification. Running without --help/--self-test performs a real
 * login, quota refreshes, and AT MOST TWO searches through the UI.
 *
 * From the repository root:
 *   node web/scripts/live-ui-test.mjs --base=http://127.0.0.1:8789 --data=../data
 *   node web/scripts/live-ui-test.mjs --resume
 *   node web/scripts/live-ui-test.mjs --self-test
 *
 * Paths do not depend on cwd: --data is relative to web/, so ../data means
 * <repository>/data. Report: <repository>/.tmp/ui-live-report.json.
 * CLI overrides FOFA_UI_BASE, FOFA_UI_DATA, FOFA_UI_RESUME, FOFA_UI_HEADED,
 * FOFA_UI_TIMEOUT_MS and FOFA_UI_CHROME. Chrome defaults to the installed system
 * Chrome (channel: "chrome"); --chrome may specify its executable explicitly.
 * FOFA_PANEL_USERNAME and FOFA_PANEL_PASSWORD are required for real execution.
 * Node and the browser create separate panel sessions. Their cookies remain in
 * memory and are revoked on exit where possible. --data identifies the report
 * for resume only; no administrator-token file is read.
 *
 * A fresh isolated browser context is used; credentials, headers, storageState,
 * HAR, tracing and video are never written. Only the search-result panel is
 * screenshotted. CSV/JSON exports contain the requested search results.
 *
 * The only searches are domain="example.com", page=1, full=false, fields in
 * host/ip/port/title order, size=50 then size=51. Maximum new consumption is
 * 50 + 2 (download probe) + 51 = 103 rows. A reused 51-row download adds zero
 * rows, so a full 50-row direct result should consume only 50 rows in total.
 * Login may use the backend's configured YesCaptcha service.
 *
 * Before every UI POST, intent and existing job IDs are durably saved. The
 * forwarded response's job ID is saved BEFORE the response reaches the UI.
 * Resume reads/waits existing jobs, including failed/cancelled ones; it never
 * clicks retry/continue-download and never repeats a dispatched POST. A lost
 * response is reconciled against the saved job-list baseline. Ambiguous or
 * missing candidates stop the script. A "prepared" step is safe to submit:
 * forwarding cannot occur until its "dispatched" state has been fsynced.
 * Keep this report and use --resume after interruption. A normal invocation
 * refuses to overwrite an existing report. Do not run other work on this
 * account during measurement; external usage changes the quota difference.
 */

import fs from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { createHash, randomUUID } from "node:crypto";
import { isDeepStrictEqual } from "node:util";

const webRoot = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  ".."
);
const root = path.resolve(webRoot, "..");
const reportPath = path.join(root, ".tmp", "ui-live-report.json");
const lockPath = path.join(root, ".tmp", "ui-live-test.lock");
const QUERY = 'domain="example.com"';
const FIELDS = ["host", "ip", "port", "title"];
const VERSION = 1;
const terminal = job =>
  ["succeeded", "failed", "cancelled"].includes(job.status);
const now = () => new Date().toISOString();
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const hash = value => createHash("sha256").update(value).digest("hex");

class LiveError extends Error {
  constructor(code, message) {
    super(message);
    this.code = code;
  }
}

function ensure(condition, code, message) {
  if (!condition) throw new LiveError(code, message);
}

function equal(actual, expected, message) {
  ensure(isDeepStrictEqual(actual, expected), "verification_failed", message);
}

function publicError(error) {
  // Playwright errors may include fill() arguments and API errors may contain
  // response bodies. Never serialize their message/stack/actual/expected.
  if (error instanceof LiveError)
    return { code: error.code, message: error.message };
  if (error?.name === "TimeoutError") {
    return {
      code: "ui_timeout",
      message:
        "等待 UI 超时。使用 --headed --resume 查看当前步骤；已发出的任务不会重新提交。"
    };
  }
  return {
    code: "unexpected_error",
    message:
      "脚本未完成。检查服务、Chrome、磁盘和当前 UI，随后使用 --resume；未保存原始异常以避免泄露凭据。"
  };
}

function booleanOption(value) {
  return (
    value === true || ["1", "true", "yes"].includes(String(value).toLowerCase())
  );
}

function panelCredentialsFrom(env = process.env) {
  const username = env.FOFA_PANEL_USERNAME?.trim();
  const password = env.FOFA_PANEL_PASSWORD;
  ensure(
    typeof username === "string" &&
      username.length > 0 &&
      typeof password === "string" &&
      password.length > 0,
    "panel_credentials_required",
    "请设置 FOFA_PANEL_USERNAME 和 FOFA_PANEL_PASSWORD；脚本不会读取或创建管理凭据。"
  );
  return { username, password };
}

function cookieHeaderFrom(setCookies) {
  const cookies = setCookies.map(value => value.split(";", 1)[0].trim());
  ensure(
    cookies.length > 0 &&
      cookies.every(value =>
        /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+=[^;\s,\r\n]+$/.test(value)
      ),
    "panel_session_cookie_missing",
    "面板登录未返回可用的会话 Cookie；未执行任何业务写入。"
  );
  return cookies.join("; ");
}

function validatePanelLogin(url, method, body, base, credentials, used) {
  ensure(
    !used &&
      method === "POST" &&
      url.origin === base &&
      url.pathname === "/api/admin/auth/login" &&
      !url.search &&
      !url.username &&
      !url["pass" + "word"],
    "unexpected_mutation",
    "仅允许一次同源面板登录请求；额外或不匹配的登录已拦截。"
  );
  equal(body, credentials, "面板登录提交参数不符合环境变量中的凭据，已拦截。");
}

function optionsFrom(argv = process.argv.slice(2), env = process.env) {
  const values = {};
  const flags = new Set(["resume", "headed", "help", "self-test"]);
  const strings = new Set(["base", "data", "chrome", "timeout-ms"]);
  for (let index = 0; index < argv.length; index++) {
    const arg = argv[index];
    ensure(
      arg.startsWith("--"),
      "invalid_option",
      "参数须使用 --name=value 或 --name value。"
    );
    const separator = arg.indexOf("=");
    const name = arg.slice(2, separator < 0 ? undefined : separator);
    ensure(
      flags.has(name) || strings.has(name),
      "invalid_option",
      "存在不支持的参数；使用 --help 查看用法。"
    );
    const value =
      separator < 0
        ? flags.has(name)
          ? true
          : argv[++index]
        : arg.slice(separator + 1);
    ensure(
      value !== undefined && !String(value).startsWith("--"),
      "invalid_option",
      "缺少参数值。"
    );
    values[name] = value;
  }
  let base;
  try {
    base = new URL(values.base || env.FOFA_UI_BASE || "http://127.0.0.1:8789");
  } catch {
    throw new LiveError("invalid_base", "--base 必须是 HTTP(S) origin。");
  }
  ensure(
    ["http:", "https:"].includes(base.protocol) &&
      !base.username &&
      !base["pass" + "word"] &&
      !base.search &&
      !base.hash &&
      base.pathname === "/",
    "invalid_base",
    "--base 须为不含凭据、路径、参数的 HTTP(S) origin。"
  );
  const timeout = Number(
    values["timeout-ms"] || env.FOFA_UI_TIMEOUT_MS || 420000
  );
  ensure(
    Number.isSafeInteger(timeout) && timeout >= 10000 && timeout <= 3600000,
    "invalid_timeout",
    "--timeout-ms 须在 10000–3600000 之间。"
  );
  return {
    base: base.origin,
    data: path.resolve(
      webRoot,
      values.data || env.FOFA_UI_DATA || "../data"
    ),
    chrome: values.chrome || env.FOFA_UI_CHROME || "",
    timeout,
    resume: booleanOption(values.resume ?? env.FOFA_UI_RESUME),
    headed: booleanOption(values.headed ?? env.FOFA_UI_HEADED),
    help: booleanOption(values.help),
    selfTest: booleanOption(values["self-test"])
  };
}

function help() {
  console.log(`真实 FOFA UI 验证（系统 Chrome）
  node web/scripts/live-ui-test.mjs [--base=http://127.0.0.1:8789] [--data=../data]
  node web/scripts/live-ui-test.mjs --resume [--headed]
  node web/scripts/live-ui-test.mjs --self-test

--data 相对 web/ 解析，与当前工作目录无关；仅作为报告恢复标识，默认仓库根目录 data。
真实执行须设置 FOFA_PANEL_USERNAME 和 FOFA_PANEL_PASSWORD；不读取 admin.token。
Node 先通过面板登录取得 Cookie，只读业务接口；浏览器独立登录，退出时尝试撤销这两个会话。
报告固定写入根目录 .tmp/ui-live-report.json，导出和结果截图放在本次报告的 artifact_dir。
--resume 读取原任务和保存结果，不重发已发出的操作；失败/取消/无法确认的任务会停止。
--timeout-ms 默认 420000，为每个后台任务的最长等待时间；超时后仍可 --resume。
--chrome 指定系统 Chrome 可执行文件；省略时使用 Playwright channel=chrome。
环境变量：FOFA_UI_BASE、FOFA_UI_DATA、FOFA_UI_RESUME、FOFA_UI_HEADED、FOFA_UI_TIMEOUT_MS、FOFA_UI_CHROME。
普通运行最多搜索两次，最多消耗 103 条；复用 51 条下载时预计只消耗 50 条。
--help / --self-test 不读取凭据、不启动浏览器、不发送网络请求。`);
}

export function parseCSV(input) {
  const text = input.replace(/^\uFEFF/, "");
  const rows = [];
  let row = [],
    cell = "",
    quoted = false,
    closed = false;
  for (let index = 0; index < text.length; index++) {
    const char = text[index];
    if (quoted) {
      if (char === '"' && text[index + 1] === '"') {
        cell += '"';
        index++;
      } else if (char === '"') {
        quoted = false;
        closed = true;
      } else cell += char;
    } else if (char === '"') {
      ensure(!cell && !closed, "invalid_csv", "CSV 引号位置无效。");
      quoted = true;
    } else if (char === ",") {
      row.push(cell);
      cell = "";
      closed = false;
    } else if (char === "\r" || char === "\n") {
      if (char === "\r" && text[index + 1] === "\n") index++;
      row.push(cell);
      rows.push(row);
      row = [];
      cell = "";
      closed = false;
    } else {
      ensure(!closed, "invalid_csv", "CSV 结束引号后出现无效字符。");
      cell += char;
    }
  }
  ensure(!quoted, "invalid_csv", "CSV 存在未闭合的引号。");
  if (row.length || cell || closed) {
    row.push(cell);
    rows.push(row);
  }
  return rows;
}

function goJSON(value) {
  const sorted = item =>
    Array.isArray(item)
      ? item.map(sorted)
      : item && typeof item === "object"
        ? Object.fromEntries(
            Object.keys(item)
              .sort()
              .map(key => [key, sorted(item[key])])
          )
        : item;
  return JSON.stringify(sorted(value)).replace(
    /[<>&\u2028\u2029]/g,
    char => `\\u${char.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

function verifyExport(bytes, format, result) {
  if (format === "json") {
    let value;
    try {
      value = JSON.parse(bytes.toString("utf8"));
    } catch {
      throw new LiveError("invalid_json", "UI 下载的 JSON 无法解析。");
    }
    equal(value, result, "JSON 导出与完整后端结果不一致。");
    return;
  }
  ensure(
    bytes.subarray(0, 3).equals(Buffer.from([0xef, 0xbb, 0xbf])),
    "invalid_csv",
    "CSV 缺少 UTF-8 BOM。"
  );
  const rows = parseCSV(bytes.toString("utf8"));
  equal(rows[0], result.fields, "CSV 列名或字段顺序不一致。");
  ensure(
    rows.length - 1 === result.returned,
    "invalid_csv",
    "CSV 行数与后端结果不一致。"
  );
  const expected = result.results.map(row =>
    result.fields.map((_, index) => {
      const value = row[index];
      const text =
        value == null ? "" : typeof value === "string" ? value : goJSON(value);
      // encoding/csv.Writer.UseCRLF drops bare CR and writes LF as CRLF,
      // including newlines inside quoted cells.
      return text.replace(/\r/g, "").replace(/\n/g, "\r\n");
    })
  );
  equal(
    rows.slice(1),
    expected,
    "CSV 完整逐行、逐单元格内容与后端结果不一致。"
  );
}

function requestFor(accountId, size) {
  return {
    account_id: accountId,
    query: QUERY,
    fields: [...FIELDS],
    page: 1,
    size,
    full: false
  };
}

function validateResult(result, request) {
  for (const field of [
    "account_id",
    "query",
    "fields",
    "page",
    "size",
    "full"
  ]) {
    equal(
      result[field],
      request[field],
      `结果参数 ${field} 与本次指定查询不一致。`
    );
  }
  equal(
    result.mode,
    request.size === 50 ? "direct" : "download",
    "查询处理模式不符合 50/51 条边界。"
  );
  ensure(
    Number.isSafeInteger(result.total) && result.total >= 0,
    "invalid_result",
    "后端返回无效总数。"
  );
  ensure(
    result.returned > 0 &&
      result.returned === Math.min(request.size, result.total),
    "invalid_result",
    "当前页没有完整返回应有的查询结果。"
  );
  ensure(
    Array.isArray(result.results) &&
      result.results.length === result.returned &&
      result.results.every(
        row => Array.isArray(row) && row.length === FIELDS.length
      ),
    "invalid_result",
    "后端结果行数或列数不完整。"
  );
  ensure(
    typeof result.reused_download === "boolean",
    "invalid_result",
    "结果缺少明确的 reused_download 标记。"
  );
  if (request.size === 51)
    ensure(
      typeof result.download_id === "string" && result.download_id.length > 0,
      "invalid_result",
      "51 条查询未返回下载任务 ID。"
    );
}

function safeQuota(quota) {
  ensure(
    quota &&
      Number.isSafeInteger(quota.free_num) &&
      quota.free_num >= 0 &&
      Number.isSafeInteger(quota.available) &&
      quota.available >= 0,
    "invalid_quota",
    "额度刷新未返回有效余额。"
  );
  const numericMap = value =>
    Object.fromEntries(
      Object.entries(value || {}).filter(
        ([key, number]) =>
          /^[a-z_]+$/.test(key) &&
          (number === null || Number.isSafeInteger(number))
      )
    );
  return {
    free_num: quota.free_num,
    available: quota.available,
    usage: numericMap(quota.usage),
    limits: numericMap(quota.limits),
    remaining: numericMap(quota.remaining),
    checked_at: dateValue(quota.checked_at)
  };
}

function dateValue(value) {
  return typeof value === "string" && Number.isFinite(Date.parse(value))
    ? new Date(value).toISOString()
    : null;
}

function validId(value) {
  return typeof value === "string" && /^[A-Za-z0-9_-]{1,128}$/.test(value);
}

function stepAction(step) {
  if (step?.job_id) return "read";
  if (step && !["prepared"].includes(step.state)) return "reconcile";
  return "submit";
}

async function acquireLock() {
  await fs.mkdir(path.dirname(lockPath), { recursive: true });
  try {
    const old = JSON.parse(await fs.readFile(lockPath, "utf8"));
    let alive = true;
    try {
      process.kill(old.pid, 0);
    } catch (error) {
      if (error.code === "ESRCH") alive = false;
    }
    ensure(
      !alive,
      "already_running",
      "已有 UI 验证脚本运行；不允许并发执行可能扣费的测试。"
    );
    await fs.unlink(lockPath);
  } catch (error) {
    if (error.code !== "ENOENT") throw error;
  }
  const file = await fs.open(lockPath, "wx", 0o600);
  await file.writeFile(JSON.stringify({ pid: process.pid, started_at: now() }));
  await file.close();
  return () => fs.unlink(lockPath).catch(() => {});
}

async function readExistingReport() {
  try {
    return JSON.parse(await fs.readFile(reportPath, "utf8"));
  } catch (error) {
    if (error.code === "ENOENT") return null;
    throw new LiveError(
      "invalid_report",
      "既有报告无法读取；未覆盖该报告，也未发送操作。"
    );
  }
}

async function run(options) {
  const credentials = panelCredentialsFrom();
  const releaseLock = await acquireLock();
  let browser, context, page, report, permit, interceptionError;
  let nodeSessionCookie = "";
  let browserSessionCookie = "";
  let browserLoginUsed = false;
  let operation = "initialization";
  let writeQueue = Promise.resolve();
  const pendingRoutes = new Set();
  let interrupted = false;
  const interrupt = () => {
    interrupted = true;
  };
  process.once("SIGINT", interrupt);
  process.once("SIGTERM", interrupt);

  function save() {
    report.updated_at = now();
    const serialized = `${JSON.stringify(report, null, 2)}\n`;
    writeQueue = writeQueue.then(async () => {
      const temporary = `${reportPath}.${process.pid}.tmp`;
      const handle = await fs.open(temporary, "w", 0o600);
      try {
        await handle.writeFile(serialized, "utf8");
        await handle.sync();
      } finally {
        await handle.close();
      }
      await fs.rename(temporary, reportPath);
    });
    return writeQueue;
  }

  function checkRunning() {
    ensure(
      !interrupted,
      "interrupted",
      "运行已中断；已启动的任务保留，请使用 --resume。"
    );
    if (interceptionError) throw interceptionError;
  }

  async function loginForReads() {
    checkRunning();
    let response;
    try {
      response = await fetch(`${options.base}/api/admin/auth/login`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(credentials),
        redirect: "error",
        signal: AbortSignal.timeout(20000)
      });
    } catch {
      throw new LiveError(
        "panel_login_failed",
        "无法登录面板；检查服务和面板登录环境变量。"
      );
    }
    ensure(
      response.status === 200,
      "panel_login_failed",
      `面板登录返回 HTTP ${response.status}；未执行任何业务写入。`
    );
    nodeSessionCookie = cookieHeaderFrom(response.headers.getSetCookie());
    let session;
    try {
      session = await response.json();
    } catch {
      throw new LiveError(
        "panel_login_failed",
        "面板登录返回无效 JSON；未执行任何业务写入。"
      );
    }
    ensure(
      session?.initialized === true &&
        session.authenticated === true &&
        session.user?.username === credentials.username,
      "panel_login_failed",
      "面板未确认管理员会话；未执行任何业务写入。"
    );
  }

  async function revokeSession(cookie) {
    if (!cookie) return;
    await fetch(`${options.base}/api/admin/auth/logout`, {
      method: "POST",
      headers: { Cookie: cookie, "Content-Type": "application/json" },
      body: "{}",
      redirect: "error",
      signal: AbortSignal.timeout(10000)
    });
  }

  async function get(apiPath) {
    checkRunning();
    let response;
    try {
      response = await fetch(`${options.base}/api/admin${apiPath}`, {
        headers: { Cookie: nodeSessionCookie },
        redirect: "error",
        signal: AbortSignal.timeout(20000)
      });
    } catch {
      throw new LiveError(
        "backend_unreachable",
        "后端读取失败或超时；保存的任务会在 --resume 时继续读取。"
      );
    }
    ensure(
      response.ok,
      "backend_read_failed",
      `后端只读请求返回 HTTP ${response.status}；检查服务及任务是否仍存在。`
    );
    try {
      return await response.json();
    } catch {
      throw new LiveError("invalid_response", "后端只读接口返回无效 JSON。");
    }
  }

  async function jobsForAccount() {
    const result = [];
    for (let offset = 0; ; offset += 200) {
      const value = await get(
        `/jobs?account_id=${encodeURIComponent(report.account_id)}&limit=200&offset=${offset}`
      );
      ensure(
        Array.isArray(value.jobs) && Number.isSafeInteger(value.total),
        "invalid_jobs",
        "后端任务列表无效。"
      );
      result.push(...value.jobs);
      if (offset + value.jobs.length >= value.total) return result;
      ensure(
        value.jobs.length > 0 && offset < 100000,
        "invalid_jobs",
        "无法完整读取任务历史，停止提交。"
      );
    }
  }

  function checkJob(job, step) {
    ensure(
      job &&
        validId(job.id) &&
        job.account_id === report.account_id &&
        job.kind === step.kind,
      "job_mismatch",
      "任务 ID、类型或所属账号与保存的步骤不符。"
    );
    ensure(
      ["queued", "running", "succeeded", "failed", "cancelled"].includes(
        job.status
      ),
      "invalid_job",
      "任务状态无效。"
    );
  }

  async function captureJob(step, job, source, acceptedReused) {
    checkJob(job, step);
    if (step.job_id)
      equal(job.id, step.job_id, "同一步骤出现不同任务 ID，停止后续操作。");
    step.job_id = job.id;
    step.job_status = job.status;
    step.job_created_at = dateValue(job.created_at);
    step.state = "accepted";
    step.confirmed_via = source;
    if (typeof acceptedReused === "boolean")
      step.accepted_reused = acceptedReused;
    await save();
  }

  async function guardRoute(route) {
    const request = route.request();
    const url = new URL(request.url());
    const method = request.method();
    if (method === "GET" || method === "HEAD") {
      await route.continue();
      return;
    }
    const active = permit;
    try {
      checkRunning();
      if (url.pathname === "/api/admin/auth/login") {
        validatePanelLogin(
          url,
          method,
          request.postDataJSON(),
          options.base,
          credentials,
          browserLoginUsed
        );
        // Consume the one login permit before forwarding. It is separate from
        // the unchanged durable, single-POST permits for billable job steps.
        browserLoginUsed = true;
        const response = await route.fetch({
          maxRedirects: 0,
          maxRetries: 0,
          timeout: 25000
        });
        if (response.status() === 200) {
          browserSessionCookie = cookieHeaderFrom(
            response
              .headersArray()
              .filter(header => header.name.toLowerCase() === "set-cookie")
              .map(header => header.value)
          );
        }
        await route.fulfill({ response });
        ensure(
          response.status() === 200,
          "panel_login_failed",
          `浏览器面板登录返回 HTTP ${response.status}；未执行任何业务写入。`
        );
        return;
      }
      ensure(
        url.origin === options.base &&
          method === "POST" &&
          active &&
          !active.used &&
          url.pathname === `/api/admin${active.endpoint}` &&
          !url.search,
        "unexpected_mutation",
        "UI 发出了未授权或重复的写请求，已拦截；不会产生额外搜索。"
      );
      equal(
        request.postDataJSON(),
        active.body,
        "UI 提交参数不符合固定账号、查询、字段、页码和条数要求，已拦截。"
      );
      active.used = true;
      active.step.state = "dispatched";
      active.step.dispatched_at = now();
      active.step.post_count = (active.step.post_count || 0) + 1;
      ensure(
        active.step.post_count === 1,
        "duplicate_submission",
        "同一步骤禁止第二次 POST。"
      );
      await save();
      // Forward the UI's own request, including its existing idempotency key.
      // maxRedirects=0 prevents forwarding credentials to another origin.
      const response = await route.fetch({
        maxRedirects: 0,
        maxRetries: 0,
        timeout: 25000
      });
      let accepted;
      try {
        accepted = await response.json();
      } catch {
        /* uncertain response */
      }
      if (response.status() === 202 && accepted?.job) {
        await captureJob(
          active.step,
          accepted.job,
          "ui_response",
          accepted.reused
        );
        active.resolve(accepted.job);
      } else {
        active.step.state = "unconfirmed";
        active.step.http_status = response.status();
        const code = accepted?.error?.code;
        if (typeof code === "string" && /^[a-z_]{1,80}$/.test(code))
          active.step.error_code = code;
        await save();
        active.reject(
          new LiveError(
            "submission_unconfirmed",
            "UI 提交未返回可确认的任务 ID；请 --resume 沿任务列表核对，不会重新 POST。"
          )
        );
      }
      await route.fulfill({ response });
    } catch (error) {
      const failure =
        error instanceof LiveError
          ? error
          : new LiveError(
              "submission_interrupted",
              "提交结果尚未确认。请 --resume 读取任务，不会重复发送操作。"
            );
      interceptionError = failure;
      active?.reject(failure);
      await route.abort("failed").catch(() => {});
    }
  }

  async function goto(route) {
    checkRunning();
    await page.goto(`${options.base}/#${route}`, {
      waitUntil: "domcontentloaded"
    });
  }

  async function accountPage() {
    await goto("/accounts/index");
    await page.getByTestId("accounts-filter").fill(report.account_id);
    await page.getByTestId(`account-detail-${report.account_id}`).waitFor();
  }

  async function reconcile(step) {
    const baseline = new Set(step.baseline_job_ids || []);
    ensure(
      step.baseline_job_ids && step.dispatched_at,
      "unconfirmed_submission",
      "缺少提交前任务快照，不能确认原任务；不会重新提交。"
    );
    let candidates = [];
    for (let attempt = 0; attempt < 4; attempt++) {
      candidates = (await jobsForAccount()).filter(
        job => job.kind === step.kind && !baseline.has(job.id)
      );
      if (candidates.length) break;
      if (attempt < 3) await sleep(2000);
    }
    ensure(
      candidates.length === 1,
      "unconfirmed_submission",
      "原提交未找到唯一的新任务；请人工核对后台任务，脚本不会重新 POST。"
    );
    await captureJob(step, candidates[0], "job_list_reconciliation");
    return candidates[0];
  }

  async function waitJob(step) {
    const deadline = Date.now() + options.timeout;
    let previous = "";
    while (Date.now() < deadline) {
      checkRunning();
      const job = await get(`/jobs/${step.job_id}`);
      checkJob(job, step);
      if (job.status !== previous) {
        previous = job.status;
        step.job_status = job.status;
        step.finished_at = dateValue(job.finished_at);
        if (job.error?.code && /^[a-z_]{1,80}$/.test(job.error.code))
          step.error_code = job.error.code;
        await save();
        console.log(`${operation}: ${job.status} (${step.job_id})`);
      }
      if (terminal(job)) {
        ensure(
          job.status === "succeeded",
          "job_not_succeeded",
          `原任务已${job.status === "cancelled" ? "取消" : "失败"}；不自动重试。请查看任务详情，--resume 也只读取同一任务。`
        );
        return job;
      }
      await sleep(1500);
    }
    throw new LiveError(
      "job_timeout",
      "后台任务仍未结束；使用 --resume 继续等待同一任务。"
    );
  }

  async function taskDetail(jobId) {
    await goto(`/tasks/index?job=${encodeURIComponent(jobId)}`);
    const drawer = page.getByTestId("task-detail-drawer");
    await drawer.waitFor();
    await drawer
      .locator(`[data-job-id="${jobId}"][data-job-status="succeeded"]`)
      .waitFor();
  }

  async function jobStep(name, kind, body, prepareUI, beforeNew) {
    operation = name;
    let step = report.steps[name];
    const action = stepAction(step);
    if (action === "reconcile") await reconcile(step);
    if (action === "submit") {
      const submit = await prepareUI();
      checkRunning();
      const history = await jobsForAccount();
      ensure(
        history.every(terminal),
        "account_busy",
        "账号仍有后台任务执行。停止新操作，等待任务结束后使用 --resume。"
      );
      if (beforeNew) await beforeNew();
      const endpoint =
        kind === "search"
          ? "/search"
          : `/accounts/${report.account_id}/${kind}`;
      step = report.steps[name] = {
        kind,
        endpoint,
        state: "prepared",
        prepared_at: now(),
        baseline_job_ids: history.map(job => job.id),
        ...(kind === "search" ? { request: body } : {})
      };
      await save();
      let resolve, reject;
      const accepted = new Promise((yes, no) => {
        resolve = yes;
        reject = no;
      });
      accepted.catch(() => {});
      permit = { step, endpoint, body, used: false, resolve, reject };
      const timer = setTimeout(
        () =>
          reject(
            new LiveError(
              "submission_timeout",
              "UI 未及时确认提交；使用 --resume 核对任务，不会重复发送已发出的操作。"
            )
          ),
        35000
      );
      try {
        await submit();
        await accepted;
      } finally {
        clearTimeout(timer);
        permit = undefined;
      }
    }
    ensure(
      step && validId(step.job_id),
      "missing_job_id",
      "步骤没有已确认的任务 ID，停止操作。"
    );
    if (action !== "submit") {
      await goto(
        kind === "search"
          ? `/search/index?job=${step.job_id}`
          : `/tasks/index?job=${step.job_id}`
      );
    }
    const job = await waitJob(step);
    await page
      .locator(`[data-job-id="${step.job_id}"][data-job-status="succeeded"]`)
      .first()
      .waitFor();
    step.ui_terminal_verified = true;
    await save();
    return job;
  }

  async function quotaStep(name) {
    const job = await jobStep(name, "quota", {}, async () => {
      await accountPage();
      return () =>
        page.getByTestId(`account-quota-${report.account_id}`).click();
    });
    // The quota belongs to THIS saved job, not today's account snapshot. This
    // preserves the original baseline across resumes after paid searches.
    const value = safeQuota(job.result?.quota);
    if (report[name])
      equal(
        value,
        report[name],
        "原额度任务的保存结果发生变化，停止继续测量。"
      );
    report[name] = value;
    report.steps[name].quota = value;
    await save();
    return value;
  }

  async function prepareSearch(size) {
    await goto("/search/index");
    await page.getByTestId("search-query").fill(QUERY);
    const listed = (await get("/accounts")).accounts;
    const index = listed.findIndex(account => account.id === report.account_id);
    ensure(index >= 0, "account_missing", "保存的账号已不存在，停止测试。");
    const select = page.getByTestId("search-account");
    await select.click();
    const combo = select.getByRole("combobox");
    if (await combo.count()) await combo.fill("");
    const choices = page.locator('[role="listbox"]:visible [role="option"]');
    await choices.nth(index).waitFor();
    ensure(
      (await choices.count()) === listed.length,
      "account_options_mismatch",
      "账号下拉列表尚未完整加载，停止提交。"
    );
    await choices.nth(index).click();

    // Reset the multiselect using its rendered tag close buttons; no store or
    // Vue instance is modified. Submission guard verifies exact field order.
    const fields = page.getByTestId("search-fields");
    while (await fields.locator(".el-tag__close").count()) {
      await fields.locator(".el-tag__close").first().click();
    }
    await fields.click();
    const fieldInput = fields.getByRole("combobox");
    for (const field of FIELDS) {
      if (await fieldInput.count()) await fieldInput.fill(field);
      await page
        .locator('[role="listbox"]:visible')
        .getByRole("option", { name: field, exact: true })
        .click();
    }
    await page.keyboard.press("Escape");
    await page
      .getByTestId("search-size")
      .getByRole("spinbutton")
      .fill(String(size));
    await page.getByTestId("search-page").getByRole("spinbutton").fill("1");
    await page.getByTestId("search-page").getByRole("spinbutton").press("Tab");
    const full = page.getByTestId("search-full");
    const switchRole =
      (await full.getAttribute("role")) === "switch"
        ? full
        : full.getByRole("switch");
    if ((await switchRole.getAttribute("aria-checked")) === "true")
      await switchRole.click();
    return () => page.getByTestId("start-search").click();
  }

  async function verifyResultUI(result, jobId) {
    await page
      .locator(`[data-job-id="${jobId}"][data-job-status="succeeded"]`)
      .first()
      .waitFor();
    const count = page.getByTestId("result-count");
    await count.waitFor();
    const text = (await count.innerText()).replace(/[,\s\u00a0]/g, "");
    equal(
      text,
      `总计${result.total}条·本页${result.returned}条`,
      "UI 结果总数或当前页条数与后端不同。"
    );
    await page.getByTestId("result-table").waitFor();
    if (result.reused_download)
      await page
        .locator(".result-panel")
        .getByText("已复用下载", { exact: true })
        .waitFor();
  }

  async function verifyDownloads(name, result, jobId, suffix = "") {
    for (const format of ["csv", "json"]) {
      checkRunning();
      const responsePromise = page.waitForResponse(response => {
        const url = new URL(response.url());
        return (
          response.request().method() === "GET" &&
          url.origin === options.base &&
          url.pathname === `/api/admin/jobs/${jobId}/export` &&
          url.searchParams.get("format") === format
        );
      });
      const downloadPromise = page.waitForEvent("download", { timeout: 70000 });
      // Attach rejections immediately, even if clicking fails.
      responsePromise.catch(() => {});
      downloadPromise.catch(() => {});
      await page.getByTestId(`export-${format}`).click();
      const [response, download] = await Promise.all([
        responsePromise,
        downloadPromise
      ]);
      ensure(response.ok(), "export_failed", "UI 导出接口未成功返回。");
      ensure(
        !(await download.failure()),
        "export_failed",
        "浏览器下载未成功完成。"
      );
      const filename = `${name}${suffix}.${format}`;
      const output = path.join(root, report.artifact_dir, filename);
      await download.saveAs(output);
      const bytes = await fs.readFile(output);
      verifyExport(bytes, format, result);
      report.steps[name].exports ||= {};
      report.steps[name].exports[`${format}${suffix}`] = {
        file: path.relative(root, output).replaceAll("\\", "/"),
        bytes: bytes.length,
        sha256: hash(bytes),
        rows: result.returned,
        verified_at: now()
      };
      await save();
    }
  }

  async function verifySearch(name, size) {
    const request = requestFor(report.account_id, size);
    const job = await jobStep(
      name,
      "search",
      request,
      () => prepareSearch(size),
      async () => {
        ensure(
          report.quota_before,
          "missing_baseline",
          "缺少刷新后的初始额度，禁止发起搜索。"
        );
        const remainingMaximum = size === 50 ? 103 : 53;
        const account = await get(`/accounts/${report.account_id}`);
        const current = safeQuota(account.quota);
        ensure(
          current.available >= remainingMaximum,
          "insufficient_quota",
          "当前可用额度不足以覆盖剩余步骤的最坏情况，未发送新查询。"
        );
        const spent = report.quota_before.free_num - current.free_num;
        ensure(
          spent >= 0 && spent + remainingMaximum <= 103,
          "budget_changed",
          "额度变化超出本次预算；可能有其他任务消耗，停止新查询。"
        );
        ensure(
          Object.values(report.steps).filter(
            step => step.kind === "search" && step.post_count
          ).length < 2,
          "search_limit",
          "本次最多允许两次指定搜索。"
        );
      }
    );
    const result = await get(`/jobs/${job.id}/result`);
    validateResult(result, request);
    const step = report.steps[name];
    const fingerprint = hash(JSON.stringify(result));
    if (step.result_sha256)
      equal(
        step.result_sha256,
        fingerprint,
        "已保存结果在恢复过程中发生变化。"
      );
    Object.assign(step, {
      result_sha256: fingerprint,
      total: result.total,
      returned: result.returned,
      mode: result.mode,
      reused_download: result.reused_download,
      download_id: result.download_id || null
    });
    if (result.quota) step.result_quota = safeQuota(result.quota);
    await save();
    await verifyResultUI(result, job.id);
    await verifyDownloads(name, result, job.id);

    // Remove only the URL job selector. A true reload must recover the saved
    // selection from the UI's own browser storage, without resubmitting it.
    await page.evaluate(() =>
      window.history.replaceState(
        null,
        "",
        `${window.location.pathname}${window.location.search}#/search/index`
      )
    );
    await page.reload({ waitUntil: "domcontentloaded" });
    await verifyResultUI(result, job.id);
    step.reload_restored = true;
    await save();
    await taskDetail(job.id);
    await page.getByTestId("task-detail-result").click();
    await verifyResultUI(result, job.id);
    step.task_detail_verified = true;
    // Re-read through the restored UI and compare the entire saved result,
    // including every cell, rather than relying on matching row counts.
    const response = page.waitForResponse(
      item => new URL(item.url()).pathname === `/api/admin/jobs/${job.id}/result`
    );
    response.catch(() => {});
    await page
      .locator(".result-panel")
      .getByRole("button", { name: "重读结果", exact: true })
      .click();
    const reread = await response;
    ensure(reread.ok(), "restore_failed", "恢复后无法读取保存结果。");
    equal(await reread.json(), result, "恢复后的完整后端结果与首次结果不同。");
    await verifyResultUI(result, job.id);
    const screenshot = path.join(
      root,
      report.artifact_dir,
      `${name}-result.png`
    );
    await page
      .locator(".result-panel")
      .screenshot({ path: screenshot, animations: "disabled" });
    step.screenshot = path.relative(root, screenshot).replaceAll("\\", "/");
    step.verified = true;
    await save();
    return result;
  }

  try {
    const existing = await readExistingReport();
    ensure(
      options.resume ? Boolean(existing) : !existing,
      "resume_required",
      options.resume
        ? "没有可恢复的 UI 报告。"
        : "已有 UI 报告，拒绝覆盖或重复扣费；请使用 --resume。"
    );
    if (existing) {
      ensure(
        existing.version === VERSION &&
          existing.base === options.base &&
          existing.data_directory === options.data &&
          existing.query === QUERY &&
          isDeepStrictEqual(existing.fields, FIELDS) &&
          (validId(existing.account_id) ||
            (!existing.account_id &&
              Object.keys(existing.steps || {}).length === 0)),
        "resume_mismatch",
        "报告版本、后端、数据目录或查询不一致，未执行新操作。"
      );
      ensure(
        typeof existing.run_id === "string" &&
          /^[a-f0-9-]{36}$/.test(existing.run_id),
        "invalid_report",
        "报告运行 ID 无效。"
      );
      ensure(
        existing.artifact_dir === `.tmp/ui-live-${existing.run_id}`,
        "invalid_report",
        "报告产物目录不符合预期。"
      );
      report = existing;
      report.resumed_at = now();
      report.resume_count = (report.resume_count || 0) + 1;
      delete report.error;
    } else {
      const runId = randomUUID();
      report = {
        version: VERSION,
        run_id: runId,
        started_at: now(),
        base: options.base,
        data_directory: options.data,
        artifact_dir: `.tmp/ui-live-${runId}`,
        query: QUERY,
        fields: [...FIELDS],
        max_new_rows: 103,
        steps: {},
        passed: false
      };
    }
    await save();
    await fs.mkdir(path.join(root, report.artifact_dir), { recursive: true });
    operation = "panel_login_read_session";
    await loginForReads();
    const availableAccounts = (await get("/accounts")).accounts;
    ensure(
      Array.isArray(availableAccounts),
      "invalid_accounts",
      "后端账号列表无效。"
    );
    const account = report.account_id
      ? availableAccounts.find(item => item.id === report.account_id)
      : availableAccounts.find(
          item =>
            item.enabled &&
            item.logged_in &&
            item.access_token &&
            item.refresh_token
        );
    ensure(
      account?.enabled && validId(account.id),
      "no_account",
      "没有可用的已启用、已保存登录态账号，或原账号已移除/停用。"
    );
    report.account_id = account.id;
    await save();
    if (stepAction(report.steps.login) === "submit") {
      const settings = await get("/settings");
      ensure(
        settings.yescaptcha_configured,
        "captcha_not_configured",
        "真实登录需要后端已配置 YesCaptcha；脚本不会修改服务设置。"
      );
    }
    const downloads =
      (await get(`/accounts/${account.id}/downloads`)).downloads || [];
    const signature = hash(JSON.stringify([QUERY, FIELDS, false]));
    report.download_reuse_preflight = {
      checked_at: now(),
      eligible_records: downloads.filter(
        item =>
          item.signature === signature &&
          item.state !== "failed" &&
          Date.parse(item.expires_at) > Date.now() &&
          item.limit >= Math.min(51, item.total)
      ).length
    };
    await save();

    const { chromium } = await import("@playwright/test");
    browser = await chromium.launch({
      headless: !options.headed,
      ...(options.chrome
        ? { executablePath: path.resolve(options.chrome) }
        : { channel: "chrome" })
    });
    context = await browser.newContext({
      acceptDownloads: true,
      viewport: { width: 1540, height: 1080 },
      locale: "zh-CN",
      serviceWorkers: "block"
    });
    context.setDefaultTimeout(30000);
    context.setDefaultNavigationTimeout(45000);
    await context.route("**/api/admin/**", route => {
      const task = guardRoute(route);
      pendingRoutes.add(task);
      return task.finally(() => pendingRoutes.delete(task));
    });
    page = await context.newPage();
    let runtimeErrors = 0;
    page.on("pageerror", () => {
      runtimeErrors++;
    });
    operation = "panel_login_browser";
    await goto("/login?redirect=%2Faccounts%2Findex");
    await page.getByTestId("login-username").fill(credentials.username);
    await page.getByTestId("login-password").fill(credentials.password);
    await page.getByTestId("login-submit").click();
    await page.getByTestId("accounts-filter").waitFor();
    report.connection_ui_verified = true;
    await save();

    await jobStep("login", "login", {}, async () => {
      await accountPage();
      await page.getByTestId(`account-login-${report.account_id}`).click();
      await page.getByTestId("account-login-token").fill("");
      return () => page.getByTestId("account-login-submit").click();
    });
    await quotaStep("quota_before");
    const direct = await verifySearch("direct_50", 50);
    const downloaded = await verifySearch("download_51", 51);
    await quotaStep("quota_after");
    operation = "quota_verification";
    const difference =
      report.quota_before.free_num - report.quota_after.free_num;
    const maximum = downloaded.reused_download ? 50 : 103;
    report.quota_difference = {
      free_num: difference,
      available: report.quota_before.available - report.quota_after.available,
      expected_maximum: maximum,
      reused_download: downloaded.reused_download,
      full_50_row_direct_result: direct.returned === 50
    };
    report.consumed_rows = difference;
    report.download_reused = downloaded.reused_download;
    report.browser_runtime_errors = runtimeErrors;
    await save();
    ensure(
      difference >= 0 && difference <= maximum,
      "budget_exceeded",
      "真实额度差值超出本次预算；报告已保留前后额度，请检查是否有外部并发消耗。"
    );
    if (downloaded.reused_download && direct.returned === 50)
      equal(
        difference,
        50,
        "51 条已复用，但总消耗不是预期的 50 条；请核对额度统计。"
      );
    ensure(
      runtimeErrors === 0,
      "browser_runtime_error",
      "浏览器出现运行时错误；已记录次数，未记录可能含凭据的错误正文。"
    );
    checkRunning();
    report.passed = true;
    report.finished_at = now();
    await save();
    console.log(
      JSON.stringify({
        passed: true,
        report: reportPath,
        consumed_rows: difference,
        reused_download: downloaded.reused_download,
        direct_rows: direct.returned,
        download_rows: downloaded.returned
      })
    );
  } catch (error) {
    const failure = publicError(error);
    if (report) {
      report.passed = false;
      report.error = { ...failure, operation, at: now() };
      try {
        await save();
      } catch {
        /* do not overwrite the last durable report */
      }
    }
    console.error(
      JSON.stringify({
        passed: false,
        operation,
        ...failure,
        report: reportPath
      })
    );
    process.exitCode = 1;
  } finally {
    permit = undefined;
    await Promise.allSettled([...pendingRoutes]);
    await context?.close().catch(() => {});
    await browser?.close().catch(() => {});
    await Promise.allSettled(
      [
        ...new Set([nodeSessionCookie, browserSessionCookie].filter(Boolean))
      ].map(cookie => revokeSession(cookie))
    );
    nodeSessionCookie = "";
    browserSessionCookie = "";
    await writeQueue.catch(() => {});
    await releaseLock();
    process.removeListener("SIGINT", interrupt);
    process.removeListener("SIGTERM", interrupt);
  }
}

function selfTest() {
  const defaults = optionsFrom([], {});
  equal(defaults.base, "http://127.0.0.1:8789", "默认后端错误。");
  equal(defaults.data, path.join(root, "data"), "默认数据目录错误。");
  equal(
    optionsFrom(["--resume", "--data", "../data"], {}).resume,
    true,
    "resume 参数解析错误。"
  );
  const credentials = panelCredentialsFrom({
    FOFA_PANEL_USERNAME: " mock-admin ",
    FOFA_PANEL_PASSWORD: " offline-session-secret "
  });
  equal(
    credentials,
    {
      username: "mock-admin",
      password: " offline-session-secret "
    },
    "用户名须规范化，密码须保持原样且仅保存在内存。"
  );
  for (const env of [
    {},
    { FOFA_PANEL_USERNAME: "admin" },
    { FOFA_PANEL_PASSWORD: "offline-secret" }
  ]) {
    let rejected = false;
    try {
      panelCredentialsFrom(env);
    } catch (error) {
      rejected =
        error instanceof LiveError &&
        error.code === "panel_credentials_required";
    }
    ensure(rejected, "self_test", "缺少任一面板登录环境变量时必须停止。");
  }
  equal(
    cookieHeaderFrom([
      "panel-session=opaque-node-cookie; Path=/; HttpOnly; SameSite=Strict; Expires=Wed, 09 Jun 2032 10:18:14 GMT",
      "other-session=second-opaque-cookie; Path=/; HttpOnly"
    ]),
    "panel-session=opaque-node-cookie; other-session=second-opaque-cookie",
    "只读请求 Cookie 不应包含 Set-Cookie 属性。"
  );
  for (const values of [[], ["broken-cookie"], ["session=unsafe\r\nheader"]]) {
    let rejected = false;
    try {
      cookieHeaderFrom(values);
    } catch (error) {
      rejected =
        error instanceof LiveError &&
        error.code === "panel_session_cookie_missing";
    }
    ensure(rejected, "self_test", "缺失或无效的会话 Cookie 必须停止执行。");
  }
  const loginURL = new URL(`${defaults.base}/api/admin/auth/login`);
  validatePanelLogin(
    loginURL,
    "POST",
    credentials,
    defaults.base,
    credentials,
    false
  );
  for (const [url, method, body, used] of [
    [loginURL, "POST", credentials, true],
    [loginURL, "PATCH", credentials, false],
    [
      new URL("http://external.example.test/api/admin/auth/login"),
      "POST",
      credentials,
      false
    ],
    [
      new URL(`${defaults.base}/api/admin/auth/login?extra=1`),
      "POST",
      credentials,
      false
    ],
    [new URL(`${defaults.base}/api/admin/auth/setup`), "POST", credentials, false],
    [
      new URL("http://user@127.0.0.1:8789/api/admin/auth/login"),
      "POST",
      credentials,
      false
    ],
    [loginURL, "POST", { ...credentials, extra: true }, false],
    [loginURL, "POST", { ...credentials, password: "incorrect" }, false]
  ]) {
    let rejected = false;
    try {
      validatePanelLogin(url, method, body, defaults.base, credentials, used);
    } catch (error) {
      rejected = error instanceof LiveError;
      ensure(
        !JSON.stringify(publicError(error)).includes(credentials.password),
        "self_test",
        "拒绝登录请求时不得回显密码。"
      );
    }
    ensure(rejected, "self_test", "必须拦截重复、跨源或参数不匹配的面板登录。");
  }
  for (const base of [
    "https://user@example.com",
    "https://:demo@example.com",
    "https://user:demo@example.com"
  ]) {
    for (const [argv, env] of [
      [[`--base=${base}`], {}],
      [[], { FOFA_UI_BASE: base }]
    ]) {
      let rejected = false;
      try {
        optionsFrom(argv, env);
      } catch (error) {
        rejected = error instanceof LiveError && error.code === "invalid_base";
        ensure(
          !JSON.stringify(publicError(error)).includes(base),
          "self_test",
          "拒绝含凭据 URL 时不应回显原始地址。"
        );
      }
      ensure(rejected, "self_test", "必须拒绝包含用户名或密码的后端地址。");
    }
  }
  const csv =
    '\uFEFFhost,ip,port,title\r\n"https://example.com/?a=1,b=2",127.0.0.1,443,"第一行\r\n第二行 ""引号"""\r\n';
  const result = {
    fields: [...FIELDS],
    returned: 1,
    results: [
      [
        "https://example.com/?a=1,b=2",
        "127.0.0.1",
        "443",
        '第一行\n第二行 "引号"'
      ]
    ]
  };
  verifyExport(Buffer.from(csv), "csv", result);
  verifyExport(Buffer.from(JSON.stringify(result)), "json", result);
  equal(
    parseCSV('a,b\r\n"",\r\n'),
    [
      ["a", "b"],
      ["", ""]
    ],
    "CSV 空字段解析错误。"
  );
  for (const status of [
    "queued",
    "running",
    "succeeded",
    "failed",
    "cancelled"
  ]) {
    equal(
      stepAction({ job_id: "original", job_status: status }),
      "read",
      "已有任务不应重新提交。"
    );
  }
  equal(
    stepAction({ state: "dispatched" }),
    "reconcile",
    "已发出的操作必须先核对原任务。"
  );
  equal(
    stepAction({ state: "unconfirmed" }),
    "reconcile",
    "未确认操作不得重新 POST。"
  );
  equal(
    stepAction({ state: "prepared" }),
    "submit",
    "未转发的操作应可首次提交。"
  );
  const secret = "do-not-persist-this-secret";
  ensure(
    !JSON.stringify(publicError(new Error(secret))).includes(secret),
    "self_test",
    "原始异常不应写入报告。"
  );
  const quota = safeQuota({
    free_num: 2895,
    available: 2895,
    usage: {},
    limits: {},
    remaining: {},
    checked_at: now(),
    access_token: secret
  });
  ensure(
    !JSON.stringify(quota).includes(secret),
    "self_test",
    "额度快照不应包含额外秘密字段。"
  );
  console.log(
    "Offline self-test passed: options, session credentials/cookies, one exact same-origin login permit, user-info URL rejection (including empty username), CSV/JSON full comparison, resume decisions, and secret-free error/quota output. No files, browser or network used."
  );
}

try {
  const options = optionsFrom();
  if (options.help) help();
  else if (options.selfTest) selfTest();
  else await run(options);
} catch (error) {
  console.error(JSON.stringify(publicError(error)));
  process.exitCode = 1;
}
