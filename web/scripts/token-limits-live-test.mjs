// Compiled-program HTTP checks using a saved real FOFA Web session.
// Exactly one size=2 query is dispatched; checkpoints prevent paid retries.
import assert from "node:assert/strict";
import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { createHash, randomBytes } from "node:crypto";
import { DatabaseSync } from "node:sqlite";
import { root, testRuntime, writeReport, pause } from "./test-runtime.mjs";

const reportName = "token-limits-live-report.json";
const reportPath = path.join(root, ".tmp", reportName);
const query = 'domain="example.com"';
const fields = ["host", "ip", "port", "title"];
const now = () => new Date().toISOString();
const digest = value => createHash("sha256").update(value).digest("hex");
const readJSON = async filename =>
  JSON.parse(await fs.readFile(filename, "utf8"));

async function run() {
  let saved;
  try {
    saved = await readJSON(reportPath);
  } catch (error) {
    if (error.code !== "ENOENT") throw error;
  }
  if (saved?.passed) {
    console.log("Already verified; no FOFA query repeated.");
    return;
  }
  assert.ok(
    !saved || process.argv.includes("--resume"),
    "Use --resume to inspect the existing run without repeating its query"
  );
  if (saved) {
    const directory = await fs.realpath(saved.directory);
    assert.ok(
      directory.startsWith(
        (await fs.realpath(os.tmpdir())) + path.sep + "fofa-panel-"
      )
    );
  }
  const runtime = await testRuntime({ directory: saved?.directory });
  const report = saved || {
    started_at: now(),
    directory: runtime.dir,
    passed: false,
    transport: "HTTP",
    query,
    requested_rows: 2,
    checks: []
  };
  let cookie,
    token,
    stage = "initialize";
  const save = async () => {
    report.updated_at = now();
    await writeReport(reportName, report);
  };
  const checked = async name => {
    if (!report.checks.includes(name)) report.checks.push(name);
    await save();
    console.log("PASS", name);
  };
  async function http(route, options = {}) {
    const response = await runtime.request(route, { cookie, ...options });
    const body = response.status === 204 ? null : await response.json();
    assert.ok(
      response.ok,
      `${route.split("?")[0]} HTTP ${response.status}: ${body?.error?.code || "request_failed"}`
    );
    return { response, body };
  }
  const admin = async (route, options) =>
    (await http(`/api/admin${route}`, options)).body;
  const tokens = async () => (await admin("/tokens")).tokens;
  const usage = async () => {
    const current = (await tokens()).find(item => item.id === report.token_id);
    assert.ok(current, "Test token missing");
    return current;
  };
  const patch = body =>
    admin(`/tokens/${report.token_id}`, { method: "PATCH", body });
  const publicGet = async (route, params = {}) =>
    (
      await http(
        `/api/v1/${route}?${new URLSearchParams({ key: token.token, ...params })}`,
        { cookie: undefined, timeout: 210000 }
      )
    ).body;
  const search = size =>
    publicGet("search/all", {
      qbase64: Buffer.from(query).toString("base64"),
      fields: fields.join(","),
      size: String(size),
      page: "1",
      full: "false",
      r_type: "json"
    });
  function rejected(body, message) {
    assert.equal(body.error, true);
    assert.deepEqual(Object.keys(body).sort(), ["errmsg", "error"]);
    assert.ok(body.errmsg.includes(message), "Unexpected business error");
  }
  async function quota() {
    const { job } = await admin(`/accounts/${report.account_id}/quota`, {
      method: "POST",
      body: {}
    });
    const deadline = Date.now() + 210000;
    while (Date.now() < deadline) {
      const current = await admin(`/jobs/${job.id}`);
      if (["failed", "cancelled"].includes(current.status))
        throw new Error(`Real FOFA quota check failed: ${current.error?.code}`);
      if (current.status === "succeeded") {
        const account = await admin(`/accounts/${report.account_id}`);
        return {
          free_num: account.quota.free_num,
          available: account.quota.available,
          web_query: account.quota.usage.web_query
        };
      }
      await pause(500);
    }
    throw new Error("Quota check timed out");
  }
  try {
    report.binary_sha256 = digest(await fs.readFile(runtime.executable));
    delete report.error;
    await save();
    if (!saved) {
      const prior = await readJSON(
        path.join(root, ".tmp", "download-changes-live.json")
      );
      const session = await readJSON(
        process.env.FOFA_LIVE_SESSION ||
          path.join(prior.directory, "session.json")
      );
      assert.ok(
        session.Session?.access_token && session.Session?.refresh_token,
        "Saved FOFA login is unavailable"
      );
      const lines = (
        await fs.readFile(path.resolve(root, "../fofa_mail.txt"), "utf8")
      ).split(/\r?\n/);
      const accountLine = lines.find(
        line => line.trim() && line.includes("\t")
      );
      assert.ok(accountLine, "Real account source is empty");
      const [email, ...passwordParts] = accountLine.trim().split("\t");
      await runtime.start();
      const setup = await http("/api/admin/auth/setup", {
        method: "POST",
        body: {
          username: "token-limits-test",
          password: randomBytes(24).toString("base64url")
        }
      });
      cookie = setup.response.headers.get("set-cookie").split(";")[0];
      const account = await admin("/accounts", {
        method: "POST",
        body: {
          name: "Token limits real-account test",
          email: email.trim(),
          password: passwordParts.join("\t").trim()
        }
      });
      report.account_id = account.id;
      await admin("/settings", {
        method: "PATCH",
        body: {
          proxy_url: session.Config.proxy_url || "",
          download_origins: session.Config.download_origins || []
        }
      });
      report.expires_at = new Date(Date.now() + 86400000).toISOString();
      token = await admin("/tokens", {
        method: "POST",
        body: {
          name: "Real FOFA token limits",
          expires_at: report.expires_at,
          request_limit: 3,
          data_limit: 2
        }
      });
      report.token_id = token.id;
      await runtime.stop();
      // Seed only the newly created fixture, never an existing user's database.
      const db = new DatabaseSync(path.join(runtime.data, "fofa.db"));
      try {
        assert.equal(db.prepare("SELECT COUNT(*) n FROM accounts").get().n, 1);
        db.prepare(
          "UPDATE accounts SET access_token=?,refresh_token=?,user_info=?,login_at=? WHERE id=?"
        ).run(
          session.Session.access_token,
          session.Session.refresh_token,
          JSON.stringify(session.Session.user_info),
          session.Session.login_at,
          account.id
        );
      } finally {
        db.close();
      }
      report.initialized = true;
      await save();
      await runtime.start();
    } else {
      assert.ok(
        report.initialized,
        "Previous fixture setup did not complete; inspect its report before creating another run"
      );
      const db = new DatabaseSync(path.join(runtime.data, "fofa.db"), {
        readOnly: true
      });
      let credentials;
      try {
        credentials = {
          ...db
            .prepare("SELECT username,password FROM panel_admin WHERE id=1")
            .get()
        };
      } finally {
        db.close();
      }
      await runtime.start();
      const login = await http("/api/admin/auth/login", {
        method: "POST",
        body: credentials
      });
      cookie = login.response.headers.get("set-cookie").split(";")[0];
      token = await usage();
    }

    stage = "expiration and oversized request";
    if (
      !report.checks.includes(
        "expired_invalid_and_oversized_requests_do_not_start_jobs"
      )
    ) {
      const jobsBefore = (await admin("/jobs")).total;
      await patch({ expires_at: new Date(Date.now() - 60000).toISOString() });
      rejected(await search(2), "已过期");
      await patch({ expires_at: report.expires_at });
      rejected(await publicGet("search/all", { qbase64: "invalid" }), "Base64");
      rejected(await search(3), "剩余查询量 2");
      const current = await usage();
      assert.equal(current.used_requests, 0);
      assert.equal(current.used_data, 0);
      assert.equal(current.pending_requests, 0);
      assert.equal((await admin("/jobs")).total, jobsBefore);
      await checked("expired_invalid_and_oversized_requests_do_not_start_jobs");
    }

    stage = "real FOFA two-row query";
    if (!report.before) {
      report.before = await quota();
      assert.ok(report.before.available >= 2);
      await save();
    }
    if (!report.search_dispatched_at) {
      report.search_dispatched_at = now();
      await save();
      report.search_response = await search(2);
      await save();
    }
    assert.ok(
      report.search_response,
      "Original query was dispatched but its HTTP response was lost; it will not be resubmitted"
    );
    const result = report.search_response;
    assert.equal(
      result.error,
      false,
      result.errmsg || "Real FOFA query failed"
    );
    assert.equal(result.results.length, 2);
    assert.equal(result.query, query);
    assert.deepEqual(
      Object.keys(result).sort(),
      [
        "error",
        "consumed_fpoint",
        "required_fpoints",
        "size",
        "page",
        "mode",
        "query",
        "results"
      ].sort()
    );
    if (
      !report.checks.includes("actual_rows_settled_and_data_limit_enforced")
    ) {
      const current = await usage();
      assert.equal(current.used_requests, 1);
      assert.equal(current.used_data, 2);
      assert.equal(current.reserved_data, 0);
      assert.equal(current.pending_requests, 0);
      assert.equal(current.remaining_requests, 2);
      assert.equal(current.remaining_data, 0);
      const jobsBefore = (await admin("/jobs")).total;
      rejected(await search(1), "剩余查询量 0");
      assert.equal((await usage()).used_requests, 1);
      assert.equal((await admin("/jobs")).total, jobsBefore);
      await checked("actual_rows_settled_and_data_limit_enforced");
    }
    if (!report.after) {
      report.after = await quota();
      await save();
    }
    assert.equal(report.before.free_num - report.after.free_num, 2);
    assert.equal(report.after.web_query - report.before.web_query, 1);
    await checked("real_fofa_usage_is_two_rows_and_one_web_query");

    stage = "request quota and info response";
    if (!report.checks.includes("info_caps_and_request_limit_enforced")) {
      for (
        let current = await usage();
        current.used_requests < 3;
        current = await usage()
      ) {
        const info = await publicGet("info/my");
        assert.equal(info.error, false);
        assert.equal(info.remain_api_data, 0);
        assert.equal(info.remain_api_query, 2 - current.used_requests);
      }
      rejected(await publicGet("info/my"), "请求次数已用完");
      assert.equal((await usage()).used_requests, 3);
      await checked("info_caps_and_request_limit_enforced");
    }

    stage = "persistence";
    if (!report.checks.includes("token_limits_and_usage_survive_restart")) {
      await runtime.stop();
      await runtime.start();
      const current = await usage();
      assert.equal(current.token, token.token);
      assert.equal(
        Date.parse(current.expires_at),
        Date.parse(report.expires_at)
      );
      assert.equal(current.request_limit, 3);
      assert.equal(current.data_limit, 2);
      assert.equal(current.used_requests, 3);
      assert.equal(current.used_data, 2);
      assert.equal(current.reserved_data, 0);
      rejected(await search(1), "请求次数已用完");
      await checked("token_limits_and_usage_survive_restart");
    }

    stage = "editing and resetting usage";
    if (!report.checks.includes("edit_limits_reset_usage_and_clear_expiry")) {
      const edited = await patch({
        name: "Updated token",
        expires_at: "",
        request_limit: 5,
        data_limit: 3
      });
      assert.equal(edited.token, token.token);
      assert.equal(edited.expires_at, null);
      assert.equal(edited.used_requests, 3);
      assert.equal(edited.used_data, 2);
      assert.equal(edited.remaining_requests, 2);
      assert.equal(edited.remaining_data, 1);
      const reset = await admin(`/tokens/${token.id}/reset-usage`, {
        method: "POST",
        body: {}
      });
      assert.equal(reset.used_requests, 0);
      assert.equal(reset.used_data, 0);
      assert.equal(reset.request_limit, 5);
      assert.equal(reset.data_limit, 3);
      const unlimited = await patch({ request_limit: 0, data_limit: 0 });
      assert.equal(unlimited.remaining_requests, null);
      assert.equal(unlimited.remaining_data, null);
      assert.equal(unlimited.status, "active");
      await checked("edit_limits_reset_usage_and_clear_expiry");
    }
    await runtime.stop();
    const db = new DatabaseSync(path.join(runtime.data, "fofa.db"), {
      readOnly: true
    });
    try {
      assert.equal(
        db.prepare("PRAGMA integrity_check").get().integrity_check,
        "ok"
      );
      assert.equal(
        db.prepare("SELECT COUNT(*) n FROM api_token_requests").get().n,
        0
      );
    } finally {
      db.close();
    }
    await checked("sqlite_integrity_and_no_stranded_reservations");
    report.passed = true;
  } catch (error) {
    report.error = { stage, message: error.message };
    process.exitCode = 1;
    console.error("FAIL", stage, error.message);
  } finally {
    await runtime.stop();
    if (report.passed) {
      await runtime.cleanup();
      report.temporary_database_removed = true;
    }
    report.finished_at = now();
    await save();
    console.log("Report:", reportPath);
  }
}

await run();
