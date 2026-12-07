// Explicit live check: two FOFA accounts, one batch submission, no searches.
// Resume always uses the saved batch key so a lost response cannot buy another captcha.
import assert from "node:assert/strict";
import fs from "node:fs/promises";
import path from "node:path";
import os from "node:os";
import { createHash, randomBytes, randomUUID } from "node:crypto";
import { DatabaseSync } from "node:sqlite";
import { root, testRuntime, writeReport, pause } from "./test-runtime.mjs";

const reportName = "batch-login-live-report.json";
const reportPath = path.join(root, ".tmp", reportName);
const hash = bytes => createHash("sha256").update(bytes).digest("hex");
let previous;
try {
  previous = JSON.parse(await fs.readFile(reportPath, "utf8"));
} catch (error) {
  if (error.code !== "ENOENT") throw error;
}
if (previous?.passed) {
  console.log("Already passed; real account logins are not repeated.");
} else {
  assert.ok(
    !previous || process.argv.includes("--resume"),
    "Use --resume for the saved batch"
  );
  if (previous) {
    assert.ok(
      (await fs.realpath(previous.directory)).startsWith(
        (await fs.realpath(os.tmpdir())) + path.sep + "fofa-panel-"
      )
    );
  }
  const runtime = await testRuntime({ directory: previous?.directory });
  const report = previous || {
    started_at: new Date().toISOString(),
    directory: runtime.dir,
    passed: false,
    checks: [],
    account_ids: [],
    batch_key: randomUUID(),
    samples: []
  };
  let cookie,
    stage = "initialization";
  const save = async () => writeReport(reportName, report);
  const check = async name => {
    if (!report.checks.includes(name)) report.checks.push(name);
    await save();
    console.log("PASS", name);
  };
  async function call(route, { status = 200, ...options } = {}) {
    const response = await runtime.request(`/api/admin${route}`, {
      cookie,
      ...options
    });
    const body = response.status === 204 ? null : await response.json();
    assert.equal(
      response.status,
      status,
      `${route.split("?")[0]}: ${body?.error?.code || response.status}`
    );
    return { body, response };
  }
  const get = async route => (await call(route)).body;
  const patchLimit = async value =>
    (
      await call("/settings", {
        method: "PATCH",
        body: { max_concurrent_tasks: value }
      })
    ).body;
  const postBatch = async () =>
    (
      await call("/accounts/batch-login", {
        status: 202,
        method: "POST",
        body: { account_ids: report.account_ids, only_missing: true },
        headers: { "Idempotency-Key": report.batch_key }
      })
    ).body;
  try {
    const binaryHash = hash(await fs.readFile(runtime.executable));
    if (previous?.binary_sha256)
      assert.equal(
        binaryHash,
        previous.binary_sha256,
        "Resume must use the original tested executable"
      );
    report.binary_sha256 = binaryHash;
    delete report.error;
    await save();
    if (!report.initialized) {
      const source = new DatabaseSync(
        path.resolve(
          root,
          process.env.FOFA_LIVE_SOURCE_DB || "bin/data/fofa.db"
        ),
        { readOnly: true }
      );
      let settings, accounts;
      try {
        const config = source
          .prepare(
            "SELECT yescaptcha_key,yescaptcha_endpoint,proxy_url,download_origins FROM settings WHERE id=1"
          )
          .get();
        const captcha = source
          .prepare("SELECT provider,api FROM captcha_settings WHERE id=1")
          .get();
        settings = {
          ...config,
          download_origins: JSON.parse(config.download_origins),
          captcha_provider: captcha.provider,
          captcha_api: JSON.parse(captcha.api)
        };
        accounts = source
          .prepare(
            "SELECT email,password FROM accounts WHERE enabled=1 AND access_token='' AND password<>'' ORDER BY created_at,id LIMIT 2"
          )
          .all();
        assert.equal(
          accounts.length,
          2,
          "Two saved accounts without Web sessions are required"
        );
      } finally {
        source.close();
      }
      await runtime.start();
      const setup = await call("/auth/setup", {
        status: 201,
        method: "POST",
        body: {
          username: "batch-live-check",
          password: randomBytes(24).toString("base64url")
        }
      });
      cookie = setup.response.headers.get("set-cookie").split(";")[0];
      assert.equal((await get("/settings")).max_concurrent_tasks, 5);
      const saved = await call("/settings", {
        method: "PATCH",
        body: settings
      });
      assert.equal(saved.body.max_concurrent_tasks, 5);
      for (const account of accounts) {
        const created = await call("/accounts", {
          status: 201,
          method: "POST",
          body: account
        });
        report.account_ids.push(created.body.id);
      }
      await patchLimit(1);
      await runtime.stop();
      await runtime.start();
      assert.equal((await get("/settings")).max_concurrent_tasks, 1);
      report.initialized = true;
      await check("default_five_and_custom_limit_survive_restart");
    } else {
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
      const login = await call("/auth/login", {
        method: "POST",
        body: credentials
      });
      cookie = login.response.headers.get("set-cookie").split(";")[0];
    }
    stage = "real batch login";
    report.dispatched_at ||= new Date().toISOString();
    await save();
    const accepted = await postBatch();
    assert.equal(accepted.jobs.length, 2);
    assert.equal(accepted.skipped.length, 0);
    report.batch_id = accepted.id;
    report.job_ids = accepted.jobs.map(job => job.id).sort();
    await save();
    const deadline = Date.now() + 360000;
    let lastProgress = "";
    while (Date.now() < deadline) {
      const jobs = (
        await get(
          `/jobs?${new URLSearchParams({ ids: report.job_ids.join(","), limit: "200" })}`
        )
      ).jobs;
      assert.equal(jobs.length, 2);
      const progress = jobs
        .map(job => `${job.status}/${job.stage}`)
        .sort()
        .join(", ");
      const counts = {
        running: jobs.filter(job => job.status === "running").length,
        queued: jobs.filter(job => job.status === "queued").length,
        succeeded: jobs.filter(job => job.status === "succeeded").length,
        failed: jobs.filter(job => ["failed", "cancelled"].includes(job.status))
          .length
      };
      if (progress !== lastProgress) {
        lastProgress = progress;
        report.samples.push({ at: new Date().toISOString(), ...counts });
        await save();
        console.log("Login:", progress);
      }
      if (!report.limit_raised && counts.running === 1 && counts.queued === 1) {
        await check("one_running_one_queued_at_limit_one");
        await patchLimit(2);
        report.limit_raised = true;
        await save();
      }
      if (
        counts.running === 2 &&
        !report.checks.includes("raising_limit_starts_waiting_login")
      )
        await check("raising_limit_starts_waiting_login");
      if (counts.failed)
        throw new Error(
          `FOFA login failed: ${jobs
            .filter(job => job.error)
            .map(job => job.error.code)
            .join(",")}`
        );
      if (counts.succeeded === 2) break;
      await pause(1200);
    }
    const finalJobs = (
      await get(
        `/jobs?${new URLSearchParams({ ids: report.job_ids.join(","), limit: "200" })}`
      )
    ).jobs;
    assert.ok(
      finalJobs.every(job => job.status === "succeeded"),
      "Login tasks have not all completed"
    );
    for (const id of report.account_ids) {
      const account = await get(`/accounts/${id}`);
      assert.equal(account.logged_in, true);
      assert.ok(
        account.access_token &&
          account.refresh_token &&
          account.quota?.checked_at
      );
    }
    await check("two_real_fofa_sessions_and_quotas_saved");
    const replay = await postBatch();
    assert.equal(replay.reused, true);
    assert.equal(replay.id, report.batch_id);
    assert.deepEqual(replay.jobs.map(job => job.id).sort(), report.job_ids);
    assert.equal((await get("/jobs")).total, 2);
    await check("repeated_batch_key_does_not_repeat_login");
    await patchLimit(0);
    await runtime.stop();
    await runtime.start();
    assert.equal((await get("/settings")).max_concurrent_tasks, 0);
    const afterRestart = await postBatch();
    assert.equal(afterRestart.id, report.batch_id);
    assert.ok(afterRestart.jobs.every(job => job.status === "succeeded"));
    assert.equal((await get("/jobs")).total, 2);
    await check("unlimited_setting_and_batch_receipt_survive_restart");
    const skipped = await call("/accounts/batch-login", {
      status: 202,
      method: "POST",
      body: { account_ids: report.account_ids, only_missing: true },
      headers: { "Idempotency-Key": `${report.batch_key}-skip` }
    });
    assert.equal(skipped.body.jobs.length, 0);
    assert.equal(skipped.body.skipped.length, 2);
    assert.equal((await get("/jobs")).total, 2);
    await check("already_logged_in_accounts_skipped_without_new_tasks");
    const restored = await patchLimit(5);
    assert.equal(restored.max_concurrent_tasks, 5);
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
        db.prepare("SELECT COUNT(*) n FROM jobs WHERE kind='search'").get().n,
        0
      );
      assert.equal(
        db
          .prepare(
            "SELECT COUNT(*) n FROM jobs WHERE kind='login' AND status='succeeded'"
          )
          .get().n,
        2
      );
    } finally {
      db.close();
    }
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
    report.finished_at = new Date().toISOString();
    await save();
    console.log("Report:", reportPath);
  }
}
