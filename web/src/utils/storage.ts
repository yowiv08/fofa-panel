// UI preferences remain available for this page if browser storage is blocked
// or full. Keep failed writes in memory so a stale disk value cannot replace them.
const memory = new Map<string, string | null>();
const pending = new Set<string>();
let cleared = false;

const storage = {
  getItem<T>(key: string): T | null {
    let value = memory.get(key) ?? null;
    if (!cleared && !pending.has(key)) {
      try {
        value = window.localStorage.getItem(key);
        memory.set(key, value);
      } catch {
        // Use the last value read or written by this page.
      }
    }
    try {
      return value === null ? null : JSON.parse(value);
    } catch {
      return null;
    }
  },
  setItem(key: string, value: unknown): void {
    const serialized = JSON.stringify(value);
    if (serialized === undefined) {
      storage.removeItem(key);
      return;
    }
    memory.set(key, serialized);
    pending.add(key);
    try {
      window.localStorage.setItem(key, serialized);
      pending.delete(key);
    } catch {
      // The current page can still use the updated preference.
    }
  },
  removeItem(key: string): void {
    memory.set(key, null);
    pending.add(key);
    try {
      window.localStorage.removeItem(key);
      pending.delete(key);
    } catch {
      // Keep the deletion in memory until the page is reloaded.
    }
  },
  clear(): void {
    memory.clear();
    pending.clear();
    cleared = true;
    try {
      window.localStorage.clear();
      cleared = false;
    } catch {
      // Do not restore old preferences if the browser refuses to clear them.
    }
  }
};

export const storageLocal = () => storage;
