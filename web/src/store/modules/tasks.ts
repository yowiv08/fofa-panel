import { computed, ref } from "vue";
import { defineStore } from "pinia";
import {
  api,
  ApiError,
  type AccountLoginInput,
  type Job,
  type SearchRequest,
  type JobAccepted,
  type BatchLoginInput,
  type BatchLoginAccepted,
  type BatchLoginSkipped
} from "@/api/panel";
import { sessionScope, getSession } from "@/utils/session";
import { terminal } from "@/utils/panel";
import { createRequestKey } from "@/utils/requestKey";

type SavedSubmission = { request: SearchRequest; key: string };
type SavedBatch = { request: BatchLoginInput; key: string };
type LoginBatch = {
  id: string;
  job_ids: string[];
  skipped: BatchLoginSkipped[];
};
const defaultFields = [
  "host",
  "ip",
  "port",
  "title",
  "domain",
  "country",
  "city",
  "protocol"
];

// Make plain, consistently ordered data from either a Vue form or saved JSON.
// Field order is significant to both result columns and the backend fingerprint.
function normalizeRequest(request: SearchRequest): SearchRequest {
  return {
    account_id: request.account_id,
    query: request.query.trim(),
    fields: request.fields?.length
      ? request.fields.map(field => field.trim())
      : defaultFields.slice(),
    page: request.page || 1,
    size: request.size || 50,
    full: Boolean(request.full)
  };
}

export const useTaskStore = defineStore("fofa-tasks", () => {
  const jobs = ref<Record<string, Job>>({});
  const completedVersion = ref(0);
  const pollingError = ref("");
  const requests = ref<Record<string, SearchRequest>>({});
  const submissions = ref<Record<string, SavedSubmission>>({});
  const pending = computed(() => Object.values(submissions.value)[0] || null);
  const pendingCount = computed(() => Object.keys(submissions.value).length);
  const loginBatch = ref<LoginBatch | null>(null);
  const pendingBatch = ref<SavedBatch | null>(null);
  let pollTimer: ReturnType<typeof setTimeout> | undefined;
  let batchFlight: Promise<BatchLoginAccepted> | undefined;
  const searchFlights = new Map<string, Promise<Job>>();
  let epoch = 0;
  let restoredScope = "";
  let restorePromise: Promise<void> | null = null;
  const active = computed(() =>
    Object.values(jobs.value).filter(job => !terminal(job))
  );
  const busy = (accountId: string) =>
    active.value.some(job => job.account_id === accountId);
  const storageKey = () => `fofa-panel.tasks:${sessionScope()}`;

  function readSaved() {
    try {
      const saved = JSON.parse(localStorage.getItem(storageKey()) || "{}");
      requests.value = saved.requests || {};
      submissions.value = saved.submissions || {};
      loginBatch.value = saved.loginBatch || null;
      pendingBatch.value = saved.pendingBatch || null;
      if (saved.pending?.request && saved.pending.key) {
        const request = normalizeRequest(saved.pending.request);
        submissions.value[JSON.stringify(request)] = {
          request,
          key: saved.pending.key
        };
      }
    } catch {
      requests.value = {};
      submissions.value = {};
      loginBatch.value = null;
      pendingBatch.value = null;
    }
  }
  function persist() {
    try {
      localStorage.setItem(
        storageKey(),
        JSON.stringify({
          requests: requests.value,
          submissions: submissions.value,
          loginBatch: loginBatch.value,
          pendingBatch: pendingBatch.value
        })
      );
    } catch {
      pollingError.value =
        "浏览器存储空间不足，查询参数暂时无法保存；后台任务仍会继续";
    }
  }
  function reconcileLoginBatch(missingIDs: string[] = []) {
    const batch = loginBatch.value;
    if (!batch) return;
    const missing = new Set(missingIDs);
    const ids = batch.job_ids.filter(id => !missing.has(id));
    // Unloaded jobs may still be running, especially during a paginated restore.
    const finished = ids.every(
      id => jobs.value[id] && terminal(jobs.value[id])
    );
    if (finished) loginBatch.value = null;
    else if (ids.length !== batch.job_ids.length) batch.job_ids = ids;
    else return;
    persist();
  }
  function remember(job: Job, delay = 1000) {
    const previous = jobs.value[job.id];
    // List responses can arrive after a poll that already reached a final state.
    if (previous && terminal(previous) && !terminal(job)) return previous;
    jobs.value[job.id] = job;
    if (terminal(job)) {
      if (previous && !terminal(previous)) completedVersion.value++;
      if (!active.value.length && pollTimer) {
        clearTimeout(pollTimer);
        pollTimer = undefined;
      }
      reconcileLoginBatch();
    } else schedule(delay);
    return job;
  }
  function schedule(delay: number) {
    if (pollTimer) return;
    const runEpoch = epoch;
    const timer = setTimeout(
      async () => {
        if (!getSession().authenticated || runEpoch !== epoch) {
          if (pollTimer === timer) pollTimer = undefined;
          return;
        }
        const ids = active.value.map(job => job.id);
        try {
          // One polling loop per panel; a batch of accounts must not issue a
          // separate HTTP request per job every second.
          if (ids.length === 1) {
            const job = await api.job(ids[0]);
            if (runEpoch !== epoch || pollTimer !== timer) return;
            remember(job);
          } else {
            for (let offset = 0; offset < ids.length; offset += 200) {
              const group = ids.slice(offset, offset + 200);
              const result = await api.jobs({
                ids: group.join(","),
                limit: 200
              });
              if (runEpoch !== epoch || pollTimer !== timer) return;
              const found = new Set(result.jobs.map(job => job.id));
              const missing = group.filter(id => !found.has(id));
              missing.forEach(id => delete jobs.value[id]);
              result.jobs.forEach(job => remember(job));
              reconcileLoginBatch(missing);
            }
          }
          pollingError.value = "";
        } catch (error) {
          if (runEpoch !== epoch || pollTimer !== timer) return;
          pollingError.value =
            error instanceof Error ? error.message : "任务状态读取失败";
          if (
            error instanceof ApiError &&
            error.code === "job_not_found" &&
            ids.length === 1
          ) {
            delete jobs.value[ids[0]];
            reconcileLoginBatch(ids);
          }
        } finally {
          if (runEpoch === epoch && (pollTimer === timer || !pollTimer)) {
            pollTimer = undefined;
            if (active.value.length && getSession().authenticated)
              schedule(document.hidden || pollingError.value ? 5000 : 1000);
          }
        }
      },
      Math.max(500, delay)
    );
    pollTimer = timer;
  }
  function accept(value: JobAccepted) {
    remember(value.job, value.poll_after_ms);
    return value.job;
  }
  function assertCurrent(runEpoch: number) {
    if (runEpoch !== epoch)
      throw new ApiError("session_changed", "登录状态已变化，请重新读取任务");
  }
  async function load(id: string) {
    const runEpoch = epoch;
    const job = await api.job(id);
    assertCurrent(runEpoch);
    return remember(job);
  }
  async function startAccount(
    kind: "login" | "quota",
    accountId: string,
    input?: string | AccountLoginInput
  ) {
    const runEpoch = epoch;
    const accepted = await api.startAccountJob(accountId, kind, input);
    assertCurrent(runEpoch);
    return accept(accepted);
  }

  function startBatch(input?: BatchLoginInput): Promise<BatchLoginAccepted> {
    if (batchFlight) return batchFlight;
    const request = input
      ? {
          account_ids: [...new Set(input.account_ids)].sort(),
          only_missing: input.only_missing
        }
      : pendingBatch.value?.request;
    if (!request) return Promise.reject(new Error("没有待恢复的批量登录"));
    if (
      pendingBatch.value &&
      JSON.stringify(pendingBatch.value.request) !== JSON.stringify(request)
    )
      return Promise.reject(new Error("请先恢复上一次批量登录提交"));
    if (!pendingBatch.value) {
      pendingBatch.value = { request, key: createRequestKey() };
      persist();
    }
    const submission = pendingBatch.value;
    const runEpoch = epoch;
    batchFlight = (async () => {
      try {
        const accepted = await api.batchLogin(
          submission.request,
          submission.key
        );
        assertCurrent(runEpoch);
        loginBatch.value = {
          id: accepted.id,
          job_ids: accepted.jobs.map(job => job.id),
          skipped: accepted.skipped
        };
        pendingBatch.value = null;
        persist();
        accepted.jobs.forEach(job => remember(job, accepted.poll_after_ms));
        reconcileLoginBatch();
        return accepted;
      } catch (error) {
        if (
          runEpoch === epoch &&
          error instanceof ApiError &&
          error.status >= 400 &&
          error.status < 500 &&
          ![408, 429].includes(error.status)
        ) {
          pendingBatch.value = null;
          persist();
        }
        throw error;
      } finally {
        if (runEpoch === epoch) batchFlight = undefined;
      }
    })();
    return batchFlight;
  }
  function submitSearch(input: SearchRequest): Promise<Job> {
    const request = normalizeRequest(input);
    const fingerprint = JSON.stringify(request);
    if (searchFlights.has(fingerprint)) return searchFlights.get(fingerprint)!;
    // Preserve the key BEFORE POST. An ambiguous network failure can safely
    // resume this exact submission even after refreshing the browser. Separate
    // accounts/queries must not overwrite each other's unresolved submission.
    if (!submissions.value[fingerprint]) {
      submissions.value[fingerprint] = { request, key: createRequestKey() };
      persist();
    }
    const submission = submissions.value[fingerprint];
    const runEpoch = epoch;
    const flight = (async () => {
      try {
        const accepted = await api.search(submission.request, submission.key);
        assertCurrent(runEpoch);
        requests.value[accepted.job.id] = submission.request;
        requests.value = Object.fromEntries(
          Object.entries(requests.value).slice(-100)
        );
        delete submissions.value[fingerprint];
        persist();
        return accept(accepted);
      } catch (error) {
        // A definite rejection created no usable job. A later manual retry may
        // follow an account/settings edit and therefore needs a fresh key.
        if (
          runEpoch === epoch &&
          error instanceof ApiError &&
          error.status >= 400 &&
          error.status < 500 &&
          ![408, 429].includes(error.status)
        ) {
          delete submissions.value[fingerprint];
          persist();
        }
        throw error;
      } finally {
        if (runEpoch === epoch) searchFlights.delete(fingerprint);
      }
    })();
    searchFlights.set(fingerprint, flight);
    return flight;
  }
  async function cancel(id: string) {
    const runEpoch = epoch;
    const { job } = await api.cancelJob(id);
    assertCurrent(runEpoch);
    return remember(job);
  }
  async function cancelMany(ids: string[]) {
    const runEpoch = epoch;
    const result = await api.cancelJobs(ids);
    assertCurrent(runEpoch);
    result.jobs.forEach(job => remember(job));
  }
  function forget(id: string) {
    delete jobs.value[id];
    delete requests.value[id];
    reconcileLoginBatch([id]);
    persist();
  }
  function reset() {
    epoch++;
    clearTimeout(pollTimer);
    pollTimer = undefined;
    batchFlight = undefined;
    searchFlights.clear();
    jobs.value = {};
    requests.value = {};
    submissions.value = {};
    loginBatch.value = null;
    pendingBatch.value = null;
    pollingError.value = "";
    restoredScope = "";
    restorePromise = null;
  }
  async function restore() {
    if (!getSession().authenticated) return;
    if (restoredScope === sessionScope()) return;
    if (restorePromise) return restorePromise;
    const runEpoch = epoch;
    // A page can submit before the initial history read completes.
    if (
      !Object.keys(requests.value).length &&
      !pendingCount.value &&
      !loginBatch.value &&
      !pendingBatch.value
    )
      readSaved();
    restorePromise = (async () => {
      const readActive = async (status: string) => {
        let offset = 0;
        const items: Job[] = [];
        while (true) {
          const result = await api.jobs({
            status,
            limit: 200,
            ...(offset ? { offset } : {})
          });
          if (runEpoch !== epoch) return [];
          items.push(...result.jobs);
          offset += result.jobs.length;
          if (!result.jobs.length || offset >= result.total) return items;
        }
      };
      const pages = await Promise.all([
        readActive("queued"),
        readActive("running")
      ]);
      if (runEpoch !== epoch) return;
      pages.flat().forEach(job => remember(job));
      const batch = loginBatch.value;
      const ids = batch?.job_ids || [];
      for (let offset = 0; offset < ids.length; offset += 200) {
        const group = ids.slice(offset, offset + 200);
        const result = await api.jobs({
          ids: group.join(","),
          limit: 200
        });
        if (runEpoch !== epoch) return;
        result.jobs.forEach(job => remember(job));
        if (loginBatch.value === batch) {
          const found = new Set(result.jobs.map(job => job.id));
          const missing = group.filter(id => !found.has(id));
          missing.forEach(id => delete jobs.value[id]);
          reconcileLoginBatch(missing);
        }
      }
      if (loginBatch.value === batch) reconcileLoginBatch();
      restoredScope = sessionScope();
    })();
    try {
      await restorePromise;
    } finally {
      if (runEpoch === epoch) restorePromise = null;
    }
  }
  return {
    jobs,
    requests,
    pending,
    pendingCount,
    active,
    busy,
    pollingError,
    completedVersion,
    remember,
    load,
    startAccount,
    startBatch,
    loginBatch,
    pendingBatch,
    submitSearch,
    cancel,
    cancelMany,
    forget,
    restore,
    reset
  };
});
