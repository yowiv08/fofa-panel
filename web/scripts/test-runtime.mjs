import assert from "node:assert/strict";
import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import net from "node:net";
import { once } from "node:events";
import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";

export const root = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "../.."
);
export const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
export async function testRuntime({
  binary = process.env.FOFA_TEST_BINARY || "bin/fofa-panel-ui.exe",
  directory
} = {}) {
  const dir =
    directory || (await fs.mkdtemp(path.join(os.tmpdir(), "fofa-panel-")));
  const data = path.join(dir, "data");
  const executable = path.resolve(root, binary);
  const listener = net.createServer();
  listener.listen(0, "127.0.0.1");
  await once(listener, "listening");
  const base = `http://127.0.0.1:${listener.address().port}`;
  await new Promise(resolve => listener.close(resolve));
  let child;
  const request = (
    route,
    { method = "GET", body, cookie, headers = {}, timeout = 15000 } = {}
  ) =>
    fetch(base + route, {
      method,
      headers: {
        ...(body === undefined ? {} : { "Content-Type": "application/json" }),
        ...(cookie ? { Cookie: cookie } : {}),
        ...headers
      },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      redirect: "error",
      signal: AbortSignal.timeout(timeout)
    });
  async function start() {
    assert.ok(!child, "Runtime is already started");
    child = spawn(executable, ["-addr", new URL(base).host, "-data", data], {
      cwd: root,
      windowsHide: true,
      stdio: ["ignore", "pipe", "pipe"],
      env: { ...process.env, FOFA_PANEL_USERNAME: "", FOFA_PANEL_PASSWORD: "" }
    });
    let failed;
    child.on("error", error => {
      failed = error;
    });
    child.stdout.resume();
    child.stderr.resume();
    for (let i = 0; i < 100; i++) {
      if (failed) throw failed;
      assert.equal(
        child.exitCode,
        null,
        "Go test process exited during startup"
      );
      try {
        if ((await request("/api/admin/auth/session")).ok) return;
      } catch {
        /* listener not ready yet */
      }
      await pause(100);
    }
    throw new Error("Go process did not start");
  }
  async function stop() {
    const owned = child;
    child = undefined;
    if (!owned || owned.exitCode !== null || owned.signalCode !== null) return;
    const exited = once(owned, "exit");
    owned.kill("SIGTERM");
    await exited;
  }
  async function cleanup() {
    await stop();
    const temporaryRoot = await fs.realpath(os.tmpdir());
    const resolved = await fs.realpath(dir);
    assert.ok(
      resolved.startsWith(temporaryRoot + path.sep + "fofa-panel-"),
      "Cleanup must target this test's temporary directory"
    );
    assert.equal((await fs.lstat(dir)).isSymbolicLink(), false);
    await fs.rm(resolved, { recursive: true, force: true });
  }
  return { base, dir, data, executable, request, start, stop, cleanup };
}

export async function writeReport(name, report) {
  const directory = path.join(root, ".tmp");
  await fs.mkdir(directory, { recursive: true });
  const filename = path.join(directory, name);
  await fs.writeFile(filename, JSON.stringify(report, null, 2) + "\n");
  return filename;
}
