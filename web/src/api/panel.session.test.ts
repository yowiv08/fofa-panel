// @vitest-environment jsdom
import { Blob as NodeBlob } from "node:buffer";
import { AxiosError, AxiosHeaders, type AxiosResponse } from "axios";
import {
  afterEach,
  beforeEach,
  describe,
  expect,
  it,
  vi,
  type MockInstance
} from "vitest";
import { getSession, saveSession } from "@/utils/session";
import {
  api,
  client,
  downloadExport,
  type PanelSession,
  type SearchRequest
} from "./panel";

const stored: PanelSession = {
  initialized: true,
  authenticated: true,
  user: { username: "admin" },
  expires_at: "2026-12-14T08:00:00Z"
};
const disconnected = vi.fn();
let requestSpy: MockInstance<typeof client.request>;

function response<T>(data: T, status = 200): AxiosResponse<T> {
  return {
    data,
    status,
    statusText: String(status),
    headers: {},
    config: { headers: new AxiosHeaders() }
  };
}
function httpError(status: number, data: unknown) {
  const result = response(data, status);
  return new AxiosError(
    "Mock HTTP failure",
    AxiosError.ERR_BAD_RESPONSE,
    result.config,
    undefined,
    result
  );
}
function errorBody(code: string, retryable = false) {
  return {
    error: { code, message: `后端错误：${code}`, retryable },
    request_id: "request-from-backend"
  };
}
function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((yes, no) => {
    resolve = yes;
    reject = no;
  });
  return { promise, resolve, reject };
}

beforeEach(() => {
  localStorage.clear();
  saveSession(stored);
  disconnected.mockClear();
  window.addEventListener("fofa:disconnected", disconnected);
  // jsdom 26 does not provide Blob.text(). All HTTP calls remain intercepted.
  vi.stubGlobal("Blob", NodeBlob);
  requestSpy = vi
    .spyOn(client, "request")
    .mockRejectedValue(new Error("Unconfigured mocked API request"));
});
afterEach(() => {
  window.removeEventListener("fofa:disconnected", disconnected);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  localStorage.clear();
  document.body.replaceChildren();
});

describe("same-origin cookie authentication", () => {
  it("sends the search idempotency key only for its request and never sends a Bearer token", async () => {
    const body: SearchRequest = {
      account_id: "account-1",
      query: 'domain="example.test"',
      fields: ["host", "port"],
      page: 1,
      size: 50,
      full: false
    };
    const accepted = {
      job: { id: "job-1", status: "queued" },
      reused: false,
      poll_after_ms: 1000
    };
    requestSpy
      .mockResolvedValueOnce(response(accepted, 202))
      .mockResolvedValueOnce(response({ query_threshold: 50 }));
    await expect(api.search(body, "search-attempt-1")).resolves.toEqual(
      accepted
    );
    await api.settings();
    expect(requestSpy).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({
        method: "POST",
        url: "/api/admin/search",
        data: body,
        withCredentials: true,
        headers: { "Idempotency-Key": "search-attempt-1" }
      })
    );
    expect(requestSpy).toHaveBeenNthCalledWith(
      2,
      expect.objectContaining({
        url: "/api/admin/settings",
        withCredentials: true,
        headers: {}
      })
    );
    expect(requestSpy).toHaveBeenCalledTimes(2);
  });

  it.each(["login", "setup"] as const)(
    "%s saves server identity without saving the submitted password",
    async method => {
      const credentials = {
        username: "admin",
        password: "synthetic-local-password"
      };
      requestSpy.mockResolvedValueOnce(
        response(stored, method === "setup" ? 201 : 200)
      );
      await expect(api[method](credentials)).resolves.toEqual(stored);
      expect(requestSpy).toHaveBeenCalledExactlyOnceWith(
        expect.objectContaining({
          method: "POST",
          url: `/api/admin/auth/${method}`,
          data: credentials,
          headers: {},
          withCredentials: true
        })
      );
      expect(getSession()).toEqual(stored);
      expect(localStorage.length).toBe(0);
      expect(JSON.stringify(getSession())).not.toContain(credentials.password);
    }
  );

  it("leaves the current session intact when credentials are rejected", async () => {
    requestSpy.mockRejectedValueOnce(
      httpError(401, errorBody("invalid_credentials"))
    );
    await expect(
      api.login({ username: "admin", password: "wrong-value" })
    ).rejects.toMatchObject({ code: "invalid_credentials", status: 401 });
    expect(getSession()).toEqual(stored);
    expect(disconnected).not.toHaveBeenCalled();
  });

  it("deduplicates simultaneous session bootstrap requests", async () => {
    const flight = deferred<AxiosResponse>();
    requestSpy.mockReturnValueOnce(flight.promise);
    const one = api.session();
    const two = api.session();
    flight.resolve(response(stored));
    expect(await one).toEqual(stored);
    expect(await two).toEqual(stored);
    expect(requestSpy).toHaveBeenCalledTimes(1);
  });

  it("does not let an old anonymous bootstrap replace a successful login", async () => {
    const flight = deferred<AxiosResponse>();
    requestSpy
      .mockReturnValueOnce(flight.promise)
      .mockResolvedValueOnce(response(stored));
    const bootstrap = api.session();
    await api.login({
      username: "admin",
      password: "synthetic-local-password"
    });
    flight.resolve(
      response({ initialized: true, authenticated: false, user: null })
    );
    expect(await bootstrap).toEqual(stored);
    expect(getSession()).toEqual(stored);
  });

  it("invalidates the local identity only after the server revokes the session", async () => {
    const flight = deferred<AxiosResponse>();
    requestSpy.mockReturnValueOnce(flight.promise);
    const pending = api.logout();
    expect(getSession().authenticated).toBe(true);
    flight.resolve(response(undefined, 204));
    await pending;
    expect(getSession().authenticated).toBe(false);
    expect(disconnected).toHaveBeenCalledTimes(1);
  });

  it("reports a failed logout without pretending the cookie has been revoked", async () => {
    requestSpy.mockRejectedValueOnce(
      new AxiosError("Offline", AxiosError.ERR_NETWORK)
    );
    await expect(api.logout()).rejects.toMatchObject({ code: "network_error" });
    expect(getSession()).toEqual(stored);
  });

  it("uses the replacement session after updating the administrator", async () => {
    const next = { ...stored, user: { username: "owner" } };
    requestSpy.mockResolvedValueOnce(response(next));
    await api.changeCredentials({
      username: "owner",
      password: "new-local-password",
      current_password: "old-local-password"
    });
    expect(getSession()).toEqual(next);
    expect(localStorage.length).toBe(0);
  });

  it("waits for a delayed credentials response before logging out with its replacement cookie", async () => {
    const changed = deferred<AxiosResponse>();
    const revoked = deferred<AxiosResponse>();
    requestSpy
      .mockReturnValueOnce(changed.promise)
      .mockReturnValueOnce(revoked.promise);
    const update = api.changeCredentials({
      username: "admin",
      password: "replacement-local-password",
      current_password: "old-local-password"
    });
    const logout = api.logout();
    await vi.waitFor(() => expect(requestSpy).toHaveBeenCalledTimes(1));
    expect(requestSpy.mock.calls[0][0].url).toBe("/api/admin/auth/credentials");
    expect(getSession().authenticated).toBe(true);
    changed.resolve(response(stored));
    await update;
    await vi.waitFor(() => expect(requestSpy).toHaveBeenCalledTimes(2));
    expect(requestSpy.mock.calls[1][0].url).toBe("/api/admin/auth/logout");
    revoked.resolve(response(undefined, 204));
    await logout;
    expect(getSession().authenticated).toBe(false);
    expect(disconnected).toHaveBeenCalledTimes(1);
  });

  it("still executes queued logout when the earlier credentials change is rejected", async () => {
    requestSpy
      .mockRejectedValueOnce(httpError(401, errorBody("invalid_credentials")))
      .mockResolvedValueOnce(response(undefined, 204));
    const rejected = expect(
      api.changeCredentials({
        username: "admin",
        password: "replacement-local-password",
        current_password: "incorrect-local-value"
      })
    ).rejects.toMatchObject({ code: "invalid_credentials" });
    const logout = api.logout();
    await rejected;
    await logout;
    expect(requestSpy).toHaveBeenCalledTimes(2);
    expect(getSession().authenticated).toBe(false);
  });

  it("notifies task consumers of a credentials replacement with identical username and expiry", async () => {
    const replaced = vi.fn();
    window.addEventListener("fofa:session-changed", replaced);
    try {
      requestSpy.mockResolvedValueOnce(response(stored));
      await api.changeCredentials({
        username: "admin",
        password: "replacement-local-password",
        current_password: "old-local-password"
      });
      expect(replaced).toHaveBeenCalledTimes(1);
    } finally {
      window.removeEventListener("fofa:session-changed", replaced);
    }
  });

  it("manages API tokens through the panel cookie without adopting them as login credentials", async () => {
    const token = {
      id: "token-1",
      name: "script",
      token: "fofa_synthetic-token",
      enabled: true,
      created_at: "2026-12-07T00:00:00Z",
      updated_at: "2026-12-07T00:00:00Z",
      last_used_at: null
    };
    requestSpy
      .mockResolvedValueOnce(response(token, 201))
      .mockResolvedValueOnce(response({ tokens: [token], total: 1 }))
      .mockResolvedValueOnce(response({ ...token, enabled: false }))
      .mockResolvedValueOnce(response(undefined, 204));
    expect(await api.createToken({ name: "script" })).toEqual(token);
    expect((await api.tokens()).tokens[0].token).toBe(token.token);
    expect((await api.patchToken(token.id, { enabled: false })).enabled).toBe(
      false
    );
    await api.deleteToken(token.id);
    for (const [config] of requestSpy.mock.calls) {
      expect(config.url).toMatch(/^\/api\/admin\/tokens/);
      expect(config.headers).not.toHaveProperty("Authorization");
    }
    expect(getSession()).toEqual(stored);
    expect(localStorage.length).toBe(0);
  });
});

describe("panel session invalidation", () => {
  it.each(["not_logged_in", "session_expired"])(
    "keeps the panel session on FOFA HTTP 401 %s",
    async code => {
      requestSpy.mockRejectedValueOnce(httpError(401, errorBody(code)));
      await expect(api.settings()).rejects.toMatchObject({
        name: "ApiError",
        code,
        status: 401,
        retryable: false,
        requestId: "request-from-backend"
      });
      expect(getSession()).toEqual(stored);
      expect(disconnected).not.toHaveBeenCalled();
    }
  );

  it("returns to anonymous state for the current panel's unauthorized response", async () => {
    requestSpy.mockRejectedValueOnce(httpError(401, errorBody("unauthorized")));
    await expect(api.accounts()).rejects.toMatchObject({
      code: "unauthorized",
      status: 401
    });
    expect(getSession()).toEqual({
      initialized: true,
      authenticated: false,
      user: null
    });
    expect(disconnected).toHaveBeenCalledTimes(1);
  });

  it("does not treat an unclassified HTTP 401 as an expired panel session", async () => {
    requestSpy.mockRejectedValueOnce(
      httpError(401, { message: "Unauthorized" })
    );
    await expect(api.settings()).rejects.toMatchObject({
      code: "http_error",
      status: 401
    });
    expect(getSession()).toEqual(stored);
  });

  it("ignores a stale unauthorized response after the same user logs in again", async () => {
    const flight = deferred<AxiosResponse>();
    requestSpy.mockReturnValueOnce(flight.promise);
    const pending = expect(api.settings()).rejects.toMatchObject({
      code: "unauthorized"
    });
    saveSession(stored);
    flight.reject(httpError(401, errorBody("unauthorized")));
    await pending;
    expect(getSession()).toEqual(stored);
    expect(disconnected).not.toHaveBeenCalled();
  });

  it("reports a network error as retryable without replaying requests", async () => {
    requestSpy.mockRejectedValueOnce(
      new AxiosError("Offline", AxiosError.ERR_NETWORK)
    );
    await expect(api.settings()).rejects.toMatchObject({
      code: "network_error",
      status: 0,
      retryable: true
    });
    expect(requestSpy).toHaveBeenCalledTimes(1);
    expect(getSession()).toEqual(stored);
  });

  it("does not replace non-HTTP programming errors", async () => {
    const failure = new TypeError("Unexpected application error");
    requestSpy.mockRejectedValueOnce(failure);
    await expect(api.settings()).rejects.toBe(failure);
  });
});

describe("cookie-authenticated Blob exports", () => {
  it.each([
    { code: "result_not_ready", status: 409, retryable: true, clears: false },
    { code: "session_expired", status: 401, retryable: false, clears: false },
    { code: "unauthorized", status: 401, retryable: false, clears: true }
  ])(
    "decodes a $code JSON error before applying the authentication policy",
    async ({ code, status, retryable, clears }) => {
      const blob = new Blob([JSON.stringify(errorBody(code, retryable))], {
        type: "application/json"
      });
      requestSpy.mockRejectedValueOnce(httpError(status, blob));
      await expect(downloadExport("job-1", "csv")).rejects.toMatchObject({
        name: "ApiError",
        code,
        status,
        retryable,
        requestId: "request-from-backend"
      });
      expect(getSession().authenticated).toBe(!clears);
      expect(disconnected).toHaveBeenCalledTimes(clears ? 1 : 0);
      expect(document.querySelector("a[download]")).toBeNull();
    }
  );

  it("reports a non-JSON gateway response without invalidating the session", async () => {
    requestSpy.mockRejectedValueOnce(
      httpError(502, new Blob(["<html>Bad gateway</html>"]))
    );
    await expect(downloadExport("job-1", "json")).rejects.toMatchObject({
      code: "http_error",
      status: 502,
      message: "请求返回 HTTP 502"
    });
    expect(getSession()).toEqual(stored);
  });

  it("checks the session generation after asynchronous Blob parsing", async () => {
    const blob = new Blob([JSON.stringify(errorBody("unauthorized"))]);
    const started = deferred<void>();
    const text = deferred<string>();
    vi.spyOn(blob, "text").mockImplementation(() => {
      started.resolve();
      return text.promise;
    });
    requestSpy.mockRejectedValueOnce(httpError(401, blob));
    const pending = expect(
      downloadExport("job-1", "csv")
    ).rejects.toMatchObject({ code: "unauthorized" });
    await started.promise;
    saveSession(stored);
    text.resolve(JSON.stringify(errorBody("unauthorized")));
    await pending;
    expect(getSession()).toEqual(stored);
    expect(disconnected).not.toHaveBeenCalled();
  });

  it.each(["csv", "json"] as const)(
    "downloads %s with the cookie and releases the Blob URL",
    async format => {
      vi.useFakeTimers();
      const blob = new Blob(["exported content"]);
      const objectURL = "blob:http://localhost/mock-export";
      const createObjectURL = vi.fn(() => objectURL);
      const revokeObjectURL = vi.fn();
      vi.stubGlobal(
        "URL",
        class extends URL {
          static createObjectURL = createObjectURL;
          static revokeObjectURL = revokeObjectURL;
        }
      );
      const click = vi
        .spyOn(HTMLAnchorElement.prototype, "click")
        .mockImplementation(function (this: HTMLAnchorElement) {
          expect(this.href).toBe(objectURL);
          expect(this.download).toBe(`fofa_job-1.${format}`);
          expect(document.body.contains(this)).toBe(true);
        });
      requestSpy.mockResolvedValueOnce(response(blob));
      await downloadExport("job-1", format);
      expect(requestSpy).toHaveBeenCalledExactlyOnceWith(
        expect.objectContaining({
          method: "GET",
          url: "/api/admin/jobs/job-1/export",
          params: { format },
          responseType: "blob",
          timeout: 60000,
          withCredentials: true,
          headers: {}
        })
      );
      expect(createObjectURL).toHaveBeenCalledExactlyOnceWith(blob);
      expect(click).toHaveBeenCalledTimes(1);
      expect(document.querySelector("a[download]")).toBeNull();
      expect(revokeObjectURL).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1000);
      expect(revokeObjectURL).toHaveBeenCalledExactlyOnceWith(objectURL);
    }
  );
});
