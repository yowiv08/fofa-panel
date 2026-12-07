import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  clearSession,
  discardLegacyConnection,
  getSession,
  isSessionLoaded,
  saveSession,
  sessionGeneration,
  sessionScope
} from "./session";

const signedIn = {
  initialized: true,
  authenticated: true,
  user: { username: "admin" },
  expires_at: "2026-12-14T08:00:00Z"
};
const changed = vi.fn();
const disconnected = vi.fn(() => getSession());

beforeEach(() => {
  clearSession();
  localStorage.clear();
  changed.mockClear();
  disconnected.mockClear();
  window.addEventListener("fofa:session-changed", changed);
  window.addEventListener("fofa:disconnected", disconnected);
});
afterEach(() => {
  window.removeEventListener("fofa:session-changed", changed);
  window.removeEventListener("fofa:disconnected", disconnected);
  vi.restoreAllMocks();
});

describe("server-backed panel session", () => {
  it("uses the server identity without storing credentials in browser storage", () => {
    saveSession(signedIn);
    expect(getSession()).toEqual(signedIn);
    expect(isSessionLoaded()).toBe(true);
    expect(changed).toHaveBeenCalledTimes(1);
    expect(localStorage.length).toBe(0);
    expect(document.cookie).toBe("");
  });

  it("clears expired identity before notifying consumers", () => {
    saveSession(signedIn);
    clearSession();
    expect(getSession()).toEqual({
      initialized: true,
      authenticated: false,
      user: null
    });
    expect(disconnected).toHaveBeenCalledTimes(1);
    expect(disconnected.mock.results[0].value.authenticated).toBe(false);
    expect(disconnected.mock.results[0].value).not.toHaveProperty("expires_at");
  });

  it("does not restart task polling for identical session reads", () => {
    saveSession(signedIn);
    const version = sessionGeneration();
    saveSession(signedIn);
    expect(changed).toHaveBeenCalledTimes(1);
    expect(sessionGeneration()).toBeGreaterThan(version);
    saveSession({ ...signedIn, expires_at: "2026-12-15T08:00:00Z" });
    expect(changed).toHaveBeenCalledTimes(2);
  });

  it("announces a replaced cookie even when username and second-precision expiry are unchanged", () => {
    saveSession(signedIn);
    changed.mockClear();
    saveSession(signedIn, { replaced: true });
    expect(changed).toHaveBeenCalledTimes(1);
    expect(getSession()).toEqual(signedIn);
  });

  it("retains UI preferences while removing obsolete static-token credentials", () => {
    localStorage.setItem(
      "fofa-panel.connection",
      JSON.stringify({ token: "old-token" })
    );
    localStorage.setItem("fofa-panel.search:origin", "saved query");
    discardLegacyConnection();
    expect(localStorage.getItem("fofa-panel.connection")).toBeNull();
    expect(localStorage.getItem("fofa-panel.search:origin")).toBe(
      "saved query"
    );
    expect(getSession().authenticated).toBe(false);
  });

  it("still logs in when the browser has disabled localStorage", () => {
    vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
      throw new DOMException("Storage disabled", "SecurityError");
    });
    expect(() => saveSession(signedIn)).not.toThrow();
    expect(getSession().authenticated).toBe(true);
  });

  it("keeps persisted task recovery scoped to the current site", () => {
    expect(sessionScope()).toBe(location.origin);
    saveSession(signedIn);
    expect(sessionScope()).toBe(location.origin);
  });
});
