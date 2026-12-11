import type { MobileAccess, MobileControl, MobilePairingProgress } from '@helico/protocol'

export type Computer = {
  key: string
  name: string
  bridges: string[]
  deviceId: string
  access: MobileAccess
  pairedAt: number
  lastOnlineAt: number
}

export type Connection = {
  connectionId: string
  computer: Computer
  welcome: Extract<MobileControl, { type: 'welcome' }>
}

export type NativeImage = { name: string; mimeType: string; data: string }

type Snapshot = {
  computers: Computer[] | null
  settings: { lock: boolean }
  locked: boolean
  androidUpdates?: boolean
  pendingLink?: string
  migration?: 'imported' | 'repair-required'
}

export type AndroidUpdateStatus = {
  installed: string
  available?: string
  downloaded?: boolean
  problem?: 'unverified' | 'check-failed'
}

type InstallUpdateResult = 'download-required' | 'incompatible' | 'permission-required' | 'installer-opened'

type RpcReply = { result: unknown } | { error: { code: number; message: string; data?: unknown } }

export type NativeEvents = {
  pairing: {
    state: MobilePairingProgress['state']
    computer: string
    attemptsLeft?: number
  }
  notification: { connectionId: string; computerKey: string; method: string; params: unknown }
  disconnected: { connectionId: string; computerKey: string; reason: string }
  lifecycle: { state: 'background' | 'foreground'; locked: boolean }
  link: unknown
  back: unknown
}

export interface MobileNative {
  initialize(): Promise<Snapshot>
  connect(computerKey: string): Promise<Connection>
  pair(link: string): Promise<Connection>
  submitPairingCode(code: string): Promise<void>
  disconnect(connectionId: string): Promise<void>
  request(connectionId: string, method: string, params: unknown): Promise<RpcReply>
  forget(computerKey: string): Promise<void>
  readCache(computerKey: string): Promise<unknown>
  writeCache(computerKey: string, cache: unknown): Promise<void>
  setLock(enabled: boolean): Promise<{ lock: boolean }>
  unlock(): Promise<boolean>
  takePendingLink(): Promise<string>
  scanPairingLink(): Promise<string>
  readClipboard(): Promise<string>
  pickImage(): Promise<NativeImage | null>
  takePhoto(): Promise<NativeImage | null>
  saveImage(name: string, mimeType: string, data: string): Promise<void>
  checkUpdate(manual: boolean): Promise<AndroidUpdateStatus | null>
  downloadUpdate(version: string): Promise<void> & { cancel(): Promise<void> }
  installUpdate(version: string): Promise<InstallUpdateResult>
  on<Name extends keyof NativeEvents>(name: Name, callback: (data: NativeEvents[Name]) => void): () => void
}
