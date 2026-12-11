import {
  base64Url, decodePairingCode, IMAGE_MIME_TYPES, isRpcMethod, MOBILE_NOTIFICATIONS, mobileMayCall, RpcError, rpcSchemas
} from '@helico/protocol'
import {
  connectMobile, generateKeyPair, mobileDeviceId, type MobileConnection, type MobileConnectOptions, type NoiseKeyPair
} from '@helico/protocol/mobile'
import { base64FromImage } from '../images'
import type { Computer, Connection, MobileNative, NativeEvents, NativeImage } from '../native-contract'
import { getLanguage, getLocale, strings } from '../strings'
import { forgetDevice, listComputers, readDevice, saveDevice, sealDevice, updateComputer } from './devices'
import { relayID, takeWebLink } from './links'

type Active = { state: Connection; link: MobileConnection }

function decodeKey(encoded: string) {
  const bytes = base64Url.decode(encoded)
  if (bytes.length !== 32 || base64Url.encode(bytes) !== encoded) throw new Error('Invalid pairing key')
  return bytes
}

function chooseFile(camera: boolean): Promise<NativeImage | null> {
  return new Promise((resolve, reject) => {
    const input = document.createElement('input')
    input.type = 'file'
    input.accept = IMAGE_MIME_TYPES.join(',')
    if (camera) input.setAttribute('capture', 'environment')
    input.hidden = true
    input.oncancel = () => { input.remove(); resolve(null) }
    input.onchange = async () => {
      input.remove()
      const file = input.files?.[0]
      if (!file) return resolve(null)
      try {
        const data = await base64FromImage(file, strings[getLocale(getLanguage())].imageInvalid)
        resolve({ name: file.name, mimeType: file.type, data })
      } catch (error) {
        reject(error)
      }
    }
    document.body.append(input)
    input.click()
  })
}

export function createBrowserNative(pendingLink: string, scanPairingLink: MobileNative['scanPairingLink']): MobileNative {
  const events = new EventTarget()
  let active: Active | undefined
  let pending: AbortController | undefined
  let submitCode: ((code: string) => void) | undefined
  const send = <Name extends keyof NativeEvents>(name: Name, detail: NativeEvents[Name]) =>
    events.dispatchEvent(new CustomEvent(name, { detail }))

  const stop = () => {
    pending?.abort()
    pending = undefined
    submitCode = undefined
    active?.link.close()
    active = undefined
  }

  window.addEventListener('pagehide', () => {
    send('lifecycle', { state: 'background', locked: false })
    const connection = active
    stop()
    if (connection) send('disconnected', {
      connectionId: connection.state.connectionId, computerKey: connection.state.computer.key, reason: 'lost'
    })
  })
  window.addEventListener('pageshow', () => send('lifecycle', { state: 'foreground', locked: false }))
  window.addEventListener('hashchange', () => {
    const { pairing } = takeWebLink()
    if (pairing) {
      pendingLink = pairing
      send('link', null)
    }
  })
  document.addEventListener('visibilitychange', () => {
    send('lifecycle', { state: document.hidden ? 'background' : 'foreground', locked: false })
  })

  async function open(key: string, code?: NonNullable<ReturnType<typeof decodePairingCode>>) {
    stop()
    const controller = new AbortController()
    const signal = controller.signal
    pending = controller
    let identity: NoiseKeyPair | undefined
    let link: MobileConnection | undefined
    try {
      const saved = await readDevice(key, { allowUnreadable: !!code })
      identity = saved?.identity
      signal.throwIfAborted()
      if (!code && !saved) throw new Error('Device is no longer authorized')
      const urls = (code?.bridges ?? saved?.computer.bridges ?? []).filter((url) => relayID(url, location.origin))
      if (urls.length === 0) throw new Error('https-service-required')
      identity ??= generateKeyPair()
      const deviceId = mobileDeviceId(identity.publicKey)
      const now = Date.now()
      const computer: Computer = code
        ? { key, name: code.name, bridges: urls, deviceId, access: 'view', pairedAt: now, lastOnlineAt: now }
        : saved!.computer
      if (computer.deviceId !== deviceId) throw new Error('Connection identity mismatch')
      const locale = getLocale(getLanguage())
      const options: Omit<MobileConnectOptions, 'staticKey'> = {
        urls, mode: code ? 'pair' : 'connect', computerKey: decodeKey(key),
        hello: { name: locale === 'zh-CN' ? '袖蝶 H5 浏览器' : 'Helico H5 browser', platform: 'web', app: 'Helico H5' },
        ...(code && { pairing: { id: code.pairing, psk: decodeKey(code.psk) },
          onPairingProgress: (progress, submit) => {
            if (pending !== controller || signal.aborted) return
            submitCode = submit
            send('pairing', { ...progress, computer: computer.name })
          } }),
        signal
      }
      let sealed
      try {
        sealed = code ? await sealDevice(computer, identity) : undefined
        link = await connectMobile({ ...options, staticKey: identity })
      } finally {
        options.pairing?.psk.fill(0)
      }
      signal.throwIfAborted()
      if (link.welcome.deviceId !== deviceId) throw new Error('Connection identity mismatch')
      const connectionId = crypto.randomUUID()
      const verified = { ...computer, name: link.welcome.computer, access: link.welcome.access, lastOnlineAt: now }
      if (sealed) await saveDevice({ ...sealed, computer: verified }, signal)
      else await updateComputer(verified, signal)
      signal.throwIfAborted()
      const state = { connectionId, computer: verified, welcome: link.welcome }
      const connected = link
      const stops = [...MOBILE_NOTIFICATIONS].map((method) => connected.on(method, (params) => {
        send('notification', { connectionId, computerKey: key, method, params })
      }))
      active = { state, link }
      void link.closed.then((reason) => {
        stops.forEach((off) => off())
        if (active?.state.connectionId === connectionId) active = undefined
        send('disconnected', { connectionId, computerKey: key, reason })
      })
      return state
    } catch (error) {
      link?.close()
      throw error
    } finally {
      identity?.privateKey.fill(0)
      if (pending === controller) {
        pending = undefined
        submitCode = undefined
      }
    }
  }

  return {
    async initialize() {
      if (location.protocol !== 'https:' || !isSecureContext) throw new Error('HTTPS required')
      try {
        for (let i = localStorage.length - 1; i >= 0; i--) {
          const key = localStorage.key(i)
          if (key?.startsWith('helico.feishu.device.v1:')) localStorage.removeItem(key)
        }
      } catch { /* The browser may block storage. */ }
      return { computers: await listComputers(), settings: { lock: false }, locked: false }
    },
    connect: (key) => open(key),
    async pair(raw) {
      const code = decodePairingCode(raw)
      if (!code) throw new Error('Invalid pairing link')
      return open(code.key, code)
    },
    async submitPairingCode(code) {
      const submit = submitCode
      submitCode = undefined
      if (!submit) throw new Error('Pairing code is no longer requested')
      submit(code)
    },
    async disconnect(id) {
      if (!id) stop()
      else if (active?.state.connectionId === id) stop()
    },
    async request(id, method, params) {
      if (!active || active.state.connectionId !== id) throw new Error('Connection closed')
      if (!isRpcMethod(method) || !mobileMayCall(method, active.state.welcome.access)) {
        return { error: { code: -32003, message: 'Permission denied', data: { reason: 'permission-denied' } } }
      }
      try {
        return { result: await active.link.call(method, rpcSchemas[method].params.parse(params ?? {})) }
      } catch (error) {
        if (error instanceof RpcError) return { error: { code: error.code, message: error.message, data: { reason: error.reason } } }
        throw error
      }
    },
    async forget(key) {
      if (active?.state.computer.key === key) stop()
      await forgetDevice(key)
    },
    async readCache() { return null },
    async writeCache() {},
    async setLock() { return { lock: false } },
    async unlock() { return true },
    async takePendingLink() {
      const link = pendingLink
      pendingLink = ''
      return link
    },
    scanPairingLink,
    readClipboard: () => navigator.clipboard.readText(),
    pickImage: () => chooseFile(false),
    takePhoto: () => chooseFile(true),
    async saveImage(name, mimeType, data) {
      const bytes = Uint8Array.from(atob(data), (char) => char.charCodeAt(0))
      const url = URL.createObjectURL(new Blob([bytes], { type: mimeType }))
      const anchor = document.createElement('a')
      anchor.href = url
      anchor.download = name
      try { anchor.click() } finally { setTimeout(() => URL.revokeObjectURL(url), 1000) }
    },
    async checkUpdate() { return null },
    downloadUpdate: () => Object.assign(Promise.resolve(), { cancel: async () => {} }),
    async installUpdate() { return 'incompatible' },
    on(name, callback) {
      const listener = (event: Event) => callback((event as CustomEvent<NativeEvents[typeof name]>).detail)
      events.addEventListener(name, listener)
      return () => events.removeEventListener(name, listener)
    }
  }
}
