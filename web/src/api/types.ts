// Local application contracts shared by the pages and the HTTP client.
// Keep these in sync with internal/; no API-document endpoint is required.
export interface PanelUser {
  username: string;
}

export interface PanelSession {
  initialized: boolean;
  authenticated: boolean;
  user: PanelUser | null;
  expires_at?: string;
}

export interface PanelCredentials {
  username: string;
  password: string;
}

export interface CredentialsChange extends PanelCredentials {
  current_password: string;
}

export interface APIToken {
  id: string;
  name: string;
  token: string;
  enabled: boolean;
  created_at: string;
  updated_at: string;
  last_used_at?: string | null;
  expires_at: string | null;
  request_limit: number;
  data_limit: number;
  used_requests: number;
  used_data: number;
  reserved_data: number;
  pending_requests: number;
  remaining_requests: number | null;
  remaining_data: number | null;
  status:
    | "active"
    | "disabled"
    | "expired"
    | "request_exhausted"
    | "data_exhausted";
}

export interface APITokenCreate {
  name: string;
  expires_at?: string;
  request_limit?: number;
  data_limit?: number;
}

export interface APITokenPatch extends Partial<APITokenCreate> {
  enabled?: boolean;
}

export interface ErrorDetail {
  http_status: number;
  code: string;
  message: string;
  retryable: boolean;
}

export interface Quota {
  free_num: number;
  available: number;
  usage: Record<string, number | null>;
  limits: Record<string, number | null>;
  remaining: Record<string, number | null>;
  fields: { field: string; have_perm?: boolean | null }[];
  checked_at: string;
}

export interface Account {
  id: string;
  name: string;
  email: string;
  password: string;
  enabled: boolean;
  quota_disabled?: boolean;
  password_configured?: boolean;
  logged_in: boolean;
  access_token: string;
  refresh_token: string;
  login_at?: string;
  user_info?: Record<string, unknown> | null;
  quota?: Quota | null;
  last_error?: string;
  created_at?: string;
  updated_at?: string;
}

export interface AccountCreate {
  name?: string;
  email?: string;
  password?: string;
  access_token?: string;
  refresh_token?: string;
  enabled?: boolean;
}
export type AccountPatch = Partial<AccountCreate>;

export interface AccountImportResult {
  created: number;
  matched: number;
  with_session?: number;
  account_ids: string[];
  login_account_ids?: string[];
}

export interface AccountLoginInput {
  turnstile_token?: string;
  access_token?: string;
  refresh_token?: string;
}

export interface CaptchaAPIConfig {
  url: string;
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
  response_field: string;
  headers: Record<string, string>;
  body: string;
  timeout_seconds: number;
}
export interface SettingsPatch {
  max_concurrent_tasks?: number;
  query_threshold?: number;
  max_page_size?: number;
  same_origin_only?: boolean;
  captcha_provider?: "yescaptcha" | "custom";
  captcha_api?: CaptchaAPIConfig;
  yescaptcha_key?: string;
  yescaptcha_endpoint?: "international" | "domestic";
  proxy_url?: string;
  download_origins?: string[];
}

export interface DatabaseMigrationStep {
  id: string;
  title: string;
  description: string;
}

export interface DatabaseMigrationStatus {
  current_version: number;
  target_version: number;
  needs_migration: boolean;
  pending_steps: DatabaseMigrationStep[];
}

export interface DatabaseMigrationResult extends DatabaseMigrationStatus {
  migrated: boolean;
  previous_version: number;
  applied_steps: DatabaseMigrationStep[];
}

export interface Settings extends SettingsPatch {
  captcha_configured?: boolean;
  yescaptcha_configured?: boolean;
  database?: DatabaseMigrationStatus;
}

export interface SearchRequest {
  account_id: string;
  query: string;
  fields?: string[];
  page: number;
  size: number;
  full: boolean;
}

export interface PoolSummary {
  accounts: number;
  enabled_accounts: number;
  logged_in_accounts: number;
  available_accounts: number;
  remaining_queries: number | null;
  remaining_data: number | null;
  checked_at: string | null;
}

export interface SearchResult {
  account_id: string;
  query: string;
  fields: string[];
  page: number;
  size: number;
  total: number;
  returned: number;
  mode: "direct" | "download";
  full: boolean;
  results: unknown[][];
  reused_download: boolean;
  download_id?: string;
  created_at: string;
  quota?: Quota;
  warnings?: string[];
}

export interface Download {
  name?: string;
  signature?: string;
  task_id?: string;
  state?: "submitting" | "submitted" | "ready" | "failed";
  link?: string;
  fields?: string[];
  limit?: number;
  total?: number;
  created_at?: string;
  expires_at?: string;
  error?: string;
}

export interface Job {
  id: string;
  kind: "login" | "quota" | "search";
  account_id: string;
  status: "queued" | "running" | "succeeded" | "failed" | "cancelled";
  stage: string;
  message: string;
  created_at: string;
  updated_at: string;
  finished_at?: string | null;
  error?: ErrorDetail | null;
  result?: Record<string, unknown> | null;
}

export interface JobAccepted {
  job: Job;
  reused: boolean;
  poll_after_ms: number;
}

export interface BatchLoginInput {
  account_ids: string[];
  only_missing: boolean;
}

export interface BatchLoginSkipped {
  account_id: string;
  reason: string;
}

export interface BatchLoginAccepted {
  id: string;
  jobs: Job[];
  skipped: BatchLoginSkipped[];
  reused: boolean;
  poll_after_ms: number;
}
