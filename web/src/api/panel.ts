import axios, { type AxiosRequestConfig } from "axios";
import { downloadBlob } from "@/utils/download";
import {
  clearSession,
  getSession,
  isSessionLoaded,
  saveSession,
  sessionGeneration
} from "@/utils/session";
import type {
  Account,
  AccountCreate,
  AccountImportResult,
  AccountLoginInput,
  AccountPatch,
  APIToken,
  APITokenCreate,
  APITokenPatch,
  BatchLoginAccepted,
  BatchLoginInput,
  CredentialsChange,
  DatabaseMigrationResult,
  DatabaseMigrationStatus,
  Download,
  Job,
  JobAccepted,
  PanelCredentials,
  PanelSession,
  PoolSummary,
  SearchRequest,
  SearchResult,
  Settings,
  SettingsPatch
} from "./types";
export type * from "./types";

export class ApiError extends Error {
  constructor(
    public code: string,
    message: string,
    public status = 0,
    public retryable = false,
    public requestId = ""
  ) {
    super(message);
    this.name = "ApiError";
  }
}

export const client = axios.create({ timeout: 20000 });

async function request<T>(
  method: string,
  path: string,
  body?: unknown,
  config: AxiosRequestConfig = {},
  invalidate = true
): Promise<T> {
  const generation = sessionGeneration();
  try {
    const response = await client.request<T>({
      ...config,
      method,
      url: `/api/admin${path}`,
      data: body,
      withCredentials: true,
      headers: { ...config.headers }
    });
    return response.data;
  } catch (error) {
    if (axios.isAxiosError(error)) {
      let data = error.response?.data;
      if (data instanceof Blob) {
        try {
          data = JSON.parse(await data.text());
        } catch {
          data = null;
        }
      }
      const detail = data?.error;
      // FOFA not_logged_in/session_expired can also be HTTP 401. Only the panel's
      // unauthorized code invalidates this panel session. A late response from
      // before a new login must never log out the newly authenticated user.
      if (
        invalidate &&
        detail?.code === "unauthorized" &&
        sessionGeneration() === generation
      )
        clearSession();
      throw new ApiError(
        detail?.code || (error.response ? "http_error" : "network_error"),
        detail?.message ||
          (error.response
            ? `请求返回 HTTP ${error.response.status}`
            : "无法连接面板服务，请检查服务是否运行及网络连接"),
        error.response?.status || 0,
        detail?.retryable ?? !error.response,
        data?.request_id || ""
      );
    }
    throw error;
  }
}

let sessionFlight: Promise<Readonly<PanelSession>> | undefined;
function loadSession(): Promise<Readonly<PanelSession>> {
  if (sessionFlight) return sessionFlight;
  const generation = sessionGeneration();
  const pending = request<PanelSession>(
    "GET",
    "/auth/session",
    undefined,
    {},
    false
  ).then(value => {
    if (sessionGeneration() === generation) saveSession(value);
    return getSession();
  });
  sessionFlight = pending.finally(() => {
    sessionFlight = undefined;
  });
  return sessionFlight;
}

export const ensureSession = () =>
  isSessionLoaded() ? Promise.resolve(getSession()) : loadSession();

// Set-Cookie is applied by the browser before the response reaches this code.
// Serialize authentication changes so logout revokes the cookie produced by
// an earlier credentials update, even when its HTTP response is delayed.
let authMutations: Promise<void> = Promise.resolve();
function changeSession<T>(operation: () => Promise<T>): Promise<T> {
  const pending = authMutations.then(operation);
  authMutations = pending.then(
    () => undefined,
    () => undefined
  );
  return pending;
}

function authenticate(path: "login" | "setup", body: PanelCredentials) {
  return changeSession(async () => {
    const value = await request<PanelSession>(
      "POST",
      `/auth/${path}`,
      body,
      {},
      false
    );
    saveSession(value, { replaced: true });
    return value;
  });
}

export interface JobPage {
  jobs: Job[];
  total: number;
  limit: number;
  offset: number;
}
export const api = {
  session: loadSession,
  login: (body: PanelCredentials) => authenticate("login", body),
  setup: (body: PanelCredentials) => authenticate("setup", body),
  logout: () =>
    changeSession(async () => {
      await request<void>("POST", "/auth/logout", {});
      clearSession();
    }),
  changeCredentials: (body: CredentialsChange) =>
    changeSession(async () => {
      const value = await request<PanelSession>(
        "PATCH",
        "/auth/credentials",
        body
      );
      saveSession(value, { replaced: true });
      return value;
    }),
  tokens: () =>
    request<{ tokens: APIToken[]; total: number }>("GET", "/tokens"),
  createToken: (body: APITokenCreate) =>
    request<APIToken>("POST", "/tokens", body),
  patchToken: (id: string, body: APITokenPatch) =>
    request<APIToken>("PATCH", `/tokens/${id}`, body),
  resetTokenUsage: (id: string) =>
    request<APIToken>("POST", `/tokens/${id}/reset-usage`, {}),
  deleteToken: (id: string) => request<void>("DELETE", `/tokens/${id}`),
  accounts: () =>
    request<{ accounts: Account[]; total: number }>("GET", "/accounts"),
  pool: () => request<PoolSummary>("GET", "/pool"),
  account: (id: string) => request<Account>("GET", `/accounts/${id}`),
  createAccount: (body: AccountCreate) =>
    request<Account>("POST", "/accounts", body),
  patchAccount: (id: string, body: AccountPatch) =>
    request<Account>("PATCH", `/accounts/${id}`, body),
  deleteAccount: (id: string) => request<void>("DELETE", `/accounts/${id}`),
  clearSession: (id: string) =>
    request<Account>("DELETE", `/accounts/${id}/session`),
  importAccounts: (text: string) =>
    request<AccountImportResult>("POST", "/accounts/import", { text }),
  batchLogin: (body: BatchLoginInput, key: string) =>
    request<BatchLoginAccepted>("POST", "/accounts/batch-login", body, {
      headers: { "Idempotency-Key": key }
    }),
  downloads: (id: string) =>
    request<{ downloads: Download[] }>("GET", `/accounts/${id}/downloads`),
  settings: () => request<Settings>("GET", "/settings"),
  patchSettings: (body: SettingsPatch) =>
    request<Settings>("PATCH", "/settings", body),
  databaseMigration: () =>
    request<DatabaseMigrationStatus>("GET", "/database/migration"),
  migrateDatabase: () =>
    request<DatabaseMigrationResult>("POST", "/database/migrate", {}),
  startAccountJob: (
    id: string,
    kind: "login" | "quota",
    input?: string | AccountLoginInput
  ) =>
    request<JobAccepted>(
      "POST",
      `/accounts/${id}/${kind}`,
      typeof input === "string"
        ? input
          ? { turnstile_token: input }
          : {}
        : input || {}
    ),
  search: (body: SearchRequest, key: string) =>
    request<JobAccepted>("POST", "/search", body, {
      headers: { "Idempotency-Key": key }
    }),
  jobs: (
    params: {
      ids?: string;
      account_id?: string;
      status?: string;
      limit?: number;
      offset?: number;
    } = {}
  ) => request<JobPage>("GET", "/jobs", undefined, { params }),
  job: (id: string) => request<Job>("GET", `/jobs/${id}`),
  result: (id: string) => request<SearchResult>("GET", `/jobs/${id}/result`),
  cancelJob: (id: string) =>
    request<{ job: Job; cancel_requested: boolean }>(
      "POST",
      `/jobs/${id}/cancel`,
      {}
    ),
  cancelJobs: (ids: string[]) =>
    request<{ jobs: Job[] }>("POST", "/jobs/cancel", { ids }),
  deleteJob: (id: string) => request<void>("DELETE", `/jobs/${id}`)
};

export async function downloadExport(id: string, format: "csv" | "json") {
  const blob = await request<Blob>("GET", `/jobs/${id}/export`, undefined, {
    params: { format },
    responseType: "blob",
    timeout: 60000
  });
  downloadBlob(blob, `fofa_${id}.${format}`);
}
