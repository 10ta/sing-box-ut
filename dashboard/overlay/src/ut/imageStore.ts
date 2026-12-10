// ut: the picked background file, kept in IndexedDB as a Blob: too large for
// localStorage or the desktop host's preference store.
const DB_NAME = "sing-box-dashboard-ut";
const STORE = "files";
const KEY = "background-image";

function openDb(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open(DB_NAME, 1);
    request.onupgradeneeded = () => {
      request.result.createObjectStore(STORE);
    };
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

async function run<T>(mode: IDBTransactionMode, action: (store: IDBObjectStore) => IDBRequest<T>): Promise<T> {
  const db = await openDb();
  try {
    return await new Promise<T>((resolve, reject) => {
      const transaction = db.transaction(STORE, mode);
      const request = action(transaction.objectStore(STORE));
      transaction.oncomplete = () => resolve(request.result);
      transaction.onerror = () => reject(transaction.error);
      transaction.onabort = () => reject(transaction.error);
    });
  } finally {
    db.close();
  }
}

export async function saveLocalImage(file: Blob): Promise<void> {
  await run("readwrite", (store) => store.put(file, KEY));
}

export async function loadLocalImage(): Promise<Blob | null> {
  const value: unknown = await run("readonly", (store) => store.get(KEY));
  return value instanceof Blob ? value : null;
}

export async function deleteLocalImage(): Promise<void> {
  await run("readwrite", (store) => store.delete(KEY));
}
