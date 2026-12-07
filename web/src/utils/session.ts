import type { PanelSession } from "@/api/types";

let current: PanelSession = {
  initialized: false,
  authenticated: false,
  user: null
};
let loaded = false;
let generation = 0;

// Authentication lives in an HttpOnly server cookie. Browser storage contains
// only UI preferences and recoverable search submissions, never credentials.
export const getSession = (): Readonly<PanelSession> => current;
export const isSessionLoaded = () => loaded;
export const sessionGeneration = () => generation;
export const sessionScope = () => location.origin;

export function discardLegacyConnection() {
  try {
    localStorage.removeItem("fofa-panel.connection");
  } catch {
    // Cookie login also works when localStorage is unavailable.
  }
}

export function saveSession(
  value: PanelSession,
  { replaced = false }: { replaced?: boolean } = {}
) {
  const previous = current;
  current = {
    initialized: value.initialized,
    authenticated: value.authenticated,
    user: value.authenticated && value.user ? { ...value.user } : null,
    ...(value.authenticated && value.expires_at
      ? { expires_at: value.expires_at }
      : {})
  };
  loaded = true;
  generation++;
  discardLegacyConnection();
  if (current.authenticated) {
    if (
      replaced ||
      !previous.authenticated ||
      previous.user?.username !== current.user?.username ||
      previous.expires_at !== current.expires_at
    )
      window.dispatchEvent(new Event("fofa:session-changed"));
  } else if (previous.authenticated) {
    window.dispatchEvent(new Event("fofa:disconnected"));
  }
}

export function clearSession() {
  saveSession({
    initialized: current.initialized,
    authenticated: false,
    user: null
  });
}
