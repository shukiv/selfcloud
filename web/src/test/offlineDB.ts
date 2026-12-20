// SPDX-License-Identifier: AGPL-3.0-or-later

// A small request-level stand-in for the three stores. The Chrome section checks real IDB
// transactions, structured cloning, Blob reads and cooperation with the worker.
type Key = string | [string, number];
type Bounds = { lower: [string, number]; upper: [string, number] };
export const ranges = { bound: (lower: Key, upper: Key) => ({ lower, upper }) };

function request<T>(result: T) {
  const req = { result, onsuccess: () => {} };
  queueMicrotask(() => req.onsuccess());
  return req;
}

class Store {
  data = new Map<string, unknown>();
  reads: Key[] = [];
  get(key: Key) {
    this.reads.push(key);
    return request(this.data.get(JSON.stringify(key)));
  }
  getAll() { return request([...this.data.values()]); }
  put(value: unknown, key: Key) {
    this.data.set(JSON.stringify(key), value);
    return request(key);
  }
  clear() { this.data.clear(); }
  inRange({ lower, upper }: Bounds) {
    return [...this.data.keys()].filter(key => {
      const [id, n] = JSON.parse(key);
      return id === lower[0] && n >= lower[1] && n <= upper[1];
    });
  }
  count(range: Bounds) { return request(this.inRange(range).length); }
  delete(key: Key | Bounds) {
    if (typeof key === "object" && "lower" in key) {
      for (const k of this.inRange(key)) this.data.delete(k);
    } else this.data.delete(JSON.stringify(key));
    return request(undefined);
  }
}

export function memoryDB() {
  const stores = { meta: new Store(), files: new Store(), chunks: new Store() };
  const db = {
    close() {},
    transaction() {
      const tx = { objectStore: (key: keyof typeof stores) => stores[key], oncomplete: () => {} };
      setTimeout(() => tx.oncomplete(), 0);
      return tx;
    },
  };
  return { ...stores, indexedDB: { open: () => request(db) } };
}
