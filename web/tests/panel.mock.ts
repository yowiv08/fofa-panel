import { expect, type Page, type Route } from "@playwright/test";
import type {
  Account,
  APIToken,
  APITokenCreate,
  APITokenPatch,
  CredentialsChange,
  Job,
  JobAccepted,
  PanelCredentials,
  PanelSession,
  SearchRequest,
  SearchResult,
  Settings
} from "../src/api/panel";

export const MOCK_USERNAME = "admin";
export const MOCK_PASSWORD = "mock-panel-password-2026!";
export const MOCK_TIME = "2026-12-06T08:00:00.000Z";
export const TEXT_PAYLOAD =
  '<script>window.__fofaTestXss = true</script><img src="x" onerror="window.__fofaTestXss = true">';

export interface ApiCall {
  method: string;
  path: string;
  query: Record<string, string>;
  body: unknown;
  idempotencyKey: string;
}

interface Fault {
  method: string;
  path: string;
  status: number;
  code: string;
  message: string;
}

interface DeferredResponse {
  method: string;
  path: string;
  released: Promise<void>;
  received: () => void;
}

export function makeJob(overrides: Partial<Job> = {}): Job {
  return {
    id: "job-fixture",
    kind: "search",
    account_id: "account-alpha",
    status: "succeeded",
    stage: "done",
    message: "模拟任务已完成",
    created_at: MOCK_TIME,
    updated_at: MOCK_TIME,
    finished_at: MOCK_TIME,
    error: null,
    result: null,
    ...overrides
  };
}

export function makeRequest(
  overrides: Partial<SearchRequest> = {}
): SearchRequest {
  return {
    account_id: "account-alpha",
    query: 'domain="fixture.example.test"',
    fields: ["host", "ip", "port", "title"],
    page: 1,
    size: 50,
    full: false,
    ...overrides
  };
}

export function makeResult(
  request = makeRequest(),
  overrides: Partial<SearchResult> = {}
): SearchResult {
  return {
    ...request,
    fields: request.fields || ["host"],
    total: 0,
    returned: 0,
    mode: request.size > 50 ? "download" : "direct",
    results: [],
    reused_download: false,
    created_at: MOCK_TIME,
    warnings: [],
    ...overrides
  };
}

export function makeAccounts(): Account[] {
  return [
    {
      id: "account-alpha",
      name: "模拟账号 A",
      email: "alpha@example.test",
      password: "mock-credential-only",
      password_configured: true,
      enabled: true,
      logged_in: true,
      access_token: "mock-fofa-access-token-never-valid",
      refresh_token: "mock-fofa-refresh-token-never-valid",
      login_at: MOCK_TIME,
      created_at: MOCK_TIME,
      updated_at: MOCK_TIME,
      quota: {
        free_num: 23456,
        available: 12345,
        usage: { web_query: 8 },
        limits: { web_query: 100 },
        remaining: { web_query: 92 },
        fields: [
          { field: "host", have_perm: true },
          { field: "ip", have_perm: true },
          { field: "port", have_perm: true },
          { field: "title", have_perm: true },
          { field: "tls.version", have_perm: true },
          { field: "cert.subject.org", have_perm: true }
        ],
        checked_at: MOCK_TIME
      }
    },
    {
      id: "account-beta",
      name: "模拟账号 B",
      email: "beta@example.test",
      password: "mock-credential-only",
      password_configured: true,
      enabled: true,
      logged_in: false,
      access_token: "",
      refresh_token: "",
      quota: null,
      created_at: MOCK_TIME,
      updated_at: MOCK_TIME
    }
  ];
}

/** A closed mock: unknown API calls fail locally and can never hit the proxy. */
export class PanelMock {
  readonly calls: ApiCall[] = [];
  readonly unexpected: string[] = [];
  readonly externalRequests: string[] = [];
  readonly authorizationRequests: string[] = [];
  readonly sensitiveValues = new Set([MOCK_PASSWORD]);
  readonly jobs = new Map<string, Job>();
  readonly results = new Map<string, SearchResult>();
  readonly tokens = new Map<string, APIToken>();
  readonly accounts = makeAccounts();
  readonly settings: Settings = {
    max_concurrent_tasks: 5,
    captcha_provider: "yescaptcha",
    captcha_configured: true,
    captcha_api: {
      url: "",
      method: "POST",
      response_field: "",
      headers: {},
      body: "",
      timeout_seconds: 60
    },
    yescaptcha_key: "mock-captcha-key-only",
    yescaptcha_configured: true,
    yescaptcha_endpoint: "international",
    proxy_url: "",
    download_origins: ["https://downloads.example.test"],
    query_threshold: 50,
    max_page_size: 10000
  };
  initialized = true;
  authenticated = false;
  username = MOCK_USERNAME;
  password = MOCK_PASSWORD;
  searchStatus: Job["status"] = "queued";
  searchError: Job["error"] = {
    code: "download_pending",
    message: "模拟下载仍在生成，请按原参数重试",
    http_status: 504,
    retryable: true
  };
  loseNextSearchResponse = false;
  private readonly faults: Fault[] = [];
  private readonly deferredResponses: DeferredResponse[] = [];
  private readonly accepted = new Map<string, string>();
  private nextSearchId = 0;
  private nextTokenId = 0;

  constructor(
    private readonly page: Page,
    private readonly uiURL: string
  ) {}

  async install() {
    const uiOrigin = new URL(this.uiURL).origin;
    // Register before navigation. Service workers are blocked by the config.
    // All management calls, including unknown routes and mutations, terminate
    // here. Only same-origin UI resources are allowed through to Vite.
    await this.page.route("**/*", async route => {
      const request = route.request();
      const url = new URL(request.url());
      if (request.headers().authorization) {
        this.authorizationRequests.push(
          `${request.method()} ${url.origin}${url.pathname}`
        );
      }
      if (url.origin !== uiOrigin) {
        this.externalRequests.push(
          `${request.method()} ${url.origin}${url.pathname}`
        );
        return route.abort("blockedbyclient");
      }
      if (url.pathname.startsWith("/api/")) {
        if (url.pathname.startsWith("/api/admin/")) {
          return this.handleApi(route, url);
        }
        this.unexpected.push(`${request.method()} ${url.pathname}`);
        return this.error(route, 501, "mock_route_missing", "未声明的模拟接口");
      }
      if (
        request.method() !== "GET" ||
        (["xhr", "fetch"].includes(request.resourceType()) &&
          !url.pathname.endsWith("/platform-config.json"))
      ) {
        this.unexpected.push(`${request.method()} ${url.pathname}`);
        return this.error(route, 501, "mock_route_missing", "非静态请求已拦截");
      }
      return route.continue();
    });
  }

  failNext(
    method: string,
    path: string,
    status: number,
    code: string,
    message: string
  ) {
    this.faults.push({ method, path, status, code, message });
  }

  addJob(job: Job, result?: SearchResult) {
    this.jobs.set(job.id, structuredClone(job));
    if (result) this.results.set(job.id, structuredClone(result));
    return job;
  }

  updateJob(id: string, changes: Partial<Job>) {
    const job = this.jobs.get(id);
    if (!job) throw new Error(`Mock job does not exist: ${id}`);
    this.jobs.set(id, {
      ...job,
      ...changes,
      updated_at: new Date(Date.parse(job.updated_at) + 1000).toISOString()
    });
  }

  matching(method: string, path: string) {
    return this.calls.filter(
      call => call.method === method && call.path === path
    );
  }

  get searches() {
    return this.matching("POST", "/search");
  }

  get mutations() {
    return this.calls.filter(call => call.method !== "GET");
  }

  get businessMutations() {
    return this.mutations.filter(call => !call.path.startsWith("/auth/"));
  }

  expireSession() {
    this.authenticated = false;
  }

  deferNextResponse(method: string, path: string) {
    let received = false;
    let release!: () => void;
    const released = new Promise<void>(resolve => {
      release = resolve;
    });
    this.deferredResponses.push({
      method,
      path,
      released,
      received: () => {
        received = true;
      }
    });
    return {
      get received() {
        return received;
      },
      release
    };
  }

  private session(): PanelSession {
    return {
      initialized: this.initialized,
      authenticated: this.authenticated,
      user: this.authenticated ? { username: this.username } : null,
      ...(this.authenticated ? { expires_at: "2099-01-01T00:00:00.000Z" } : {})
    };
  }

  private async json(route: Route, body: unknown, status = 200) {
    // Capture the response after the mock server has processed the request.
    // A deferred response must keep this snapshot even if a later request
    // changes the session before the browser receives it.
    const response = {
      status,
      contentType: "application/json; charset=utf-8",
      body: JSON.stringify(body)
    };
    const request = route.request();
    const path = new URL(request.url()).pathname.slice("/api/admin".length);
    const index = this.deferredResponses.findIndex(
      item => item.method === request.method() && item.path === path
    );
    if (index !== -1) {
      const deferred = this.deferredResponses.splice(index, 1)[0];
      deferred.received();
      await deferred.released;
    }
    return route.fulfill(response);
  }

  private error(route: Route, status: number, code: string, message: string) {
    return this.json(
      route,
      {
        error: { code, message, http_status: status, retryable: status >= 500 },
        request_id: "mock-request-id"
      },
      status
    );
  }

  private async handleApi(route: Route, url: URL) {
    const request = route.request();
    const method = request.method();
    const path = url.pathname.slice("/api/admin".length);
    const call: ApiCall = {
      method,
      path,
      query: Object.fromEntries(url.searchParams),
      body: request.postData() ? request.postDataJSON() : undefined,
      idempotencyKey: request.headers()["idempotency-key"] || ""
    };
    this.calls.push(call);
    if (
      path.startsWith("/auth/") &&
      call.body &&
      typeof call.body === "object"
    ) {
      for (const field of ["password", "current_password"]) {
        const value = (call.body as Record<string, unknown>)[field];
        if (typeof value === "string" && value) this.sensitiveValues.add(value);
      }
    }
    const faultIndex = this.faults.findIndex(
      fault => fault.method === method && fault.path === path
    );
    if (faultIndex !== -1) {
      const fault = this.faults.splice(faultIndex, 1)[0];
      if (fault.code === "unauthorized") this.expireSession();
      return this.error(route, fault.status, fault.code, fault.message);
    }
    if (method === "GET" && path === "/auth/session") {
      return this.json(route, this.session());
    }
    if (method === "POST" && ["/auth/setup", "/auth/login"].includes(path)) {
      const body = (call.body ?? {}) as Partial<PanelCredentials>;
      if (path === "/auth/setup") {
        if (this.initialized)
          return this.error(
            route,
            409,
            "already_initialized",
            "模拟管理员已初始化"
          );
        if (
          !body.username?.trim() ||
          !body.password ||
          body.password.length < 8
        )
          return this.error(
            route,
            400,
            "invalid_credentials",
            "模拟用户名或密码不符合要求"
          );
        this.username = body.username;
        this.password = body.password;
        this.initialized = true;
      } else {
        if (!this.initialized)
          return this.error(
            route,
            409,
            "setup_required",
            "模拟管理员尚未初始化"
          );
        if (body.username !== this.username || body.password !== this.password)
          return this.error(
            route,
            401,
            "invalid_credentials",
            "模拟用户名或密码错误"
          );
      }
      this.authenticated = true;
      return this.json(
        route,
        this.session(),
        path === "/auth/setup" ? 201 : 200
      );
    }
    if (method === "POST" && path === "/auth/logout") {
      this.expireSession();
      return route.fulfill({ status: 204, body: "" });
    }
    if (!this.authenticated) {
      return this.error(
        route,
        401,
        "unauthorized",
        "模拟管理会话已过期，请重新登录"
      );
    }
    if (method === "PATCH" && path === "/auth/credentials") {
      const body = (call.body ?? {}) as Partial<CredentialsChange>;
      if (body.current_password !== this.password)
        return this.error(
          route,
          401,
          "invalid_credentials",
          "模拟当前密码错误"
        );
      if (
        (body.username !== undefined && !body.username.trim()) ||
        (body.password !== undefined && body.password.length < 8)
      )
        return this.error(
          route,
          400,
          "invalid_credentials",
          "模拟用户名或密码不符合要求"
        );
      if (body.username !== undefined) this.username = body.username;
      if (body.password !== undefined) this.password = body.password;
      return this.json(route, this.session());
    }
    if (method === "GET" && path === "/tokens") {
      const tokens = [...this.tokens.values()];
      return this.json(route, { tokens, total: tokens.length });
    }
    if (method === "POST" && path === "/tokens") {
      const body = (call.body ?? {}) as Partial<APITokenCreate>;
      if (!body.name?.trim())
        return this.error(
          route,
          400,
          "invalid_token_name",
          "模拟 Token 名称不能为空"
        );
      const id = `mock-token-${++this.nextTokenId}`;
      const token: APIToken = {
        id,
        name: body.name,
        token: `fofa-mock-external-token-${this.nextTokenId}-never-valid`,
        enabled: true,
        created_at: MOCK_TIME,
        updated_at: MOCK_TIME,
        last_used_at: null,
        expires_at: body.expires_at || null,
        request_limit: body.request_limit || 0,
        data_limit: body.data_limit || 0,
        used_requests: 0,
        used_data: 0,
        reserved_data: 0,
        pending_requests: 0,
        remaining_requests: body.request_limit || null,
        remaining_data: body.data_limit || null,
        status: "active"
      };
      this.tokens.set(id, token);
      this.sensitiveValues.add(token.token);
      return this.json(route, token, 201);
    }
    const tokenMatch = path.match(/^\/tokens\/([^/]+)$/);
    if (tokenMatch) {
      const id = decodeURIComponent(tokenMatch[1]);
      const token = this.tokens.get(id);
      if (!token)
        return this.error(route, 404, "token_not_found", "模拟 Token 不存在");
      if (method === "PATCH") {
        const body = (call.body ?? {}) as APITokenPatch;
        if (body.name !== undefined && !body.name.trim())
          return this.error(
            route,
            400,
            "invalid_token_name",
            "模拟 Token 名称不能为空"
          );
        const updated: APIToken = {
          ...token,
          ...(body.name !== undefined ? { name: body.name } : {}),
          ...(typeof body.enabled === "boolean"
            ? { enabled: body.enabled }
            : {}),
          ...(body.expires_at !== undefined
            ? { expires_at: body.expires_at || null }
            : {}),
          ...(body.request_limit !== undefined
            ? { request_limit: body.request_limit }
            : {}),
          ...(body.data_limit !== undefined
            ? { data_limit: body.data_limit }
            : {}),
          updated_at: new Date(
            Date.parse(token.updated_at) + 1000
          ).toISOString()
        };
        updated.remaining_requests = updated.request_limit
          ? Math.max(0, updated.request_limit - updated.used_requests)
          : null;
        updated.remaining_data = updated.data_limit
          ? Math.max(
              0,
              updated.data_limit - updated.used_data - updated.reserved_data
            )
          : null;
        updated.status = !updated.enabled
          ? "disabled"
          : updated.expires_at && Date.parse(updated.expires_at) <= Date.now()
            ? "expired"
            : updated.remaining_requests === 0
              ? "request_exhausted"
              : updated.remaining_data === 0
                ? "data_exhausted"
                : "active";
        this.tokens.set(id, updated);
        return this.json(route, updated);
      }
      if (method === "DELETE") {
        this.tokens.delete(id);
        return route.fulfill({ status: 204, body: "" });
      }
    }
    const resetTokenMatch = path.match(/^\/tokens\/([^/]+)\/reset-usage$/);
    if (method === "POST" && resetTokenMatch) {
      const token = this.tokens.get(decodeURIComponent(resetTokenMatch[1]));
      if (!token)
        return this.error(route, 404, "token_not_found", "模拟 Token 不存在");
      if (token.pending_requests)
        return this.error(
          route,
          409,
          "token_busy",
          "模拟 Token 仍有未完成查询"
        );
      const updated: APIToken = {
        ...token,
        used_requests: 0,
        used_data: 0,
        remaining_requests: token.request_limit || null,
        remaining_data: token.data_limit || null
      };
      updated.status = !updated.enabled
        ? "disabled"
        : updated.expires_at && Date.parse(updated.expires_at) <= Date.now()
          ? "expired"
          : "active";
      this.tokens.set(updated.id, updated);
      return this.json(route, updated);
    }
    if (method === "GET" && path === "/settings") {
      return this.json(route, this.settings);
    }
    if (method === "GET" && path === "/pool") {
      const active = this.accounts.filter(a => a.enabled && a.logged_in);
      return this.json(route, {
        accounts: this.accounts.length,
        enabled_accounts: this.accounts.filter(a => a.enabled).length,
        logged_in_accounts: active.length,
        available_accounts: active.filter(a => (a.quota?.available ?? 0) > 0)
          .length,
        remaining_queries: active.reduce(
          (n, a) => n + (a.quota?.remaining.web_query ?? 0),
          0
        ),
        remaining_data: active.reduce(
          (n, a) => n + (a.quota?.available ?? 0),
          0
        ),
        checked_at: MOCK_TIME
      });
    }
    if (method === "GET" && path === "/accounts") {
      return this.json(route, {
        accounts: this.accounts,
        total: this.accounts.length
      });
    }
    const accountMatch = path.match(/^\/accounts\/([^/]+)(\/downloads)?$/);
    if (method === "GET" && accountMatch) {
      const account = this.accounts.find(item => item.id === accountMatch[1]);
      if (!account)
        return this.error(route, 404, "account_not_found", "账号不存在");
      return this.json(route, accountMatch[2] ? { downloads: [] } : account);
    }
    if (method === "GET" && path === "/jobs") {
      const { account_id, status } = call.query;
      const ids = call.query.ids?.split(",");
      const limit = Number(call.query.limit || 50);
      const offset = Number(call.query.offset || 0);
      const jobs = [...this.jobs.values()]
        .filter(job => !ids || ids.includes(job.id))
        .filter(job => !account_id || job.account_id === account_id)
        .filter(job => !status || job.status === status)
        .sort((a, b) => b.created_at.localeCompare(a.created_at));
      return this.json(route, {
        jobs: jobs.slice(offset, offset + limit),
        total: jobs.length,
        limit,
        offset
      });
    }
    if (method === "POST" && path === "/search") {
      if (!call.idempotencyKey) {
        this.unexpected.push("POST /search without Idempotency-Key");
        return this.error(route, 400, "idempotency_required", "缺少幂等键");
      }
      const search = call.body as SearchRequest;
      const existing = this.accepted.get(call.idempotencyKey);
      let job = existing ? this.jobs.get(existing) : undefined;
      if (!job) {
        job = makeJob({
          id: `mock-search-${++this.nextSearchId}`,
          account_id:
            search.account_id ||
            this.accounts.find(a => a.enabled && a.logged_in)?.id ||
            "",
          status: this.searchStatus,
          stage: this.searchStatus === "queued" ? "queued" : "wait_download",
          message:
            this.searchStatus === "failed" ? "模拟搜索失败" : "模拟任务已接收",
          created_at: new Date(
            Date.parse(MOCK_TIME) + this.nextSearchId * 1000
          ).toISOString(),
          error: this.searchStatus === "failed" ? this.searchError : null,
          finished_at: ["queued", "running"].includes(this.searchStatus)
            ? null
            : MOCK_TIME
        });
        this.jobs.set(job.id, job);
        this.accepted.set(call.idempotencyKey, job.id);
        if (job.status === "succeeded")
          this.results.set(
            job.id,
            makeResult({ ...search, account_id: job.account_id })
          );
      }
      if (this.loseNextSearchResponse) {
        this.loseNextSearchResponse = false;
        return route.abort("failed");
      }
      const accepted: JobAccepted = {
        job,
        reused: Boolean(existing),
        poll_after_ms: 100
      };
      return this.json(route, accepted, 202);
    }
    const jobMatch = path.match(
      /^\/jobs\/([^/]+)(?:\/(result|export|cancel))?$/
    );
    if (jobMatch) {
      const [, id, action] = jobMatch;
      const job = this.jobs.get(id);
      if (!job)
        return this.error(route, 404, "job_not_found", "模拟任务不存在");
      if (method === "GET" && !action) return this.json(route, job);
      if (method === "POST" && action === "cancel") {
        // Deliberately keep it running until the test supplies backend
        // confirmation. The UI must keep polling after cancel_requested.
        return this.json(route, { job, cancel_requested: true });
      }
      if (method === "DELETE" && !action) {
        if (["queued", "running"].includes(job.status)) {
          return this.error(route, 409, "job_running", "任务仍在运行");
        }
        this.jobs.delete(id);
        this.results.delete(id);
        return route.fulfill({ status: 204, body: "" });
      }
      if (method === "GET" && ["result", "export"].includes(action)) {
        if (job.kind !== "search" || job.status !== "succeeded") {
          return this.error(
            route,
            409,
            "result_not_ready",
            "任务没有可导出的成功结果"
          );
        }
        const result = this.results.get(id);
        if (!result)
          return this.error(route, 404, "result_not_found", "模拟结果不存在");
        if (action === "result") return this.json(route, result);
        const format = call.query.format;
        return route.fulfill({
          status: 200,
          contentType:
            format === "csv" ? "text/csv; charset=utf-8" : "application/json",
          headers: {
            "Content-Disposition": `attachment; filename="fofa_${id}.${format}"`
          },
          body:
            format === "csv"
              ? "\ufeffhost,title\r\nasset.example.test,mock\r\n"
              : JSON.stringify(result)
        });
      }
    }
    this.unexpected.push(`${method} ${path}`);
    return this.error(route, 501, "mock_route_missing", "未声明的模拟接口");
  }
}

export async function fillLogin(
  page: Page,
  credentials: PanelCredentials = {
    username: MOCK_USERNAME,
    password: MOCK_PASSWORD
  }
) {
  await page.getByTestId("login-username").fill(credentials.username);
  await page.getByTestId("login-password").fill(credentials.password);
}

export async function connect(
  page: Page,
  path = "/welcome",
  credentials: PanelCredentials = {
    username: MOCK_USERNAME,
    password: MOCK_PASSWORD
  }
) {
  await page.goto(`./#${path}`);
  await expect(page.getByTestId("login-username")).toBeVisible();
  await fillLogin(page, credentials);
  await page.getByTestId("login-submit").click();
  await expect(page.getByTestId("login-password")).toBeHidden();
}

export async function logout(page: Page) {
  await page.locator(".navbar .el-dropdown-link").click();
  await page.getByRole("menuitem", { name: "退出系统", exact: true }).click();
  await expect(page).toHaveURL(/#\/login/);
  await expect(page.getByTestId("login-password")).toHaveValue("");
}

export async function expectNoStoredCredentials(page: Page, api: PanelMock) {
  const storage = await page.evaluate(() => ({
    local: Object.fromEntries(Object.entries(localStorage)),
    session: Object.fromEntries(Object.entries(sessionStorage))
  }));
  const serialized = JSON.stringify(storage);
  for (const value of api.sensitiveValues) {
    expect
      .soft(
        serialized,
        "Browser storage must not retain passwords or API tokens"
      )
      .not.toContain(value);
  }
}

export async function fillSearch(page: Page, request = makeRequest()) {
  await expect(page.getByTestId("start-search")).toBeEnabled();
  await page.getByTestId("search-account").click();
  const accountName = request.account_id
    ? makeAccounts().find(account => account.id === request.account_id)?.name ||
      request.account_id
    : "自动账号池";
  await page.getByRole("option", { name: new RegExp(accountName) }).click();
  await page.getByTestId("search-query").fill(request.query);
  for (const [testId, value] of [
    ["search-size", request.size],
    ["search-page", request.page]
  ] as const) {
    const input = page.getByTestId(testId).locator("input");
    await input.fill(String(value));
    await input.press("Tab");
  }
  if (request.full) await page.getByTestId("search-full").click();
  // The fixtures request the four visible defaults plus these dotted fields.
  for (const field of (request.fields || []).filter(field =>
    field.includes(".")
  )) {
    await page.getByTestId("search-fields").locator("input").fill(field);
    await page.getByRole("option", { name: field, exact: true }).click();
  }
  await page.getByTestId("search-fields").locator("input").press("Escape");
}
