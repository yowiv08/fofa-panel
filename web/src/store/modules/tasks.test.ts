import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPinia, setActivePinia } from "pinia";
import { reactive } from "vue";
import { api, ApiError, type Job, type SearchRequest } from "@/api/panel";
import { useTaskStore } from "./tasks";
import { clearSession, saveSession } from "@/utils/session";

vi.mock("@/api/panel", async importOriginal => ({
  ...(await importOriginal<typeof import("@/api/panel")>()),
  api: {
    search: vi.fn(),
    jobs: vi.fn(),
    job: vi.fn(),
    startAccountJob: vi.fn(),
    batchLogin: vi.fn(),
    cancelJobs: vi.fn(),
    cancelJob: vi.fn()
  }
}));
vi.mock("@/utils/panel", () => ({
  terminal: (job: Job) =>
    ["succeeded", "failed", "cancelled"].includes(job.status)
}));

const request: SearchRequest = {
  account_id: "account-a",
  query: 'domain="example.com"',
  fields: ["host", "ip"],
  page: 1,
  size: 50,
  full: false
};
const job = (id: string, status: Job["status"] = "succeeded"): Job => ({
  id,
  account_id: "account-a",
  kind: "search",
  status,
  stage: status,
  message: status,
  created_at: "2026-12-06T08:00:00Z",
  updated_at: "2026-12-06T08:00:00Z"
});
const accepted = (id: string) => ({
  job: job(id),
  reused: false,
  poll_after_ms: 1000
});
function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((yes, no) => {
    resolve = yes;
    reject = no;
  });
  return { promise, resolve, reject };
}

let store: ReturnType<typeof useTaskStore>;
beforeEach(() => {
  vi.useFakeTimers();
  vi.resetAllMocks();
  vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  localStorage.clear();
  saveSession({
    initialized: true,
    authenticated: true,
    user: { username: "admin" }
  });
  setActivePinia(createPinia());
  store = useTaskStore();
  vi.mocked(api.jobs).mockResolvedValue({
    jobs: [],
    total: 0,
    limit: 200,
    offset: 0
  });
});
afterEach(() => {
  store.reset();
  vi.useRealTimers();
});

describe("search submission recovery", () => {
  it("persists before POST and reuses the same key after a network failure and reload", async () => {
    vi.mocked(api.search).mockImplementationOnce(async () => {
      expect(
        localStorage.getItem(`fofa-panel.tasks:${location.origin}`)
      ).toContain(store.pending!.key);
      throw new ApiError("network_error", "response lost", 0, true);
    });
    await expect(store.submitSearch(reactive({ ...request }))).rejects.toThrow(
      "response lost"
    );
    const key = store.pending!.key;
    store.reset();
    setActivePinia(createPinia());
    store = useTaskStore();
    await store.restore();
    expect(store.pending!.key).toBe(key);
    vi.mocked(api.search).mockResolvedValueOnce(accepted("recovered"));
    // Different property order and surrounding whitespace are the same request.
    await store.submitSearch({
      full: false,
      size: 50,
      page: 1,
      fields: [" host ", "ip"],
      query: ` ${request.query} `,
      account_id: request.account_id
    });
    expect(vi.mocked(api.search).mock.calls[1][1]).toBe(key);
    expect(store.pending).toBeNull();
    expect(store.requests.recovered).toEqual(request);
  });

  it("keeps independent keys for two ambiguous submissions and recovers each", async () => {
    const other = { ...request, account_id: "account-b", size: 51 };
    vi.mocked(api.search).mockRejectedValue(
      new ApiError("network_error", "offline")
    );
    await Promise.allSettled([
      store.submitSearch(request),
      store.submitSearch(other)
    ]);
    expect(store.pendingCount).toBe(2);
    const keys = vi.mocked(api.search).mock.calls.map(call => call[1]);
    expect(keys[0]).not.toBe(keys[1]);
    vi.mocked(api.search)
      .mockResolvedValueOnce(accepted("first"))
      .mockResolvedValueOnce(accepted("second"));
    await store.submitSearch(request);
    expect(store.pendingCount).toBe(1);
    expect(store.pending!.request.account_id).toBe("account-b");
    await store.submitSearch(other);
    expect(
      vi
        .mocked(api.search)
        .mock.calls.slice(2)
        .map(call => call[1])
    ).toEqual(keys);
    expect(store.pendingCount).toBe(0);
  });

  it("coalesces concurrent duplicate clicks and copies reactive form data", async () => {
    const response = deferred<ReturnType<typeof accepted>>();
    vi.mocked(api.search).mockReturnValueOnce(response.promise);
    const form = reactive({ ...request, fields: request.fields!.slice() });
    const first = store.submitSearch(form);
    const second = store.submitSearch({ ...request });
    form.fields.push("title");
    form.query = "changed";
    expect(api.search).toHaveBeenCalledTimes(1);
    expect(store.pending!.request).toEqual(request);
    response.resolve(accepted("single"));
    expect((await first).id).toBe("single");
    expect((await second).id).toBe("single");
  });

  it("uses a new key after a definitive rejection, keeping ambiguous server errors recoverable", async () => {
    vi.mocked(api.search).mockRejectedValueOnce(
      new ApiError("idempotency_conflict", "settings changed", 409)
    );
    await expect(store.submitSearch(request)).rejects.toThrow(
      "settings changed"
    );
    const rejectedKey = vi.mocked(api.search).mock.calls[0][1];
    expect(store.pending).toBeNull();
    vi.mocked(api.search).mockRejectedValueOnce(
      new ApiError("http_error", "gateway unavailable", 502)
    );
    await expect(store.submitSearch(request)).rejects.toThrow(
      "gateway unavailable"
    );
    expect(store.pending!.key).not.toBe(rejectedKey);
  });

  it("does not attach an old POST response after the panel logs out", async () => {
    const response = deferred<ReturnType<typeof accepted>>();
    vi.mocked(api.search).mockReturnValueOnce(response.promise);
    const submission = store.submitSearch(request);
    store.reset();
    clearSession();
    response.resolve(accepted("old-server"));
    await expect(submission).rejects.toMatchObject({
      code: "session_changed"
    });
    expect(store.jobs).toEqual({});
    expect(store.requests).toEqual({});
    expect(
      localStorage.getItem(`fofa-panel.tasks:${location.origin}`)
    ).not.toContain("old-server");
  });
});

describe("shared task polling", () => {
  it("restores once and never starts a second loop while a poll is in flight", async () => {
    vi.mocked(api.jobs).mockImplementation(async ({ status } = {}) => ({
      jobs: status === "running" ? [job("one", "running")] : [],
      total: 1,
      limit: 200,
      offset: 0
    }));
    await Promise.all([store.restore(), store.restore()]);
    expect(api.jobs).toHaveBeenCalledTimes(2);
    const response = deferred<Job>();
    vi.mocked(api.job).mockReturnValueOnce(response.promise);
    await vi.advanceTimersByTimeAsync(1000);
    store.remember(job("one", "running"));
    await store.restore();
    await vi.advanceTimersByTimeAsync(5000);
    expect(api.job).toHaveBeenCalledTimes(1);
    response.resolve(job("one"));
    await vi.advanceTimersByTimeAsync(0);
    expect(store.active).toHaveLength(0);
    expect(store.completedVersion).toBe(1);
    await vi.advanceTimersByTimeAsync(5000);
    expect(api.job).toHaveBeenCalledTimes(1);
  });

  it("ignores a stale poll after disconnect and clears timers", async () => {
    const response = deferred<Job>();
    vi.mocked(api.job).mockReturnValueOnce(response.promise);
    store.remember(job("stale", "running"));
    await vi.advanceTimersByTimeAsync(1000);
    store.reset();
    response.resolve(job("stale"));
    await vi.advanceTimersByTimeAsync(10000);
    expect(store.jobs).toEqual({});
    expect(api.job).toHaveBeenCalledTimes(1);
  });

  it("stops polling deleted jobs and rejects stale nonterminal snapshots", async () => {
    vi.mocked(api.job).mockRejectedValueOnce(
      new ApiError("job_not_found", "removed", 404)
    );
    store.remember(job("removed", "running"));
    await vi.advanceTimersByTimeAsync(15000);
    expect(api.job).toHaveBeenCalledTimes(1);
    expect(store.jobs.removed).toBeUndefined();
    store.remember(job("done"));
    store.remember(job("done", "running"));
    expect(store.jobs.done.status).toBe("succeeded");
    expect(store.active).toHaveLength(0);
  });

  it("can retry a failed history restore", async () => {
    vi.mocked(api.jobs).mockRejectedValueOnce(new Error("offline"));
    await expect(store.restore()).rejects.toThrow("offline");
    await store.restore();
    expect(api.jobs).toHaveBeenCalledTimes(4);
  });
});

describe("batch login recovery and grouped polling", () => {
  const input = {
    account_ids: ["account-b", "account-a", "account-a"],
    only_missing: true
  };
  const batchAccepted = (count = 2) => ({
    id: "batch-one",
    jobs: Array.from({ length: count }, (_, index) => ({
      ...job(`login-${index}`, "queued"),
      kind: "login" as const,
      account_id: `account-${index}`
    })),
    skipped: [],
    reused: false,
    poll_after_ms: 1000
  });

  it("cancels a batch in one request and keeps polling until confirmed", async () => {
    vi.mocked(api.batchLogin).mockResolvedValueOnce(batchAccepted());
    await store.startBatch(input);
    vi.mocked(api.cancelJobs).mockResolvedValueOnce({
      jobs: batchAccepted().jobs
    });
    await store.cancelMany(["login-0", "login-1"]);
    expect(api.cancelJobs).toHaveBeenCalledExactlyOnceWith([
      "login-0",
      "login-1"
    ]);
    expect(api.cancelJob).not.toHaveBeenCalled();
    expect(store.active).toHaveLength(2);
  });

  it("keeps one submission key after a lost response and reload", async () => {
    vi.mocked(api.batchLogin).mockRejectedValueOnce(
      new ApiError("network_error", "lost", 0, true)
    );
    await expect(store.startBatch(input)).rejects.toThrow("lost");
    const key = store.pendingBatch!.key;
    expect(store.pendingBatch!.request.account_ids).toEqual([
      "account-a",
      "account-b"
    ]);
    store.reset();
    setActivePinia(createPinia());
    store = useTaskStore();
    await store.restore();
    expect(store.pendingBatch!.key).toBe(key);
    vi.mocked(api.batchLogin).mockResolvedValueOnce(batchAccepted());
    await store.startBatch();
    expect(vi.mocked(api.batchLogin).mock.calls[1][1]).toBe(key);
    expect(store.pendingBatch).toBeNull();
    expect(store.loginBatch!.job_ids).toEqual(["login-0", "login-1"]);
  });

  it("coalesces double-clicks and does not replace an unresolved batch", async () => {
    const reply = deferred<ReturnType<typeof batchAccepted>>();
    vi.mocked(api.batchLogin).mockReturnValueOnce(reply.promise);
    const one = store.startBatch(input);
    const two = store.startBatch(input);
    expect(api.batchLogin).toHaveBeenCalledTimes(1);
    reply.reject(new ApiError("network_error", "offline"));
    await Promise.allSettled([one, two]);
    await expect(
      store.startBatch({ account_ids: ["different"], only_missing: true })
    ).rejects.toThrow("恢复");
    expect(api.batchLogin).toHaveBeenCalledTimes(1);
  });

  it("does not schedule jobs from a batch response after logout", async () => {
    const reply = deferred<ReturnType<typeof batchAccepted>>();
    vi.mocked(api.batchLogin).mockReturnValueOnce(reply.promise);
    const pending = store.startBatch(input);
    store.reset();
    clearSession();
    reply.resolve(batchAccepted());
    await expect(pending).rejects.toMatchObject({ code: "session_changed" });
    expect(store.loginBatch).toBeNull();
    expect(store.active).toHaveLength(0);
  });

  it("polls 251 login tasks in two requests and stops after completion", async () => {
    const accepted = batchAccepted(251);
    vi.mocked(api.batchLogin).mockResolvedValueOnce(accepted);
    vi.mocked(api.jobs).mockImplementation(
      async ({ ids, limit = 200 } = {}) => ({
        jobs: accepted.jobs
          .filter(job => ids?.split(",").includes(job.id))
          .map(job => ({ ...job, status: "succeeded" as const })),
        total: ids?.split(",").length || 0,
        limit,
        offset: 0
      })
    );
    await store.startBatch({
      account_ids: accepted.jobs.map(job => job.account_id),
      only_missing: true
    });
    await vi.advanceTimersByTimeAsync(1000);
    expect(api.jobs).toHaveBeenCalledTimes(2);
    expect(api.job).not.toHaveBeenCalled();
    expect(store.active).toHaveLength(0);
    expect(store.completedVersion).toBe(251);
    await vi.advanceTimersByTimeAsync(5000);
    expect(api.jobs).toHaveBeenCalledTimes(2);
  });

  it("restores completed batch results after a page reload without logging in again", async () => {
    vi.mocked(api.batchLogin).mockResolvedValueOnce(batchAccepted());
    await store.startBatch(input);
    store.reset();
    setActivePinia(createPinia());
    store = useTaskStore();
    vi.mocked(api.jobs).mockImplementation(
      async ({ ids, limit = 200 } = {}) => ({
        jobs: ids
          ? batchAccepted().jobs.map(job => ({
              ...job,
              status: "succeeded" as const
            }))
          : [],
        total: ids ? 2 : 0,
        limit,
        offset: 0
      })
    );
    await store.restore();
    expect(Object.values(store.jobs)).toHaveLength(2);
    expect(store.jobs["login-1"].status).toBe("succeeded");
    expect(api.batchLogin).toHaveBeenCalledTimes(1);
  });

  it("reads all queued history pages when more than 200 tasks are waiting", async () => {
    const queued = batchAccepted(251).jobs;
    vi.mocked(api.jobs).mockImplementation(
      async ({ status, offset = 0, limit = 200 } = {}) => ({
        jobs: status === "queued" ? queued.slice(offset, offset + limit) : [],
        total: status === "queued" ? queued.length : 0,
        limit,
        offset
      })
    );
    await store.restore();
    expect(store.active).toHaveLength(251);
    expect(api.jobs).toHaveBeenCalledTimes(3);
  });
});
