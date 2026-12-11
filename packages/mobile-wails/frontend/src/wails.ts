import { Call, Clipboard, Events, type CancellablePromise } from '@wailsio/runtime'
import type { MobileNative } from './native-contract'

function invoke<Result>(method: string, ...args: unknown[]): CancellablePromise<Result> {
  return Call.ByName(`main.RemoteService.${method}`, ...args)
}

export const native: MobileNative = {
  initialize: () => invoke('Initialize'),
  connect: (key) => invoke('Connect', key),
  pair: (link) => invoke('Pair', link),
  submitPairingCode: (code) => invoke('SubmitPairingCode', code),
  disconnect: (id) => invoke('Disconnect', id),
  request: (id, method, params) => invoke('Request', id, method, params ?? {}),
  forget: (key) => invoke('Forget', key),
  readCache: (key) => invoke('ReadCache', key),
  writeCache: (key, cache) => invoke('WriteCache', key, cache),
  setLock: (enabled) => invoke('SetLock', enabled),
  unlock: () => invoke('Unlock'),
  takePendingLink: () => invoke('TakePendingLink'),
  scanPairingLink: () => invoke('ScanPairingLink'),
  readClipboard: () => Clipboard.Text(),
  pickImage: () => invoke('PickImage'),
  takePhoto: () => invoke('TakePhoto'),
  saveImage: (name, mimeType, data) => invoke('SaveImage', name, mimeType, data),
  checkUpdate: (manual) => invoke('CheckUpdate', manual),
  downloadUpdate: (version) => invoke('DownloadUpdate', version),
  installUpdate: (version) => invoke('InstallUpdate', version),
  on: (name, callback) => Events.On(`helico:mobile:${name}`, ({ data }) => callback(data))
}
