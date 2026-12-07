// Actual HTTP authentication regression against a new temporary SQLite database.
// No browser, database copy, or FOFA login/query is used.
import assert from "node:assert/strict";
import { randomBytes, createHash } from "node:crypto";
import fs from "node:fs/promises";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { testRuntime, writeReport } from "./test-runtime.mjs";

const runtime = await testRuntime();
const credentials = {
  username: "auth-test-admin",
  password: randomBytes(24).toString("base64url")
};
const changed = {
  username: "auth-test-owner",
  password: randomBytes(24).toString("base64url")
};
const captchaConfig = {
  url: "http://127.0.0.1:9123/token?site={{website_key}}",
  method: "POST",
  response_field: "data[0].token",
  headers: {
    Authorization: "Bearer local-provider-test-key",
    "Content-Type": "application/json"
  },
  body: '{"url":"{{website_url}}","key":"{{website_key}}","action":"{{page_action}}"}',
  timeout_seconds: 25
};
const report = {
  started_at: new Date().toISOString(),
  transport: "HTTP",
  passed: false,
  checks: []
};
let stage = "startup";
const checked = name => {
  report.checks.push(name);
  console.log("PASS", name);
};
async function http(route, code, options) {
  const response = await runtime.request(route, options);
  assert.equal(response.status, code, `${route.split("?")[0]} status`);
  return response;
}
function sessionCookie(response) {
  const value = response.headers.get("set-cookie");
  assert.match(value, /^fofa_panel_session=fps_/);
  assert.match(value, /HttpOnly/i);
  assert.match(value, /SameSite=Strict/i);
  assert.match(value, /Path=\//i);
  return value.split(";")[0];
}
async function keyAccepted(key) {
  const body = await (
    await http(`/api/v1/info/my?${new URLSearchParams({ key })}`, 200)
  ).json();
  assert.equal(body.error, true);
  // An empty account pool is rejected after valid API key authentication.
  return body.errmsg !== "[-700] 账号无效";
}
try {
  report.binary_sha256 = createHash("sha256")
    .update(await fs.readFile(runtime.executable))
    .digest("hex");
  await runtime.start();
  const initial = await (await http("/api/admin/auth/session", 200)).json();
  assert.equal(initial.initialized, false);
  for (const route of [
    "/healthz",
    "/openapi.json",
    "/api/v1/accounts",
    "/api/v1/search",
    "/api/v1/search/stats",
    "/api/v1/search/next",
    "/api/v1/host/example.com"
  ])
    await http(route, 404);
  await http("/api/admin/accounts", 401);
  assert.match(await (await http("/", 200)).text(), /<html/);
  checked("fresh_database_embedded_ui_and_removed_routes");

  stage = "setup and login";
  const setup = await http("/api/admin/auth/setup", 201, {
    method: "POST",
    body: credentials
  });
  const firstCookie = sessionCookie(setup);
  assert.equal((await setup.json()).user.username, credentials.username);
  await http("/api/admin/auth/setup", 409, {
    method: "POST",
    body: credentials
  });
  await http("/api/admin/auth/login", 401, {
    method: "POST",
    body: { ...credentials, password: "incorrect-local-value" }
  });
  await http("/api/admin/auth/login", 403, {
    method: "POST",
    body: credentials,
    headers: { Origin: "https://unrelated.example" }
  });
  const parallelCookie = sessionCookie(
    await http("/api/admin/auth/login", 200, {
      method: "POST",
      body: credentials
    })
  );
  assert.notEqual(parallelCookie, firstCookie);
  checked("http_setup_login_cookie_flags_and_origin_check");

  stage = "captcha settings";
  const defaults = await (
    await http("/api/admin/settings", 200, { cookie: firstCookie })
  ).json();
  assert.equal(defaults.captcha_provider, "yescaptcha");
  assert.equal(defaults.captcha_configured, false);
  const settingsBody = {
    captcha_provider: "custom",
    captcha_api: captchaConfig,
    yescaptcha_key: "local-yescaptcha-test-key"
  };
  const configured = await (
    await http("/api/admin/settings", 200, {
      method: "PATCH",
      cookie: firstCookie,
      body: settingsBody
    })
  ).json();
  assert.deepEqual(configured.captcha_api, captchaConfig);
  assert.equal(configured.captcha_configured, true);
  assert.equal(configured.captcha_provider, "custom");
  for (const invalid of [
    { ...captchaConfig, url: "file:///token" },
    { ...captchaConfig, method: "CONNECT" },
    { ...captchaConfig, response_field: "data[].token" },
    { ...captchaConfig, body: "invalid JSON" },
    { ...captchaConfig, headers: { "X-Key": "invalid\r\nheader" } },
    { ...captchaConfig, timeout_seconds: 121 }
  ]) {
    await http("/api/admin/settings", 400, {
      method: "PATCH",
      cookie: firstCookie,
      body: { captcha_api: invalid }
    });
  }
  const retained = await (
    await http("/api/admin/settings", 200, { cookie: firstCookie })
  ).json();
  assert.deepEqual(retained, configured);
  const yescaptcha = await (
    await http("/api/admin/settings", 200, {
      method: "PATCH",
      cookie: firstCookie,
      body: { captcha_provider: "yescaptcha" }
    })
  ).json();
  assert.equal(yescaptcha.captcha_provider, "yescaptcha");
  assert.equal(yescaptcha.captcha_configured, true);
  assert.deepEqual(yescaptcha.captcha_api, captchaConfig);
  await http("/api/admin/settings", 200, {
    method: "PATCH",
    cookie: firstCookie,
    body: { captcha_provider: "custom" }
  });
  checked("custom_captcha_settings_validation_and_provider_switching");

  stage = "token lifecycle";
  const token = await (
    await http("/api/admin/tokens", 201, {
      method: "POST",
      body: { name: "HTTP authentication regression" },
      cookie: firstCookie
    })
  ).json();
  const listed = await (
    await http("/api/admin/tokens", 200, { cookie: firstCookie })
  ).json();
  assert.equal(listed.tokens[0].token, token.token);
  assert.equal(await keyAccepted(token.token), true);
  await http(
    `/api/admin/accounts?${new URLSearchParams({ key: token.token })}`,
    401
  );
  await http("/api/admin/settings", 403, {
    headers: { Authorization: `Bearer ${token.token}` },
    cookie: firstCookie
  });
  for (const options of [
    { cookie: firstCookie },
    { headers: { Authorization: `Bearer ${token.token}` } }
  ]) {
    const body = await (await http("/api/v1/info/my", 200, options)).json();
    assert.deepEqual(body, { error: true, errmsg: "[-700] 账号无效" });
  }
  checked("generated_key_full_display_and_admin_public_isolation");
  for (const enabled of [false, true]) {
    const patched = await (
      await http(`/api/admin/tokens/${token.id}`, 200, {
        method: "PATCH",
        body: { enabled },
        cookie: firstCookie
      })
    ).json();
    assert.equal(patched.enabled, enabled);
    assert.equal(await keyAccepted(token.token), enabled);
  }
  checked("key_disable_and_enable");

  stage = "restart";
  await runtime.stop();
  await runtime.start();
  assert.equal(
    (
      await (
        await http("/api/admin/auth/session", 200, { cookie: firstCookie })
      ).json()
    ).authenticated,
    true
  );
  assert.equal(await keyAccepted(token.token), true);
  const tokens = await (
    await http("/api/admin/tokens", 200, { cookie: firstCookie })
  ).json();
  assert.ok(tokens.tokens[0].last_used_at);
  assert.equal(tokens.tokens[0].token, token.token);
  checked("session_key_and_usage_survive_restart");

  const savedCaptcha = await (
    await http("/api/admin/settings", 200, { cookie: firstCookie })
  ).json();
  assert.equal(savedCaptcha.captcha_provider, "custom");
  assert.equal(savedCaptcha.captcha_configured, true);
  assert.deepEqual(savedCaptcha.captcha_api, captchaConfig);
  checked("custom_captcha_configuration_survives_restart");

  stage = "credential rotation";
  await http("/api/admin/auth/credentials", 401, {
    method: "PATCH",
    cookie: firstCookie,
    body: { ...changed, current_password: "wrong-value" }
  });
  const rotated = await http("/api/admin/auth/credentials", 200, {
    method: "PATCH",
    cookie: firstCookie,
    body: { ...changed, current_password: credentials.password }
  });
  const rotatedCookie = sessionCookie(rotated);
  assert.equal((await rotated.json()).user.username, changed.username);
  for (const cookie of [firstCookie, parallelCookie]) {
    assert.equal(
      (await (await http("/api/admin/auth/session", 200, { cookie })).json())
        .authenticated,
      false
    );
    await http("/api/admin/accounts", 401, { cookie });
  }
  assert.equal(await keyAccepted(token.token), true);
  checked("credential_rotation_revokes_all_previous_sessions");

  stage = "delete token and logout";
  await http(`/api/admin/tokens/${token.id}`, 204, {
    method: "DELETE",
    cookie: rotatedCookie
  });
  assert.equal(await keyAccepted(token.token), false);
  assert.equal(
    (
      await (
        await http("/api/admin/tokens", 200, { cookie: rotatedCookie })
      ).json()
    ).total,
    0
  );
  const logout = await http("/api/admin/auth/logout", 204, {
    method: "POST",
    cookie: rotatedCookie,
    body: {}
  });
  assert.match(logout.headers.get("set-cookie"), /Max-Age=0/);
  await http("/api/admin/settings", 401, { cookie: rotatedCookie });
  await http("/api/admin/auth/login", 401, {
    method: "POST",
    body: credentials
  });
  const finalCookie = sessionCookie(
    await http("/api/admin/auth/login", 200, { method: "POST", body: changed })
  );
  assert.equal(
    (await (await http("/api/admin/pool", 200, { cookie: finalCookie })).json())
      .accounts,
    0
  );
  assert.equal(
    (await (await http("/api/admin/jobs", 200, { cookie: finalCookie })).json())
      .total,
    0
  );
  checked("key_deletion_logout_and_changed_credentials_login");

  await runtime.stop();
  const db = new DatabaseSync(path.join(runtime.data, "fofa.db"), {
    readOnly: true
  });
  try {
    assert.equal(
      db.prepare("PRAGMA integrity_check").get().integrity_check,
      "ok"
    );
    assert.equal(db.prepare("PRAGMA user_version").get().user_version, 3);
    assert.equal(
      db.prepare("SELECT password FROM panel_admin WHERE id=1").get().password,
      changed.password
    );
    assert.equal(
      db.prepare("SELECT COUNT(*) AS total FROM jobs").get().total,
      0
    );
    const captchaRow = db
      .prepare("SELECT provider,api FROM captcha_settings WHERE id=1")
      .get();
    assert.equal(captchaRow.provider, "custom");
    assert.deepEqual(JSON.parse(captchaRow.api), captchaConfig);
  } finally {
    db.close();
  }
  checked("fresh_schema_plaintext_storage_and_database_integrity");
  report.passed = true;
} catch (error) {
  report.error = { stage, message: error.message };
  process.exitCode = 1;
  console.error("FAIL", stage, error.message);
} finally {
  await runtime.cleanup();
  report.temporary_database_removed = true;
  report.finished_at = new Date().toISOString();
  console.log("Report:", await writeReport("auth-live-report.json", report));
}
