// Real FOFA Web login and official-shaped public API verification over HTTP.
// A fresh system temporary database is used. No browser or database copy.
import assert from "node:assert/strict";
import fs from "node:fs/promises";
import path from "node:path";
import { createHash, randomBytes } from "node:crypto";
import { DatabaseSync } from "node:sqlite";
import { root, testRuntime, pause } from "./test-runtime.mjs";

const options = Object.fromEntries(
  process.argv.slice(2).map(argument => {
    assert.ok(argument.startsWith("--"), "Use --name=value options");
    const [name, ...parts] = argument.slice(2).split("=");
    assert.ok(
      ["resume", "help", "accounts", "account-index", "query"].includes(name),
      "Unknown option"
    );
    return [name, parts.length ? parts.join("=") : true];
  })
);
const reportPath = path.join(root, ".tmp", "api-http-live-report.json");
const now = () => new Date().toISOString();
const hash = value => createHash("sha256").update(value).digest("hex");

function parseCSV(input) {
  const text = input.replace(/^\uFEFF/, "");
  const rows = [];
  let row = [],
    cell = "",
    quoted = false;
  for (let index = 0; index < text.length; index++) {
    const ch = text[index];
    if (ch === '"') {
      if (quoted && text[index + 1] === '"') {
        cell += ch;
        index++;
      } else quoted = !quoted;
    } else if (ch === "," && !quoted) {
      row.push(cell);
      cell = "";
    } else if (ch === "\n" && !quoted) {
      row.push(cell.replace(/\r$/, ""));
      rows.push(row);
      row = [];
      cell = "";
    } else cell += ch;
  }
  assert.equal(quoted, false, "CSV contains an unterminated quoted cell");
  if (row.length || cell) {
    row.push(cell);
    rows.push(row);
  }
  return rows;
}

async function run() {
  let report,
    runtime,
    cookie,
    admin,
    token,
    stage = "initialize";
  const query = String(options.query || 'domain="example.com"');
  const fields = ["host", "ip", "port", "title"];
  async function save() {
    report.updated_at = now();
    const temporary = `${reportPath}.${process.pid}.writing`;
    await fs.writeFile(temporary, JSON.stringify(report, null, 2) + "\n");
    await fs.rename(temporary, reportPath);
  }
  async function checked(name, details = {}) {
    if (!report.checks.some(check => check.name === name))
      report.checks.push({ name, ...details, passed: true });
    await save();
    console.log("PASS", name);
  }
  async function http(route, { authenticated = true, ...settings } = {}) {
    const response = await runtime.request(route, {
      ...(authenticated ? { cookie } : {}),
      ...settings
    });
    const body = response.status === 204 ? null : await response.json();
    assert.ok(
      response.ok,
      `${route.split("?")[0]}: HTTP ${response.status}, ${body?.error?.code || "request_failed"}`
    );
    return { response, body };
  }
  const get = async route => (await http(`/api/admin${route}`)).body;
  const allJobs = async () => (await get("/jobs?limit=200")).jobs;
  async function discover(step) {
    if (step.job_id) return;
    const matches = (await allJobs()).filter(
      job =>
        job.kind === step.kind &&
        job.account_id === report.account_id &&
        !step.baseline.includes(job.id)
    );
    assert.ok(
      matches.length <= 1,
      "Multiple new jobs; refusing to guess or resubmit"
    );
    if (matches.length) {
      step.job_id = matches[0].id;
      await save();
    }
  }
  async function waitJob(step) {
    const deadline = Date.now() + 330000;
    let previous;
    while (Date.now() < deadline) {
      await discover(step);
      assert.ok(
        step.job_id,
        "Dispatched request has no identifiable job. Refusing to resubmit an uncertain operation"
      );
      const job = await get(`/jobs/${step.job_id}`);
      if (job.stage !== previous) {
        previous = job.stage;
        console.log(`${stage}: ${job.status} / ${job.stage}`);
      }
      if (["failed", "cancelled"].includes(job.status))
        throw new Error(
          `${stage}: ${job.error?.code}: ${job.error?.message} (job ${job.id})`
        );
      if (job.status === "succeeded") {
        step.status = "succeeded";
        await save();
        return job;
      }
      await pause(1200);
    }
    throw new Error(
      "Original job is still pending; use --resume to read that job without resubmitting"
    );
  }
  async function task(name, kind) {
    stage = name;
    let step = report.steps[name];
    if (!step) {
      step = report.steps[name] = {
        kind,
        baseline: (await allJobs()).map(job => job.id),
        status: "dispatched",
        dispatched_at: now()
      };
      // Persist before the POST, including before a login/captcha can be billed.
      await save();
      const { body } = await http(
        `/api/admin/accounts/${report.account_id}/${kind}`,
        {
          method: "POST",
          body: {},
          headers: { "Idempotency-Key": `${report.id}-${name}` }
        }
      );
      step.job_id = body.job.id;
      await save();
    }
    return waitJob(step);
  }
  async function search(name, size) {
    stage = name;
    let step = report.steps[name];
    if (!step) {
      step = report.steps[name] = {
        kind: "search",
        size,
        baseline: (await allJobs()).map(job => job.id),
        status: "dispatched",
        dispatched_at: now()
      };
      await save();
      const parameters = new URLSearchParams({
        key: token.token,
        qbase64: Buffer.from(query, "utf8").toString("base64"),
        fields: fields.join(","),
        page: "1",
        size: String(size),
        full: "false",
        r_type: "json"
      });
      let settled = false,
        failure;
      // A lost public response must never silently reissue a charged GET.
      const request = http(`/api/v1/search/all?${parameters}`, {
        authenticated: false,
        timeout: 210000
      })
        .then(async ({ response, body }) => {
          step.http_status = response.status;
          step.request_id = response.headers.get("x-request-id");
          step.response = body;
          await save();
        })
        .catch(error => {
          failure = error;
        })
        .finally(() => {
          settled = true;
        });
      let previous;
      while (!settled) {
        await discover(step);
        if (step.job_id) {
          const job = await get(`/jobs/${step.job_id}`);
          if (job.stage !== previous) {
            previous = job.stage;
            console.log(`${name}: ${job.status} / ${job.stage}`);
          }
        }
        if (!settled) await pause(1200);
      }
      await request;
      if (failure) throw failure;
    }
    const job = await waitJob(step);
    assert.ok(
      step.response,
      "Original HTTP response was lost; job is preserved, charged query will not be repeated"
    );
    assert.equal(
      step.response.error,
      false,
      step.response.errmsg || "FOFA search returned an error"
    );
    assert.deepEqual(
      Object.keys(step.response).sort(),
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
    const result = await get(`/jobs/${job.id}/result`);
    assert.equal(result.mode, size <= 50 ? "direct" : "download");
    assert.equal(result.account_id, report.account_id);
    assert.equal(step.response.size, result.total);
    assert.equal(step.response.page, 1);
    assert.equal(step.response.query, query);
    assert.equal(step.response.mode, "extended");
    assert.equal(step.response.consumed_fpoint, 0);
    assert.equal(step.response.required_fpoints, 0);
    assert.deepEqual(step.response.results, result.results);
    assert.deepEqual(result.fields, fields);
    assert.equal(result.returned, Math.min(size, result.total));
    assert.ok(
      result.returned > 0,
      "The test query must have at least one result"
    );
    for (const row of result.results) {
      assert.equal(row.length, fields.length);
      assert.equal(typeof row[2], "string");
    }
    if (size > 50) assert.ok(result.download_id);
    step.result = {
      total: result.total,
      returned: result.returned,
      mode: result.mode,
      download_id: result.download_id,
      reused_download: result.reused_download
    };
    await checked(name, { job_id: job.id, ...step.result });
    return { job, result };
  }
  async function exportsFor(name, job, result) {
    stage = `${name}_exports`;
    const artifacts = {};
    for (const format of ["csv", "json"]) {
      const response = await runtime.request(
        `/api/admin/jobs/${job.id}/export?format=${format}`,
        { cookie }
      );
      assert.equal(response.status, 200);
      assert.match(
        response.headers.get("content-disposition"),
        new RegExp(`fofa_${job.id}\\.${format}`)
      );
      const bytes = Buffer.from(await response.arrayBuffer());
      if (format === "json")
        assert.deepEqual(JSON.parse(bytes.toString("utf8")), result);
      else {
        assert.ok(bytes.subarray(0, 3).equals(Buffer.from([0xef, 0xbb, 0xbf])));
        const rows = parseCSV(bytes.toString("utf8"));
        assert.deepEqual(rows[0], result.fields);
        assert.deepEqual(
          rows.slice(1),
          result.results.map(row =>
            row.map(value =>
              value == null
                ? ""
                : typeof value === "string"
                  ? value
                  : JSON.stringify(value)
            )
          )
        );
      }
      const file = path.join(report.artifact_dir, `${name}.${format}`);
      await fs.writeFile(path.join(root, file), bytes);
      artifacts[format] = { file, bytes: bytes.length, sha256: hash(bytes) };
    }
    if (report.steps[name].exports)
      assert.deepEqual(
        artifacts,
        report.steps[name].exports,
        "Exported bytes changed after restart/resume"
      );
    report.steps[name].exports = artifacts;
    await checked(`${name}_csv_json_contents`, { rows: result.returned });
  }
  try {
    await fs.mkdir(path.dirname(reportPath), { recursive: true });
    let previous;
    try {
      previous = JSON.parse(await fs.readFile(reportPath, "utf8"));
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
    }
    if (options.resume) {
      assert.ok(previous, "No previous report to resume");
      assert.equal(previous.query, query, "Resume must use the original query");
      assert.equal(
        previous.passed,
        false,
        "Verification already passed; no further FOFA requests are needed"
      );
      report = previous;
      runtime = await testRuntime({ directory: report.runtime_dir });
      admin = JSON.parse(
        await fs.readFile(path.join(runtime.dir, "test-admin.json"), "utf8")
      );
      report.resumed_at = now();
      delete report.error;
    } else {
      assert.equal(
        previous,
        undefined,
        "A live report already exists. Use --resume; refusing to duplicate billed requests"
      );
      runtime = await testRuntime();
      admin = {
        username: "http-live-admin",
        password: randomBytes(24).toString("base64url")
      };
      await fs.writeFile(
        path.join(runtime.dir, "test-admin.json"),
        JSON.stringify(admin)
      );
      report = {
        id: randomBytes(8).toString("hex"),
        started_at: now(),
        query,
        fields,
        runtime_dir: runtime.dir,
        transport: "HTTP",
        browser_used: false,
        steps: {},
        checks: [],
        passed: false
      };
      report.artifact_dir = `.tmp/api-http-live-${report.id}`;
    }
    report.binary_sha256 = hash(await fs.readFile(runtime.executable));
    await fs.mkdir(path.join(root, report.artifact_dir), { recursive: true });
    await save();
    await runtime.start();
    const initialized = (
      await http("/api/admin/auth/session", { authenticated: false })
    ).body.initialized;
    const login = await http(
      `/api/admin/auth/${initialized ? "login" : "setup"}`,
      { method: "POST", body: admin, authenticated: false }
    );
    cookie = login.response.headers.get("set-cookie")?.split(";")[0];
    assert.ok(cookie?.startsWith("fofa_panel_session="));

    const accountFile = String(
      options.accounts || path.join(root, "../fofa_mail.txt")
    );
    const accounts = (await fs.readFile(accountFile, "utf8"))
      .split(/\r?\n/)
      .map(line => {
        const separator = line.indexOf("\t");
        return separator < 0
          ? null
          : {
              email: line.slice(0, separator).trim().toLowerCase(),
              password: line.slice(separator + 1).trim()
            };
      })
      .filter(account => account?.email && account.password);
    const credentials = accounts[Number(options["account-index"] || 0)];
    assert.ok(credentials, "No account at the selected index");
    let account = (await get("/accounts")).accounts.find(
      item => item.email === credentials.email
    );
    if (!account)
      account = (
        await http("/api/admin/accounts", {
          method: "POST",
          body: { ...credentials, name: "HTTP 实际联调账号" }
        })
      ).body;
    if (report.account_id)
      assert.equal(
        report.account_id,
        account.id,
        "Resume account differs from the original account"
      );
    report.account_id = account.id;
    const settings = await get("/settings");
    if (!settings.captcha_configured) {
      const source = await fs.readFile(
        path.join(root, "../src/fofa/turnstile.js"),
        "utf8"
      );
      const captchaKey = source.match(
        /const\s+YESCAPTCHA_CLIENT_KEY\s*=\s*['"]([^'"]+)['"]/
      )?.[1];
      assert.ok(captchaKey, "No existing YesCaptcha configuration found");
      await http("/api/admin/settings", {
        method: "PATCH",
        body: {
          captcha_provider: "yescaptcha",
          yescaptcha_key: captchaKey,
          yescaptcha_endpoint: "international"
        }
      });
    }
    token = (await get("/tokens")).tokens.find(
      item => item.name === `HTTP live ${report.id}`
    );
    if (!token)
      token = (
        await http("/api/admin/tokens", {
          method: "POST",
          body: { name: `HTTP live ${report.id}` }
        })
      ).body;
    assert.ok(token.enabled);
    await checked("administrator_cookie_and_generated_api_key");

    await task("real_web_login", "login");
    account = await get(`/accounts/${account.id}`);
    assert.equal(account.logged_in, true);
    assert.ok(
      account.access_token && account.refresh_token && account.user_info
    );
    await checked("real_web_login", {
      job_id: report.steps.real_web_login.job_id,
      profile_fields: Object.keys(account.user_info).sort()
    });
    report.quota_before ||= account.quota;
    assert.ok(
      report.quota_before.available >= 101,
      "The test needs up to 101 available rows"
    );
    await save();

    const beforeErrors = (await allJobs()).length;
    for (const queryString of [
      "key=invalid",
      new URLSearchParams({
        key: token.token,
        qbase64: "invalid base64"
      }).toString()
    ]) {
      const response = await http(`/api/v1/search/all?${queryString}`, {
        authenticated: false
      });
      assert.equal(response.response.status, 200);
      assert.equal(response.body.error, true);
      assert.deepEqual(
        Object.keys(response.body).sort(),
        ["error", "errmsg"].sort()
      );
    }
    assert.equal((await allJobs()).length, beforeErrors);
    await checked("official_business_error_envelope_without_upstream_search");

    const direct = await search("direct_50", 50);
    await exportsFor("direct_50", direct.job, direct.result);
    const downloaded = await search("download_51", 51);
    assert.equal(
      downloaded.result.reused_download,
      false,
      "Fresh database must create the 51-row download"
    );
    await exportsFor("download_51", downloaded.job, downloaded.result);
    report.quota_after_download ||= (
      await get(`/accounts/${account.id}`)
    ).quota;
    await save();
    const replay = await search("reused_51", 51);
    assert.equal(replay.result.reused_download, true);
    assert.equal(replay.result.download_id, downloaded.result.download_id);
    assert.deepEqual(replay.result.results, downloaded.result.results);
    await task("quota_after", "quota");
    report.quota_after = (await get(`/accounts/${account.id}`)).quota;
    for (const field of ["free_num", "available"])
      assert.equal(
        report.quota_after[field],
        report.quota_after_download[field]
      );
    assert.deepEqual(
      report.quota_after.usage,
      report.quota_after_download.usage
    );
    report.consumed_rows =
      report.quota_before.free_num - report.quota_after.free_num;
    assert.equal(
      report.consumed_rows,
      direct.result.returned + downloaded.result.returned,
      "Only returned direct rows and exported rows should consume data"
    );
    assert.equal(
      report.quota_after.usage.web_query - report.quota_before.usage.web_query,
      2,
      "One direct query and one download, with no probe query"
    );
    const downloads = (await get(`/accounts/${account.id}/downloads`))
      .downloads;
    assert.equal(downloads.length, 1);
    assert.equal(downloads[0].task_id, downloaded.result.download_id);
    await checked("download_reuse_without_new_task_or_quota", {
      upstream_download_id: downloaded.result.download_id,
      consumed_rows: report.consumed_rows
    });

    const pool = await get("/pool");
    const info = (
      await http(
        `/api/v1/info/my?${new URLSearchParams({ key: token.token })}`,
        { authenticated: false }
      )
    ).body;
    assert.equal(info.error, false);
    assert.equal(info.username, admin.username);
    assert.equal(info.email, "");
    assert.equal(info.remain_api_query, pool.remaining_queries);
    assert.equal(info.remain_api_data, pool.remaining_data);
    assert.equal(info.remain_api_data, report.quota_after.available);
    report.pool = pool;
    report.info = info;
    await checked("info_my_reports_pool_identity_and_web_quota");

    stage = "restart";
    const totalJobs = (await allJobs()).length;
    await runtime.stop();
    await runtime.start();
    assert.equal((await get("/auth/session")).authenticated, true);
    assert.equal(
      (
        await http(
          `/api/v1/info/my?${new URLSearchParams({ key: token.token })}`,
          { authenticated: false }
        )
      ).body.error,
      false
    );
    for (const [name, item] of [
      ["direct_50", direct],
      ["download_51", downloaded]
    ])
      await exportsFor(
        name,
        item.job,
        await get(`/jobs/${item.job.id}/result`)
      );
    assert.equal((await allJobs()).length, totalJobs);
    assert.ok((await get("/tokens")).tokens[0].last_used_at);
    await checked("restart_preserves_cookie_key_results_and_export_bytes");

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
    } finally {
      db.close();
    }
    await checked("sqlite_integrity_and_schema");
    report.passed = true;
  } catch (error) {
    process.exitCode = 1;
    if (report) {
      report.passed = false;
      report.error = { stage, message: error.message };
    }
    console.error("FAIL", stage, error.message);
  } finally {
    await runtime?.stop();
    if (report) {
      if (report.passed) {
        await runtime.cleanup();
        report.temporary_database_removed = true;
      }
      report.finished_at = now();
      await save();
      console.log(
        JSON.stringify({
          passed: report.passed,
          checks: report.checks.length,
          consumed_rows: report.consumed_rows,
          report: reportPath,
          ...(report.passed
            ? {}
            : {
                resume: "node live-test.mjs --resume",
                runtime_dir: report.runtime_dir
              })
        })
      );
    }
  }
}

if (options.help)
  console.log(
    "node live-test.mjs [--resume] [--accounts=PATH] [--account-index=0] [--query=...]\nUses actual HTTP and a fresh temporary database. Reads local FOFA credentials/configuration; creates a login, a 50-row query, and a 51-row download. A dispatched request is never automatically repeated. No browser is used."
  );
else await run();
