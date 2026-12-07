import { test as base, expect } from "@playwright/test";
import {
  connect,
  expectNoStoredCredentials,
  fillLogin,
  fillSearch,
  logout,
  makeJob,
  makeRequest,
  makeResult,
  MOCK_TIME,
  MOCK_USERNAME,
  MOCK_PASSWORD,
  PanelMock,
  TEXT_PAYLOAD
} from "./panel.mock";

const test = base.extend<{ api: PanelMock }>({
  api: async ({ page, baseURL }, use, testInfo) => {
    const api = new PanelMock(page, baseURL!);
    const pageErrors: string[] = [];
    page.on("pageerror", error => pageErrors.push(error.message));
    await api.install();
    await use(api);
    expect
      .soft(api.unexpected, "Every API call must have an explicit mock")
      .toEqual([]);
    expect
      .soft(api.externalRequests, "No request may contact an external service")
      .toEqual([]);
    expect
      .soft(
        api.authorizationRequests,
        "Browser requests must use the session without an Authorization header"
      )
      .toEqual([]);
    expect.soft(pageErrors, "No uncaught browser exception").toEqual([]);
    if (
      !page.isClosed() &&
      new URL(page.url()).origin === new URL(baseURL!).origin
    )
      await expectNoStoredCredentials(page, api);
    if (testInfo.status !== testInfo.expectedStatus) {
      await testInfo.attach("mock-api-calls", {
        body: Buffer.from(JSON.stringify(api.calls, null, 2)),
        contentType: "application/json"
      });
    }
  }
});

function seedPaginatedTasks(api: PanelMock) {
  for (let index = 0; index < 45; index++) {
    api.addJob(
      makeJob({
        id: `paged-${String(index).padStart(2, "0")}`,
        account_id: index % 2 ? "account-beta" : "account-alpha",
        status: index % 3 ? "succeeded" : "failed",
        created_at: new Date(Date.parse(MOCK_TIME) + index * 1000).toISOString()
      })
    );
  }
}

test("Automatic pool stays selected after results and a browser reload", async ({
  page,
  api
}) => {
  api.searchStatus = "succeeded";
  await connect(page);
  await expect(page.getByTestId("pool-summary")).toContainText(
    "账号池可用数据"
  );
  await page.goto("./#/search/index");
  await expect(page.getByTestId("search-account")).toContainText("自动账号池");
  await fillSearch(page, makeRequest({ account_id: "" }));
  await page.getByTestId("start-search").click();
  await expect(page.getByTestId("search-account")).toContainText("自动账号池");
  await expect.poll(() => api.matching("POST", "/search").length).toBe(1);
  await expect(page.getByTestId("result-count")).toBeVisible();
  expect(
    (api.matching("POST", "/search")[0].body as { account_id: string })
      .account_id
  ).toBe("");
  await page.reload();
  await expect(page.getByTestId("search-account")).toContainText("自动账号池");
  expect([...api.jobs.values()].at(-1)?.account_id).toBe("account-alpha");
});

test("Session gate: wrong passwords stay gated and valid credentials restore the requested page", async ({
  page,
  api
}) => {
  await page.goto("./#/tasks?status=failed");
  await expect(page).toHaveURL(/#\/login\?redirect=/);
  await expect(page.getByTestId("login-username")).toBeVisible();
  await expect(page.getByTestId("login-confirm-password")).toHaveCount(0);
  expect(api.matching("GET", "/auth/session").length).toBeGreaterThan(0);
  expect(
    api.calls.every(
      call => call.method === "GET" && call.path === "/auth/session"
    )
  ).toBe(true);
  expect(api.authenticated).toBe(false);

  await fillLogin(page, {
    username: MOCK_USERNAME,
    password: "mock-incorrect-password"
  });
  await page.getByTestId("login-submit").click();
  await expect(page.getByTestId("login-error")).toContainText(
    "模拟用户名或密码错误"
  );
  await expect(page).toHaveURL(/#\/login/);
  expect(api.matching("GET", "/jobs")).toHaveLength(0);
  expect(api.authenticated).toBe(false);

  await fillLogin(page);
  await page.getByTestId("login-submit").click();
  await expect(page.getByTestId("tasks-page")).toBeVisible();
  await expect(page).toHaveURL(/#\/tasks(?:\/index)?\?status=failed/);
  expect(api.matching("POST", "/auth/login").map(call => call.body)).toEqual([
    { username: MOCK_USERNAME, password: "mock-incorrect-password" },
    { username: MOCK_USERNAME, password: MOCK_PASSWORD }
  ]);
  expect(api.authenticated).toBe(true);
  expect(api.businessMutations).toHaveLength(0);
});

test("Management unauthorized expires the session and gates protected routes again", async ({
  page,
  api
}) => {
  await connect(page);
  await expect(page.getByTestId("overview-stat-accounts")).toContainText("2");
  api.failNext("GET", "/accounts", 401, "unauthorized", "模拟管理会话已过期");
  await page.getByTestId("overview-refresh").click();
  await expect(page).toHaveURL(/#\/login/);
  await expect(page.getByTestId("login-password")).toHaveValue("");
  await page.goto("./#/tasks");
  await expect(page).toHaveURL(/#\/login/);
  expect(api.authenticated).toBe(false);
  expect(api.businessMutations).toHaveLength(0);
});

test("First setup confirms the password, creates a session with HTTP 201 and survives refresh", async ({
  page,
  api
}) => {
  api.initialized = false;
  await page.goto("./#/tasks?status=failed");
  await expect(page.getByTestId("login-confirm-password")).toBeVisible();
  await fillLogin(page);
  await page
    .getByTestId("login-confirm-password")
    .fill("mock-mismatched-password");
  await page.getByTestId("login-submit").click();
  await expect(
    page.getByText("两次输入的密码不一致", { exact: true })
  ).toBeVisible();
  expect(api.matching("POST", "/auth/setup")).toHaveLength(0);
  await page.getByTestId("login-confirm-password").fill(MOCK_PASSWORD);
  const created = page.waitForResponse(
    response =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/admin/auth/setup"
  );
  await page.getByTestId("login-submit").click();
  expect((await created).status()).toBe(201);
  await expect(page.getByTestId("tasks-page")).toBeVisible();
  await expect(page).toHaveURL(/#\/tasks(?:\/index)?\?status=failed/);
  expect(api.matching("POST", "/auth/setup").map(call => call.body)).toEqual([
    { username: MOCK_USERNAME, password: MOCK_PASSWORD }
  ]);
  expect(api.initialized).toBe(true);
  expect(api.authenticated).toBe(true);
  await expectNoStoredCredentials(page, api);
  await page.reload();
  await expect(page.getByTestId("tasks-page")).toBeVisible();
  await expect(page.getByTestId("login-password")).toHaveCount(0);
  expect(api.matching("POST", "/auth/login")).toHaveLength(0);
  expect(api.businessMutations).toHaveLength(0);
});

test("A failed public session check offers an explicit retry before login", async ({
  page,
  api
}) => {
  api.failNext(
    "GET",
    "/auth/session",
    503,
    "network_error",
    "模拟登录状态读取失败"
  );
  await page.goto("./#/login?redirect=%2Ftasks");
  await expect(page.getByTestId("login-error")).toContainText(
    "模拟登录状态读取失败"
  );
  await expect(page.getByTestId("login-submit")).toHaveCount(0);
  expect(api.businessMutations).toHaveLength(0);
  expect(api.matching("GET", "/accounts")).toHaveLength(0);
  await page.getByTestId("login-retry").click();
  await expect(page.getByTestId("login-username")).toBeVisible();
  await fillLogin(page);
  await page.getByTestId("login-submit").click();
  await expect(page.getByTestId("tasks-page")).toBeVisible();
  expect(api.matching("POST", "/auth/login")).toHaveLength(1);
});

test("Logout ends the server session with HTTP 204 and protected navigation stays gated", async ({
  page,
  api
}) => {
  await connect(page);
  await expect(page.getByTestId("overview-page")).toBeVisible();
  const loggedOut = page.waitForResponse(
    response =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/admin/auth/logout"
  );
  await logout(page);
  expect((await loggedOut).status()).toBe(204);
  expect(api.authenticated).toBe(false);
  expect(api.matching("POST", "/auth/logout")).toHaveLength(1);
  const accountReads = api.matching("GET", "/accounts").length;
  await page.goto("./#/accounts");
  await expect(page).toHaveURL(/#\/login/);
  await expect(page.getByTestId("login-password")).toHaveValue("");
  expect(api.matching("GET", "/accounts")).toHaveLength(accountReads);
  expect(api.businessMutations).toHaveLength(0);
});

test("An expired session on refresh returns to login without replaying work or storing credentials", async ({
  page,
  api
}) => {
  await connect(page, "/tasks?status=failed");
  await expect(page.getByTestId("tasks-page")).toBeVisible();
  await expectNoStoredCredentials(page, api);
  await page.reload();
  await expect(page.getByTestId("tasks-page")).toBeVisible();
  expect(api.matching("POST", "/auth/login")).toHaveLength(1);
  const jobReads = api.matching("GET", "/jobs").length;
  api.expireSession();
  await page.reload();
  await expect(page).toHaveURL(/#\/login\?redirect=/);
  await expect(page.getByTestId("login-password")).toHaveValue("");
  expect(api.matching("GET", "/jobs")).toHaveLength(jobReads);
  expect(api.authenticated).toBe(false);
  expect(api.searches).toHaveLength(0);
  expect(api.businessMutations).toHaveLength(0);
});

test("Credential changes require the current password, update the session and invalidate old login credentials", async ({
  page,
  api
}) => {
  await connect(page, "/settings");
  await expect(page.getByTestId("settings-current-username")).toHaveText(
    MOCK_USERNAME
  );
  const updated = {
    username: "admin-updated",
    password: `${MOCK_PASSWORD}-updated`
  };
  await page.getByTestId("credentials-username").fill(updated.username);
  await page
    .getByTestId("credentials-current-password")
    .fill("mock-wrong-current-password");
  await page.getByTestId("credentials-password").fill(updated.password);
  await page.getByTestId("credentials-submit").click();
  await expect(page.getByTestId("credentials-error")).toContainText(
    "模拟当前密码错误"
  );
  await expect(page).toHaveURL(/#\/settings/);
  expect(api.username).toBe(MOCK_USERNAME);
  expect(api.password).toBe(MOCK_PASSWORD);
  expect(api.authenticated).toBe(true);

  await page.getByTestId("credentials-current-password").fill(MOCK_PASSWORD);
  await page.getByTestId("credentials-submit").click();
  await expect(page.getByTestId("settings-current-username")).toHaveText(
    updated.username
  );
  await expect(page.getByTestId("credentials-current-password")).toHaveValue(
    ""
  );
  await expect(page.getByTestId("credentials-password")).toHaveValue("");
  await expect(page.getByTestId("credentials-error")).toHaveCount(0);
  expect(
    api.matching("PATCH", "/auth/credentials").map(call => call.body)
  ).toEqual([
    { ...updated, current_password: "mock-wrong-current-password" },
    { ...updated, current_password: MOCK_PASSWORD }
  ]);
  await expectNoStoredCredentials(page, api);
  await page.reload();
  await expect(page.getByTestId("settings-current-username")).toHaveText(
    updated.username
  );
  expect(api.matching("POST", "/auth/login")).toHaveLength(1);

  await logout(page);
  await fillLogin(page);
  await page.getByTestId("login-submit").click();
  await expect(page.getByTestId("login-error")).toContainText(
    "模拟用户名或密码错误"
  );
  expect(api.authenticated).toBe(false);
  await connect(page, "/settings", updated);
  await expect(page.getByTestId("settings-current-username")).toHaveText(
    updated.username
  );
  expect(api.authenticated).toBe(true);
  expect(api.businessMutations).toHaveLength(0);
});

test("Logout waits for a delayed credentials response and leaves the browser signed out", async ({
  page,
  api
}) => {
  await connect(page, "/settings");
  const updated = {
    username: MOCK_USERNAME,
    password: `${MOCK_PASSWORD}-queued`
  };
  await page.getByTestId("credentials-username").fill(updated.username);
  await page.getByTestId("credentials-current-password").fill(MOCK_PASSWORD);
  await page.getByTestId("credentials-password").fill(updated.password);

  const order: string[] = [];
  page.on("request", request => {
    if (
      request.method() === "POST" &&
      new URL(request.url()).pathname === "/api/admin/auth/logout"
    )
      order.push("logout-request");
  });
  page.on("response", response => {
    const path = new URL(response.url()).pathname;
    if (
      response.request().method() === "PATCH" &&
      path === "/api/admin/auth/credentials"
    )
      order.push("credentials-response");
    if (
      response.request().method() === "POST" &&
      path === "/api/admin/auth/logout"
    )
      order.push("logout-response");
  });
  const delayed = api.deferNextResponse("PATCH", "/auth/credentials");
  try {
    await page.getByTestId("credentials-submit").click();
    await expect.poll(() => delayed.received).toBe(true);
    expect(
      api.matching("PATCH", "/auth/credentials").map(call => call.body)
    ).toEqual([{ ...updated, current_password: MOCK_PASSWORD }]);
    expect(api.password).toBe(updated.password);
    await expect(page.getByTestId("credentials-submit")).toBeDisabled();
    await expectNoStoredCredentials(page, api);

    // This click must remain usable while the settings form awaits its response.
    // Do not use logout(), which waits for a redirect before releasing the gate.
    await page.locator(".navbar .el-dropdown-link").click();
    const menuItem = page.getByRole("menuitem", {
      name: "退出系统",
      exact: true
    });
    await menuItem.click();
    await expect(menuItem).toBeHidden();
    await expect(page).toHaveURL(/#\/settings/);
    expect(api.matching("POST", "/auth/logout")).toHaveLength(0);
    expect(order).toEqual([]);
    await expectNoStoredCredentials(page, api);
  } finally {
    delayed.release();
  }

  await expect(page).toHaveURL(/#\/login/);
  await expect(page.getByTestId("login-password")).toHaveValue("");
  expect(order).toEqual([
    "credentials-response",
    "logout-request",
    "logout-response"
  ]);
  expect(api.matching("POST", "/auth/logout")).toHaveLength(1);
  expect(api.authenticated).toBe(false);
  const jobReads = api.matching("GET", "/jobs").length;
  await page.goto("./#/tasks");
  await expect(page).toHaveURL(/#\/login/);
  await expect(page.getByTestId("login-password")).toHaveValue("");
  expect(api.matching("GET", "/jobs")).toHaveLength(jobReads);
  await page.reload();
  await expect(page).toHaveURL(/#\/login/);
  await expect(page.getByTestId("login-password")).toHaveValue("");
  expect(api.authenticated).toBe(false);
  expect(api.matching("POST", "/auth/login")).toHaveLength(1);
  expect(api.businessMutations).toHaveLength(0);
  await expectNoStoredCredentials(page, api);
});

test("Replacing a session with identical username and expiry restores newly available background tasks", async ({
  page,
  api
}) => {
  const loginResponse = page.waitForResponse(
    response =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/admin/auth/login"
  );
  await connect(page, "/settings");
  const initialSession = await (await loginResponse).json();
  const taskShortcut = page.getByRole("button", {
    name: "查看后台任务",
    exact: true
  });
  const badge = taskShortcut.locator(".el-badge__content");
  await expect(badge).toBeHidden();
  await expect(page.getByTestId("settings-current-username")).toHaveText(
    MOCK_USERNAME
  );
  const activeListReads = () =>
    api
      .matching("GET", "/jobs")
      .filter(call => ["queued", "running"].includes(call.query.status));
  await expect
    .poll(() =>
      ["queued", "running"].every(status =>
        activeListReads().some(call => call.query.status === status)
      )
    )
    .toBe(true);
  const readsBeforeReplacement = activeListReads().length;

  // This job appears on the server after the initial session's task restore.
  // No polling or new page mount can discover it until session replacement.
  api.addJob(
    makeJob({
      id: "appeared-after-session-replacement",
      status: "running",
      stage: "search",
      finished_at: null
    })
  );
  await page.getByTestId("credentials-current-password").fill(MOCK_PASSWORD);
  await page
    .getByTestId("credentials-password")
    .fill(`${MOCK_PASSWORD}-replacement`);
  const replacedResponse = page.waitForResponse(
    response =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname === "/api/admin/auth/credentials"
  );
  await page.getByTestId("credentials-submit").click();
  expect(await (await replacedResponse).json()).toEqual(initialSession);
  await expect(page.getByTestId("credentials-password")).toHaveValue("");
  await expect(page.getByTestId("settings-current-username")).toHaveText(
    MOCK_USERNAME
  );
  await expect
    .poll(() => activeListReads().length)
    .toBeGreaterThan(readsBeforeReplacement);
  await expect(badge).toBeVisible();
  await expect(badge).toHaveText("1");
  await expectNoStoredCredentials(page, api);
  await taskShortcut.click();
  await expect(page.getByTestId("tasks-table").first()).toContainText(
    "appeared-after-session-replacement"
  );
  expect(api.authenticated).toBe(true);
  expect(api.matching("POST", "/auth/login")).toHaveLength(1);
  expect(api.businessMutations).toHaveLength(0);
});

test("Session-only API token management creates, copies, refreshes, toggles and deletes external tokens", async ({
  page,
  api
}) => {
  const copied: string[] = [];
  await page.exposeFunction("captureMockTokenCopy", (value: string) => {
    copied.push(value);
  });
  await page.addInitScript(() => {
    // Observe the copy action without reading or modifying the system clipboard.
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: {
        writeText: (value: string) =>
          (
            window as unknown as {
              captureMockTokenCopy: (text: string) => Promise<void>;
            }
          ).captureMockTokenCopy(value)
      }
    });
  });
  await connect(page, "/tokens");
  await expect(page.getByTestId("token-list").first()).toBeVisible();
  await page.getByTestId("token-open-create").click();
  const name = "回归 <script>window.__fofaTestXss=true</script>";
  await page.getByTestId("token-name").fill(name);
  await page.getByTestId("token-create").click();
  const id = "mock-token-1";
  const row = page.getByTestId(`token-row-${id}`).first();
  await expect(row).toContainText(name);
  expect(api.matching("POST", "/tokens").map(call => call.body)).toEqual([
    { name, expires_at: "", request_limit: 0, data_limit: 0 }
  ]);
  const issued = api.tokens.get(id)!;
  expect(issued.enabled).toBe(true);
  expect(issued.last_used_at).toBeNull();
  await expect(row).toContainText(issued.token);
  await expect(row.locator("script")).toHaveCount(0);
  expect(await page.evaluate(() => "__fofaTestXss" in window)).toBe(false);
  await page.getByTestId(`token-copy-${id}`).click();
  await expect.poll(() => copied).toEqual([issued.token]);
  await expectNoStoredCredentials(page, api);

  const tokenReads = api.matching("GET", "/tokens").length;
  await page.getByTestId("token-refresh").click();
  await expect
    .poll(() => api.matching("GET", "/tokens").length)
    .toBeGreaterThan(tokenReads);
  await expect(row).toContainText(name);
  await page.getByTestId(`token-toggle-${id}`).click();
  await expect.poll(() => api.tokens.get(id)?.enabled).toBe(false);
  await expect(row).toContainText("已停用");
  await page.reload();
  await expect(row).toContainText(name);
  await page.getByTestId(`token-toggle-${id}`).click();
  await expect.poll(() => api.tokens.get(id)?.enabled).toBe(true);
  await expect(row).toContainText("已启用");
  expect(api.matching("PATCH", `/tokens/${id}`).map(call => call.body)).toEqual(
    [{ enabled: false }, { enabled: true }]
  );

  await logout(page);
  const readsAfterLogout = api.matching("GET", "/tokens").length;
  await page.goto("./#/tokens");
  await expect(page).toHaveURL(/#\/login/);
  await expect(page.getByTestId("login-password")).toBeVisible();
  expect(api.matching("GET", "/tokens")).toHaveLength(readsAfterLogout);
  await connect(page, "/tokens");
  await expect(row).toContainText(name);
  await page.getByTestId(`token-delete-${id}`).click();
  const confirmation = page.getByRole("dialog");
  await expect(confirmation).toBeVisible();
  await expect(confirmation.locator("script")).toHaveCount(0);
  expect(await page.evaluate(() => "__fofaTestXss" in window)).toBe(false);
  expect(api.matching("DELETE", `/tokens/${id}`)).toHaveLength(0);
  await confirmation
    .getByRole("button", { name: /确认删除|删除|确定/ })
    .click();
  await expect(row).toHaveCount(0);
  expect(api.matching("DELETE", `/tokens/${id}`)).toHaveLength(1);
  expect(api.tokens.size).toBe(0);
  expect(api.searches).toHaveLength(0);
  expect(
    api.businessMutations.map(call => `${call.method} ${call.path}`)
  ).toEqual([
    "POST /tokens",
    `PATCH /tokens/${id}`,
    `PATCH /tokens/${id}`,
    `DELETE /tokens/${id}`
  ]);
});

for (const code of ["not_logged_in", "session_expired"]) {
  test(`FOFA HTTP 401 ${code} reports the upstream error and keeps the management session`, async ({
    page,
    api
  }) => {
    await connect(page, "/search");
    await fillSearch(page);
    api.failNext("POST", "/search", 401, code, `模拟 FOFA ${code}`);
    await page.getByTestId("start-search").click();
    await expect(page.getByTestId("search-error")).toContainText(
      `模拟 FOFA ${code}`
    );
    await expect(page).toHaveURL(/#\/search/);
    await page
      .locator(".sidebar-container")
      .getByRole("menuitem", { name: "任务管理", exact: true })
      .click();
    await expect(page.getByTestId("tasks-page")).toBeVisible();
    await expect(page.getByTestId("login-password")).toHaveCount(0);
    expect(api.authenticated).toBe(true);
    expect(api.matching("POST", "/auth/logout")).toHaveLength(0);
    expect(api.searches).toHaveLength(1);
  });
}

test("All six admin pages navigate through the sidebar and tabs retain the search draft", async ({
  page,
  api
}) => {
  await connect(page);
  const pages = [
    ["概览", "overview-page", /#\/welcome/],
    ["账号管理", "accounts-table", /#\/accounts/],
    ["搜索与结果", "start-search", /#\/search/],
    ["任务管理", "tasks-page", /#\/tasks/],
    ["API Token", "token-list", /#\/tokens/],
    ["设置", "settings-form", /#\/settings/]
  ] as const;
  for (const [title, testId, url] of pages) {
    await page
      .locator(".sidebar-container")
      .getByRole("menuitem", { name: title, exact: true })
      .click();
    await expect(page.getByTestId(testId)).toBeVisible();
    await expect(page).toHaveURL(url);
    if (title === "搜索与结果") {
      await page
        .getByTestId("search-query")
        .fill('domain="saved-draft.example.test"');
    }
  }
  const tags = page.locator(".tags-view .tag-title");
  await expect(tags).toHaveCount(5);
  for (const [title] of pages)
    await expect(
      tags.filter({ hasText: new RegExp(`^${title}$`) })
    ).toHaveCount(1);
  await tags.filter({ hasText: /^搜索与结果$/ }).click();
  await expect(page.getByTestId("search-query")).toHaveValue(
    'domain="saved-draft.example.test"'
  );
  await tags.filter({ hasText: /^概览$/ }).click();
  await expect(page.getByTestId("overview-page")).toBeVisible();
  expect(api.businessMutations).toHaveLength(0);
});

test("Overview uses server totals beyond the recent page and preserves unknown quota values", async ({
  page,
  api
}) => {
  for (let index = 0; index < 35; index++) {
    api.addJob(
      makeJob({
        id: `overview-${index}`,
        status: index < 5 ? "running" : index < 15 ? "failed" : "succeeded",
        created_at: new Date(Date.parse(MOCK_TIME) - index * 1000).toISOString()
      })
    );
  }
  await connect(page);
  for (const [key, value] of [
    ["accounts", "2"],
    ["jobs", "35"],
    ["active", "5"],
    ["failed", "10"]
  ]) {
    await expect(
      page.getByTestId(`overview-stat-${key}`).locator(".overview-stat-value")
    ).toHaveText(value);
  }
  await expect(
    page.getByTestId("overview-recent-jobs").locator("tbody tr")
  ).toHaveCount(8);
  const unknownAccount = page
    .getByTestId("overview-account-quota-table")
    .locator("tbody tr")
    .filter({ hasText: "模拟账号 B" });
  await expect(unknownAccount).toContainText("未知");
  await expect(unknownAccount).toContainText("未刷新");
  const checkedAccount = page
    .getByTestId("overview-account-quota-table")
    .locator("tbody tr")
    .filter({ hasText: "模拟账号 A" });
  await expect(checkedAccount).toContainText("12,345");
  await expect(checkedAccount).toContainText("2026");
  expect(api.businessMutations).toHaveLength(0);
});

test("10,000 result rows stay virtualized, dotted fields retain their values, and HTML is text in cells and details", async ({
  page,
  api
}) => {
  const request = makeRequest({
    size: 10000,
    fields: ["host", "title", "tls.version", "cert.subject.org", "metadata"],
    full: true
  });
  const result = makeResult(request, {
    total: 10000,
    returned: 10000,
    results: Array.from({ length: 10000 }, (_, index) => [
      `asset-${String(index).padStart(5, "0")}.example.test`,
      index === 0 ? TEXT_PAYLOAD : `模拟标题 ${index}`,
      "TLSv1.3",
      "Mock Certificate Org",
      { index, literal: "<script>not executable</script>" }
    ])
  });
  api.addJob(makeJob({ id: "large-result" }), result);
  await connect(page, "/search?job=large-result");
  await expect(page.getByTestId("result-count")).toContainText("本页 10000 条");
  const table = page.getByTestId("result-table");
  await expect(table.locator(".el-table-v2__row").first()).toBeVisible();
  expect(await table.locator(".el-table-v2__row").count()).toBeLessThan(200);
  await expect(table.getByText(TEXT_PAYLOAD, { exact: true })).toBeVisible();
  await expect(table.getByText("tls.version", { exact: true })).toBeVisible();
  await expect(
    table.getByText("cert.subject.org", { exact: true })
  ).toBeVisible();
  await expect(
    table.getByText("TLSv1.3", { exact: true }).first()
  ).toBeVisible();
  await expect(
    table.getByText("Mock Certificate Org", { exact: true }).first()
  ).toBeVisible();
  await expect(
    table.locator(".result-cell script, .result-cell img")
  ).toHaveCount(0);

  await table
    .getByRole("button", { name: "详情", exact: true })
    .first()
    .click();
  const drawer = page.getByRole("dialog", { name: /资产详情/ });
  await expect(
    drawer.locator("pre").filter({ hasText: TEXT_PAYLOAD })
  ).toHaveText(TEXT_PAYLOAD);
  await expect(
    drawer.locator(".value-viewer script, .value-viewer img")
  ).toHaveCount(0);
  expect(await page.evaluate(() => "__fofaTestXss" in window)).toBe(false);
  await drawer.locator(".el-drawer__close-btn").click();
  await expect(drawer).toBeHidden();

  // Table V2 handles wheel events with a custom scrollbar; native overflow
  // is hidden. Exercise that user interaction instead of assigning scrollTop.
  await table.locator(".el-table-v2__main .el-table-v2__body").hover();
  await page.mouse.wheel(0, 500000);
  await expect(
    table.getByText("asset-09999.example.test", { exact: true })
  ).toBeVisible();
  expect(await table.locator(".el-table-v2__row").count()).toBeLessThan(200);
  expect(api.searches).toHaveLength(0);
});

for (const size of [50, 51]) {
  test(`Size ${size} submits the original query, dotted fields, page, size and full flag`, async ({
    page,
    api
  }) => {
    const request = makeRequest({
      query: 'domain="fixture.example.test" && title="中文 <script> & + /"',
      fields: [
        "host",
        "ip",
        "port",
        "title",
        "tls.version",
        "cert.subject.org"
      ],
      page: 3,
      size,
      full: true
    });
    await connect(page, "/search");
    await fillSearch(page, request);
    await expect(page.getByTestId("search-mode")).toContainText(
      size === 50 ? "直接查询" : "官网下载"
    );
    await page.getByTestId("start-search").click();
    await expect.poll(() => api.searches.length).toBe(1);
    expect(api.searches[0].body).toEqual(request);
    expect(api.searches[0].idempotencyKey).not.toBe("");
    await expect(page.locator('[data-job-id="mock-search-1"]')).toBeVisible();
    await expect(page.getByTestId("start-search")).toBeDisabled();
    expect(api.searches).toHaveLength(1);
  });
}

test("An uncertain submission resumes the same backend job with the same idempotency key", async ({
  page,
  api
}) => {
  api.loseNextSearchResponse = true;
  await connect(page, "/search");
  await fillSearch(page);
  await page.getByTestId("start-search").click();
  await expect(page.getByTestId("search-error")).toBeVisible();
  await expect(page.getByTestId("resume-submission")).toBeVisible();
  expect(api.searches).toHaveLength(1);
  await page.getByTestId("resume-submission").click();
  await expect.poll(() => api.searches.length).toBe(2);
  expect(api.searches[1].body).toEqual(api.searches[0].body);
  expect(api.searches[1].idempotencyKey).toBe(api.searches[0].idempotencyKey);
  await expect(page.locator('[data-job-id="mock-search-1"]')).toBeVisible();
  await expect(page.getByTestId("resume-submission")).toBeHidden();
  expect([...api.jobs.keys()]).toEqual(["mock-search-1"]);
});

test("A deep-linked failure outside the current page exposes its error but no unusable retry or exports", async ({
  page,
  api
}) => {
  for (let index = 0; index < 25; index++) {
    api.addJob(
      makeJob({
        id: `newer-${index}`,
        created_at: new Date(Date.parse(MOCK_TIME) + index * 1000).toISOString()
      })
    );
  }
  api.addJob(
    makeJob({
      id: "older-failed-search",
      status: "failed",
      stage: "wait_download",
      created_at: "2026-12-01T08:00:00.000Z",
      error: {
        code: "download_pending",
        message: TEXT_PAYLOAD,
        http_status: 504,
        retryable: true
      }
    })
  );
  await connect(page, "/tasks?job=older-failed-search");
  await expect(page.getByTestId("tasks-total")).toContainText("26");
  await expect(page.getByTestId("tasks-table").first()).not.toContainText(
    "older-failed-search"
  );
  const drawer = page.getByTestId("task-detail-drawer");
  await expect(drawer).toContainText("older-failed-search");
  await expect(drawer).toContainText("download_pending");
  await expect(drawer).toContainText(TEXT_PAYLOAD);
  await expect(page.getByTestId("task-missing-request")).toBeVisible();
  for (const action of [
    "task-retry-search",
    "task-export-csv",
    "task-export-json",
    "task-detail-result",
    "task-detail-cancel"
  ]) {
    await expect(page.getByTestId(action)).toHaveCount(0);
  }
  await expect(drawer.locator("script, img")).toHaveCount(0);
  expect(
    api.matching("GET", "/jobs/older-failed-search").length
  ).toBeGreaterThan(0);
  expect(api.matching("GET", "/jobs/older-failed-search/result")).toHaveLength(
    0
  );
  expect(api.businessMutations).toHaveLength(0);
});

test("Task filters and pagination are sent to the server and filter changes reset the offset", async ({
  page,
  api
}) => {
  seedPaginatedTasks(api);
  await connect(page, "/tasks");
  await expect(page.getByTestId("tasks-total")).toContainText("45");
  await expect(
    page.getByTestId("tasks-table").first().locator("tbody tr")
  ).toHaveCount(20);
  await expect(page.getByTestId("tasks-table").first()).toContainText(
    "paged-44"
  );
  await page.getByTestId("tasks-pagination").locator(".btn-next").click();
  await expect(page.getByTestId("tasks-table").first()).toContainText(
    "paged-24"
  );
  expect(
    api
      .matching("GET", "/jobs")
      .some(call => call.query.limit === "20" && call.query.offset === "20")
  ).toBe(true);

  await page.getByTestId("tasks-account-filter").click();
  await page.getByRole("option", { name: /模拟账号 B/ }).click();
  await expect(page.getByTestId("tasks-total")).toContainText("22");
  await page.getByTestId("tasks-status-filter").click();
  await page.getByRole("option", { name: "失败", exact: true }).click();
  await expect(page.getByTestId("tasks-total")).toContainText("7");
  await expect(
    page.getByTestId("tasks-table").first().locator("tbody tr")
  ).toHaveCount(7);
  expect(
    api
      .matching("GET", "/jobs")
      .some(
        call =>
          call.query.account_id === "account-beta" &&
          call.query.status === "failed" &&
          call.query.offset === "0"
      )
  ).toBe(true);
  const rowText = await page
    .getByTestId("tasks-table")
    .first()
    .locator("tbody tr")
    .allTextContents();
  expect(
    rowText.every(text => text.includes("模拟账号 B") && text.includes("失败"))
  ).toBe(true);
  await page.getByTestId("tasks-reset-filters").click();
  await expect(page.getByTestId("tasks-total")).toContainText("45");
  expect(api.businessMutations).toHaveLength(0);
});

test("Task initial page=2 deep link waits for the server total without resetting the route", async ({
  page,
  api
}) => {
  seedPaginatedTasks(api);
  let releaseList!: () => void;
  let pendingLists = 0;
  const listResponse = new Promise<void>(resolve => {
    releaseList = resolve;
  });
  await page.route("**/api/admin/jobs?**", async route => {
    if (new URL(route.request().url()).searchParams.get("limit") === "20") {
      pendingLists++;
      await listResponse;
    }
    // Continue into the closed mock, never the real backend.
    await route.fallback();
  });

  try {
    await connect(page, "/tasks?page=2");
    await expect(page.getByTestId("tasks-page")).toBeVisible();
    await expect.poll(() => pendingLists).toBeGreaterThan(0);
    await expect(page).toHaveURL(/#\/tasks(?:\/index)?\?page=2$/);
    await expect(page.getByTestId("tasks-pagination")).toHaveCount(0);
  } finally {
    releaseList();
  }

  const table = page.getByTestId("tasks-table").first();
  await expect(page.getByTestId("tasks-total")).toHaveText("共 45 条");
  await expect(table.locator("tbody tr")).toHaveCount(20);
  await expect(table).toContainText("paged-24");
  await expect(table).not.toContainText("paged-44");
  await expect(page).toHaveURL(/#\/tasks(?:\/index)?\?page=2$/);
  await expect(
    page.getByTestId("tasks-pagination").locator(".el-pager .is-active")
  ).toHaveText("2");

  await page.reload();
  await expect(table).toContainText("paged-24");
  await expect(table.locator("tbody tr")).toHaveCount(20);
  await expect(page).toHaveURL(/#\/tasks(?:\/index)?\?page=2$/);
  const listCalls = api
    .matching("GET", "/jobs")
    .filter(call => call.query.limit === "20");
  expect(listCalls.length).toBeGreaterThan(0);
  expect(listCalls.every(call => call.query.offset === "20")).toBe(true);
  expect(api.businessMutations).toHaveLength(0);
});

test("Account and status filters return the server intersection independently of pagination", async ({
  page,
  api
}) => {
  api.addJob(makeJob({ id: "alpha-failed", status: "failed" }));
  api.addJob(
    makeJob({ id: "beta-failed", account_id: "account-beta", status: "failed" })
  );
  api.addJob(makeJob({ id: "beta-succeeded", account_id: "account-beta" }));
  await connect(page, "/tasks");
  await expect(page.getByTestId("tasks-total")).toHaveText("共 3 条");
  await page.getByTestId("tasks-account-filter").click();
  await page.getByRole("option", { name: /模拟账号 B/ }).click();
  await expect(page.getByTestId("tasks-total")).toHaveText("共 2 条");
  await page.getByTestId("tasks-status-filter").click();
  await page.getByRole("option", { name: "失败", exact: true }).click();
  await expect(page.getByTestId("tasks-total")).toHaveText("共 1 条");
  // PureTable forwards attrs to its nested Element table as well as its root.
  const table = page.getByTestId("tasks-table").first();
  await expect(table).toContainText("beta-failed");
  await expect(table).not.toContainText("alpha-failed");
  await expect(table).not.toContainText("beta-succeeded");
  expect(
    api
      .matching("GET", "/jobs")
      .some(
        call =>
          call.query.account_id === "account-beta" &&
          call.query.status === "failed" &&
          call.query.offset === "0"
      )
  ).toBe(true);
  await page.getByTestId("tasks-reset-filters").click();
  await expect(page.getByTestId("tasks-total")).toHaveText("共 3 条");
  expect(api.businessMutations).toHaveLength(0);
});

test("A remembered failed search only retries after confirmation and creates a new job with original parameters", async ({
  page,
  api
}) => {
  api.searchStatus = "failed";
  const request = makeRequest({
    query: 'domain="retry.example.test"',
    fields: ["host", "ip", "port", "title", "tls.version", "cert.subject.org"],
    size: 51,
    page: 3,
    full: true
  });
  await connect(page, "/search");
  await fillSearch(page, request);
  await page.getByTestId("start-search").click();
  await expect(page.locator('[data-job-id="mock-search-1"]')).toHaveAttribute(
    "data-job-status",
    "failed"
  );
  await page.goto("./#/tasks?job=mock-search-1");
  await page.reload();
  await expect(page.getByTestId("task-retry-search")).toBeEnabled();
  await expect(page.getByTestId("task-detail-drawer")).toContainText(
    "retry.example.test"
  );
  expect(api.searches).toHaveLength(1);
  await page.getByTestId("task-retry-search").click();
  const confirmation = page.getByRole("dialog", {
    name: "重新提交查询",
    exact: true
  });
  await expect(confirmation).toContainText("可能消耗 FOFA 查询或下载额度");
  expect(api.searches).toHaveLength(1);
  await confirmation
    .getByRole("button", { name: "暂不提交", exact: true })
    .click();
  expect(api.searches).toHaveLength(1);

  api.searchStatus = "queued";
  await page.getByTestId("task-retry-search").click();
  await confirmation
    .getByRole("button", { name: "确认创建新任务", exact: true })
    .click();
  await expect.poll(() => api.searches.length).toBe(2);
  expect(api.searches[1].body).toEqual(request);
  expect(api.searches[1].idempotencyKey).not.toBe(
    api.searches[0].idempotencyKey
  );
  await expect(page.getByTestId("task-detail-progress")).toHaveAttribute(
    "data-job-id",
    "mock-search-2"
  );
  expect(api.jobs.get("mock-search-1")?.status).toBe("failed");
});

test("Cancel keeps polling until backend confirmation instead of declaring the task terminal locally", async ({
  page,
  api
}) => {
  api.addJob(
    makeJob({
      id: "cancel-me",
      status: "running",
      stage: "wait_download",
      finished_at: null
    })
  );
  await connect(page, "/tasks?job=cancel-me");
  await expect(page.getByTestId("task-detail-cancel")).toBeEnabled();
  await expect(page.getByTestId("task-detail-delete")).toHaveCount(0);
  const previousReads = api.matching("GET", "/jobs/cancel-me").length;
  await page.getByTestId("task-detail-cancel").click();
  await expect(page.getByTestId("task-cancel-pending")).toBeVisible();
  await expect(page.getByTestId("task-detail-cancel")).toBeDisabled();
  await expect(page.getByTestId("task-detail-progress")).toHaveAttribute(
    "data-job-status",
    "running"
  );
  expect(api.matching("POST", "/jobs/cancel-me/cancel")).toHaveLength(1);
  await expect
    .poll(() => api.matching("GET", "/jobs/cancel-me").length)
    .toBeGreaterThan(previousReads);
  api.updateJob("cancel-me", {
    status: "cancelled",
    stage: "done",
    message: "后台已确认取消",
    finished_at: MOCK_TIME
  });
  await expect(page.getByTestId("task-detail-progress")).toHaveAttribute(
    "data-job-status",
    "cancelled"
  );
  await expect(page.getByTestId("task-detail-cancel")).toHaveCount(0);
  await expect(page.getByTestId("task-detail-delete")).toBeEnabled();
  expect(api.searches).toHaveLength(0);
});

test("Polling failures are visible without changing job status and recover after connectivity returns", async ({
  page,
  api
}) => {
  api.addJob(
    makeJob({
      id: "polling-job",
      status: "running",
      stage: "search",
      finished_at: null
    })
  );
  await connect(page, "/tasks?job=polling-job");
  await expect(page.getByTestId("task-detail-progress")).toHaveAttribute(
    "data-job-status",
    "running"
  );
  api.failNext(
    "GET",
    "/jobs/polling-job",
    503,
    "network_error",
    "模拟状态连接中断"
  );
  await expect(page.getByTestId("task-detail-polling-error")).toContainText(
    "模拟状态连接中断"
  );
  await expect(page.getByTestId("task-detail-progress")).toHaveAttribute(
    "data-job-status",
    "running"
  );
  api.updateJob("polling-job", {
    status: "failed",
    stage: "search",
    message: "上游查询失败",
    error: {
      code: "session_expired",
      message: "模拟 FOFA 会话已过期",
      http_status: 401,
      retryable: false
    }
  });
  await expect(page.getByTestId("task-detail-progress")).toHaveAttribute(
    "data-job-status",
    "failed"
  );
  await expect(page.getByTestId("task-detail-polling-error")).toBeHidden();
  await expect(page.getByTestId("task-detail-progress")).toContainText(
    "模拟 FOFA 会话已过期"
  );
  await expect(page).toHaveURL(/#\/tasks/);
  expect(api.businessMutations).toHaveLength(0);
});

test("A terminal transition refreshes the server-filtered running list", async ({
  page,
  api
}) => {
  api.addJob(
    makeJob({
      id: "finishing-job",
      status: "running",
      stage: "search",
      finished_at: null
    })
  );
  await connect(page, "/tasks?status=running");
  await expect(page.getByTestId("tasks-table").first()).toContainText(
    "finishing-job"
  );
  const listReads = () =>
    api
      .matching("GET", "/jobs")
      .filter(
        call => call.query.status === "running" && call.query.limit === "20"
      ).length;
  const before = listReads();
  api.updateJob("finishing-job", {
    status: "failed",
    stage: "search",
    message: "模拟任务结束",
    finished_at: MOCK_TIME
  });
  await expect(page.getByTestId("tasks-total")).toHaveText("共 0 条");
  await expect(page.getByTestId("tasks-table").first()).not.toContainText(
    "finishing-job"
  );
  await expect(page.getByTestId("tasks-table").first()).toContainText(
    "没有符合筛选条件的任务"
  );
  expect(listReads()).toBeGreaterThan(before);
  expect(api.businessMutations).toHaveLength(0);
});

test("Successful search details recover parameters, link results, export saved data and allow confirmed deletion", async ({
  page,
  api
}) => {
  const request = makeRequest({
    fields: ["host", "tls.version"],
    size: 51,
    page: 2,
    full: true
  });
  api.addJob(makeJob({ id: "exportable" }), makeResult(request));
  await connect(page, "/tasks?job=exportable");
  await expect(page.getByTestId("task-detail-result")).toHaveAttribute(
    "href",
    /#\/search\?job=exportable/
  );
  await expect(page.getByTestId("task-retry-search")).toBeEnabled();
  await expect(page.getByTestId("task-detail-drawer")).toContainText(
    "tls.version"
  );
  expect(api.matching("GET", "/jobs/exportable/result").length).toBeGreaterThan(
    0
  );
  for (const format of ["csv", "json"]) {
    const downloadEvent = page.waitForEvent("download");
    await page.getByTestId(`task-export-${format}`).click();
    const download = await downloadEvent;
    expect(download.suggestedFilename()).toBe(`fofa_exportable.${format}`);
    expect(await download.failure()).toBeNull();
  }
  expect(
    api
      .matching("GET", "/jobs/exportable/export")
      .map(call => call.query.format)
  ).toEqual(["csv", "json"]);
  expect(api.searches).toHaveLength(0);

  await page.getByTestId("task-detail-delete").click();
  const confirmation = page.getByRole("dialog", {
    name: "删除已结束任务",
    exact: true
  });
  await expect(confirmation).toBeVisible();
  expect(api.matching("DELETE", "/jobs/exportable")).toHaveLength(0);
  await confirmation
    .getByRole("button", { name: "确认删除", exact: true })
    .click();
  await expect(page.getByTestId("task-detail-drawer")).toBeHidden();
  await expect(page.getByTestId("tasks-total")).toHaveText("共 0 条");
  expect(api.matching("DELETE", "/jobs/exportable")).toHaveLength(1);
});

test("A missing deep-linked task reports the error without submitting or exporting anything", async ({
  page,
  api
}) => {
  await connect(page, "/tasks?job=missing-job");
  await expect(page.getByTestId("task-detail-error")).toContainText(
    "模拟任务不存在"
  );
  await expect(page.getByTestId("task-detail-progress")).toHaveCount(0);
  await expect(page.getByTestId("task-retry-search")).toHaveCount(0);
  await expect(page.getByTestId("task-export-csv")).toHaveCount(0);
  expect(api.businessMutations).toHaveLength(0);
});
