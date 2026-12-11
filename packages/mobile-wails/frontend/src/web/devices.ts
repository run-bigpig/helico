import { keyPairFromPrivate, type NoiseKeyPair } from '@helico/protocol/mobile'
import type { Computer } from '../native-contract'

type Device = { computer: Computer; wrappingKey: CryptoKey; iv: Uint8Array<ArrayBuffer>; sealed: ArrayBuffer }
const storeName = 'devices'

function openDatabase(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open('helico-remote', 1)
    request.onupgradeneeded = () => request.result.createObjectStore(storeName, { keyPath: 'computer.key' })
    request.onerror = () => reject(request.error)
    request.onsuccess = () => resolve(request.result)
  })
}

async function records<T>(mode: IDBTransactionMode, action: (store: IDBObjectStore) => IDBRequest<T>, signal?: AbortSignal): Promise<T> {
  const db = await openDatabase()
  try {
    signal?.throwIfAborted()
    return await new Promise((resolve, reject) => {
      const tx = db.transaction(storeName, mode)
      const request = action(tx.objectStore(storeName))
      const abort = () => {
        try { tx.abort() } catch { /* The transaction has already ended. */ }
      }
      signal?.addEventListener('abort', abort, { once: true })
      tx.onabort = () => {
        signal?.removeEventListener('abort', abort)
        reject(signal?.aborted ? signal.reason : tx.error)
      }
      tx.oncomplete = () => {
        signal?.removeEventListener('abort', abort)
        resolve(request.result)
      }
    })
  } finally {
    db.close()
  }
}

function additionalData(computer: Computer) {
  return new TextEncoder().encode(JSON.stringify([computer.key, computer.deviceId, computer.bridges]))
}

export async function listComputers() {
  const devices = await records<Device[]>('readonly', (store) => store.getAll())
  return devices.map(({ computer }) => computer)
}

export async function sealDevice(computer: Computer, identity: NoiseKeyPair): Promise<Device> {
  const wrappingKey = await crypto.subtle.generateKey({ name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt'])
  const iv = crypto.getRandomValues(new Uint8Array(12))
  const view = new Uint8Array(identity.privateKey)
  try {
    const sealed = await crypto.subtle.encrypt({ name: 'AES-GCM', iv, additionalData: additionalData(computer) }, wrappingKey, view)
    return { computer, wrappingKey, iv, sealed }
  } finally {
    view.fill(0)
  }
}

export async function readDevice(key: string, { allowUnreadable = false } = {}) {
  const record = await records<Device | undefined>('readonly', (store) => store.get(key))
  if (!record) return undefined
  const { computer, wrappingKey, iv, sealed } = record
  const secret = await crypto.subtle.decrypt({ name: 'AES-GCM', iv, additionalData: additionalData(computer) }, wrappingKey, sealed)
    .catch((error: unknown) => {
      if (allowUnreadable && error instanceof DOMException && (error.name === 'OperationError' || error.name === 'InvalidAccessError')) return undefined
      throw error
    })
  if (secret) return { computer, identity: keyPairFromPrivate(new Uint8Array(secret)) }
}

export async function saveDevice(device: Device, signal: AbortSignal) {
  await records('readwrite', (store) => store.put(device), signal)
}

export async function updateComputer(computer: Computer, signal: AbortSignal) {
  await records('readwrite', (store) => {
    const read: IDBRequest<Device | undefined> = store.get(computer.key)
    read.onsuccess = () => {
      const device = read.result
      if (device?.computer.deviceId === computer.deviceId) store.put({ ...device, computer })
    }
    return read
  }, signal)
}

export async function forgetDevice(key: string) {
  await records('readwrite', (store) => store.delete(key))
}
