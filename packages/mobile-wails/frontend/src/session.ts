import {
  decodePairingCode, mobileMayCall, MOBILE_NOTIFICATIONS, RpcError, rpcNotificationSchemas, rpcSchemas,
  type RpcClient
} from '@helico/protocol'
import type { RemoteWorkspaceCache } from '@helico/remote-client'
import { limitCache, parseCache } from './cache'
import type { Computer, Connection, MobileNative, NativeEvents } from './native-contract'

type Page = 'home' | 'computers' | 'workspace' | 'pair' | 'settings'
type Failure = 'httpsServiceRequired' | 'initialize' | 'invalidLink' | 'pair' | 'pairDenied' | 'pairExpired' | 'pairCodeExhausted' |
  'pairUpgradeRequired' | 'pairCodeUnavailable' | 'scan' | 'unlock' | 'lock' | 'forget' | 'revoked'
type Pairing = { status: 'idle' | 'scanning' | 'connecting' | 'canceling'; link: string; confirmation?: NativeEvents['pairing']; submitting?: boolean }
type Selected = {
  computer: Computer
  status: 'connecting' | 'online' | 'offline'
  cacheReady: boolean
  cache?: RemoteWorkspaceCache
  connection?: Connection
}

const initialState = {
  phase: 'loading' as 'loading' | 'ready' | 'error',
  computers: [] as Computer[],
  page: 'home' as Page,
  locked: true,
  foreground: true,
  androidUpdates: false,
  lockEnabled: false,
  authenticating: false,
  migration: undefined as 'imported' | 'repair-required' | undefined,
  failure: undefined as Failure | undefined,
  pairing: { status: 'idle', link: '' } as Pairing,
  selected: undefined as Selected | undefined
}

const pairIdle: Pairing = { status: 'idle', link: '' }
const retryDelays = [1000, 2000, 4000, 8000, 16000, 30000]
export const maxPairingLinkLength = 16 * 1024 + 'helico://pair?p='.length

function parsePairingLink(link: string) {
  return link.trim().length <= maxPairingLinkLength ? decodePairingCode(link) : null
}

function rejected(error: unknown): boolean {
  const message = error instanceof Error ? error.message : String(error)
  return /\b(rejected|revoked|not paired|no longer (paired|authorized)|unrecognized device)\b/i.test(message)
}

export type MobileSession = ReturnType<typeof createMobileSession>

export function createMobileSession(native: MobileNative) {
  let state = initialState
  let starting: Promise<void> | undefined
  let attempt = 0
  let selection = 0
  let privacy = 0
  let retryCount = 0
  let retryTimer: ReturnType<typeof setTimeout> | undefined
  let nativeStops: (() => void)[] = []
  const recentlyClosed = new Map<string, NativeEvents['disconnected']>()
  let retryBlocked = false
  let pendingInitialLink = ''
  let consumingLink: Promise<void> | undefined
  let rereadLink = false
  let cancelPairTask = Promise.resolve()
  let pendingCache: RemoteWorkspaceCache | undefined
  let cacheTimer: ReturnType<typeof setTimeout> | undefined
  let cacheWrites = Promise.resolve()
  let cacheVersion = 0
  const subscribers = new Set<() => void>()

  function update(patch: Partial<typeof initialState>) {
    state = { ...state, ...patch }
    for (const subscriber of subscribers) subscriber()
  }

  function visible() {
    return state.phase === 'ready' && !state.locked
  }

  function stopRetry() {
    clearTimeout(retryTimer)
    retryTimer = undefined
  }

  function retryLater() {
    stopRetry()
    if (retryBlocked || !visible() || !state.foreground || state.page !== 'workspace' || !state.selected) return
    retryTimer = setTimeout(() => void connect(), retryDelays[Math.min(retryCount, retryDelays.length - 1)])
    retryCount++
  }

  function clearPendingCache() {
    clearTimeout(cacheTimer)
    pendingCache = undefined
    cacheVersion++
  }

  async function forget(key: string, revoked = false) {
    if (!visible() && !revoked) return
    const computer = state.computers.find((entry) => entry.key === key)
    if (!computer && !revoked) return
    if (state.selected?.computer.key === key) {
      if (!revoked) flushCache()
      clearPendingCache()
      stopRetry()
      attempt++
      selection++
      update({ selected: undefined, page: state.page === 'workspace' ? 'computers' : state.page })
    }
    update({ computers: state.computers.filter((entry) => entry.key !== key), failure: revoked ? 'revoked' : undefined })
    try {
      await cacheWrites
      await native.forget(key)
    } catch {
      if (!revoked && computer) update({ computers: [...state.computers, computer], failure: 'forget' })
    }
  }

  function didDisconnect(event: NativeEvents['disconnected']) {
    recentlyClosed.set(event.connectionId, event)
    if (recentlyClosed.size > 16) {
      const oldest = recentlyClosed.keys().next().value
      if (oldest) recentlyClosed.delete(oldest)
    }
    const selected = state.selected
    if (!selected || selected.computer.key !== event.computerKey || selected.connection?.connectionId !== event.connectionId) return
    if (event.reason === 'revoked') {
      void forget(event.computerKey, true)
      return
    }
    retryBlocked = event.reason === 'protocol'
    update({ selected: { ...selected, connection: undefined, status: 'offline' } })
    retryLater()
  }

  function installConnection(result: Connection, expectedKey: string, selected?: Selected) {
    const { connectionId, computer, welcome } = result
    if (!connectionId || !computer.key || computer.key !== expectedKey || welcome.deviceId !== computer.deviceId) {
      if (connectionId) void native.disconnect(connectionId).catch(() => {})
      throw new Error('Connection identity mismatch')
    }
    const verified = { ...computer, access: welcome.access }
    const computers = [verified, ...state.computers.filter((entry) => entry.key !== computer.key)]
    const event = recentlyClosed.get(connectionId)
    const closed = event?.computerKey === computer.key ? event : undefined
    retryBlocked = closed?.reason === 'protocol'
    retryCount = 0
    update({
      computers, pairing: pairIdle, failure: undefined,
      selected: { ...selected, computer: verified, cacheReady: selected?.cacheReady ?? true,
        status: closed ? 'offline' : 'online', connection: closed ? undefined : result }
    })
    if (closed?.reason === 'revoked') void forget(computer.key, true)
    else if (closed) retryLater()
  }

  async function connect() {
    const selected = state.selected
    if (!selected || !visible() || !state.foreground || state.page !== 'workspace' || state.pairing.status !== 'idle') return
    stopRetry()
    retryBlocked = false
    const generation = ++attempt
    const key = selected.computer.key
    update({ selected: { ...selected, connection: undefined, status: 'connecting' }, failure: undefined })
    try {
      const result = await native.connect(key)
      if (generation !== attempt || !visible()) {
        void native.disconnect(result.connectionId).catch(() => {})
        return
      }
      installConnection(result, key, state.selected)
    } catch (error) {
      if (generation !== attempt || !state.selected) return
      if (rejected(error)) {
        await forget(key, true)
        return
      }
      const message = error instanceof Error ? error.message : String(error)
      const needsPairing = /https-service-required/i.test(message)
      retryBlocked = needsPairing || /\b(protocol|identity mismatch)\b/i.test(message)
      update({ selected: { ...state.selected, status: 'offline' }, failure: needsPairing ? 'httpsServiceRequired' : undefined })
      retryLater()
    }
  }

  async function loadCache(key: string) {
    const current = selection
    const raw = await native.readCache(key).catch(() => null)
    if (!visible() || selection !== current || state.selected?.computer.key !== key) return
    const cache = state.selected.cache ?? parseCache(raw, key)
    update({ selected: { ...state.selected, cache, cacheReady: true } })
  }

  function select(key: string) {
    if (!visible() || state.pairing.status !== 'idle') return
    const computer = state.computers.find((entry) => entry.key === key)
    if (!computer) return
    if (key === state.selected?.computer.key && state.selected.connection) {
      update({ page: 'workspace', failure: undefined })
      return
    }
    flushCache()
    retryCount = 0
    selection++
    update({ page: 'workspace', selected: { computer, status: 'connecting', cacheReady: false }, failure: undefined })
    void loadCache(key)
    void connect()
  }

  function flushCache() {
    clearTimeout(cacheTimer)
    const cache = pendingCache
    pendingCache = undefined
    if (!cache || !visible()) return
    const version = cacheVersion
    cacheWrites = cacheWrites.then(async () => {
      if (!visible() || version !== cacheVersion) return
      await native.writeCache(cache.computerId, limitCache(cache))
    }).catch(() => {})
  }

  function saveCache(cache: RemoteWorkspaceCache, connectionId: string) {
    const selected = state.selected
    if (!visible() || !selected || selected.computer.key !== cache.computerId || selected.connection?.connectionId !== connectionId) return
    pendingCache = cache
    update({ selected: { ...selected, cache } })
    clearTimeout(cacheTimer)
    cacheTimer = setTimeout(flushCache, 250)
  }

  function showPage(page: Exclude<Page, 'pair'>) {
    if (!visible()) return
    if (state.page === 'pair' && state.pairing.status !== 'idle') return
    if (page !== 'workspace') {
      stopRetry()
      flushCache()
    }
    update({ page, pairing: pairIdle, failure: state.failure === 'revoked' ? 'revoked' : undefined })
  }

  function openPair(link = '') {
    if (!visible() || state.pairing.status !== 'idle') return
    stopRetry()
    update({ page: 'pair', pairing: { status: 'idle', link }, failure: undefined })
  }

  async function consumeLink() {
    if (!visible() || !state.foreground) return
    rereadLink = true
    if (consumingLink) return consumingLink
    consumingLink = (async () => {
      while (rereadLink && visible() && state.foreground) {
        rereadLink = false
        const link = await native.takePendingLink().catch(() => '') || pendingInitialLink
        pendingInitialLink = ''
        if (link && !visible()) pendingInitialLink = link
        else if (link && state.pairing.status !== 'idle') pendingInitialLink = link
        else if (link && parsePairingLink(link)) openPair(link)
      }
    })()
    try {
      await consumingLink
    } finally {
      consumingLink = undefined
    }
  }

  async function startPair(link: string) {
    if (!visible() || state.page !== 'pair' || state.pairing.status !== 'idle') return
    const pairing = parsePairingLink(link)
    if (!pairing) {
      update({ failure: 'invalidLink' })
      return
    }
    flushCache()
    const generation = ++attempt
    selection++
    stopRetry()
    update({ pairing: { link: '', status: 'connecting' }, selected: undefined, failure: undefined })
    try {
      const result = await native.pair(link.trim())
      if (generation !== attempt || !visible()) {
        void native.disconnect(result.connectionId).catch(() => {})
        return
      }
      installConnection(result, pairing.key)
      if (state.selected && state.page === 'pair') {
        update({ page: 'workspace' })
        if (state.selected?.status === 'offline') retryLater()
      }
    } catch (error) {
      if (generation !== attempt) return
      const message = error instanceof Error ? error.message : String(error)
      const failure = /https-service-required/i.test(message) ? 'httpsServiceRequired'
        : /code-attempts-exhausted/i.test(message) ? 'pairCodeExhausted'
        : /update-required/i.test(message) ? 'pairUpgradeRequired'
        : /\b(expired|timeout)\b/i.test(message) ? 'pairExpired'
        : /\b(rejected|refused)\b/i.test(message) ? 'pairDenied' : 'pair'
      update({ pairing: { link, status: 'idle' }, failure })
    }
    if (pendingInitialLink) void consumeLink()
  }

  async function submitPairingCode(code: string) {
    const current = state.pairing
    if (!visible() || current.status !== 'connecting' || current.submitting || !current.confirmation ||
      current.confirmation.state === 'verified' || !/^\d{6}$/.test(code)) return
    const generation = attempt
    update({ pairing: { ...current, submitting: true }, failure: undefined })
    try {
      await native.submitPairingCode(code)
    } catch {
      if (generation === attempt && state.pairing.confirmation === current.confirmation) {
        update({ pairing: { ...state.pairing, submitting: false }, failure: 'pairCodeUnavailable' })
      }
    }
  }

  async function cancelPair() {
    if (state.pairing.status === 'canceling') return cancelPairTask
    if (state.pairing.status !== 'connecting') {
      showPage('computers')
      return
    }
    attempt++
    update({ pairing: { ...pairIdle, status: 'canceling' } })
    cancelPairTask = native.disconnect('').catch(() => {}).then(() => {
      if (visible() && state.pairing.status === 'canceling') update({ page: 'computers', pairing: pairIdle })
      if (pendingInitialLink) void consumeLink()
    })
    return cancelPairTask
  }

  async function scan() {
    if (!visible() || state.page !== 'pair' || state.pairing.status !== 'idle') return
    const scanPrivacy = privacy
    update({ pairing: { ...state.pairing, status: 'scanning' }, failure: undefined })
    try {
      const link = await native.scanPairingLink()
      if (scanPrivacy !== privacy || !visible()) return
      update({ pairing: { status: 'idle', link: link || state.pairing.link } })
      if (link) await startPair(link)
    } catch {
      if (scanPrivacy === privacy && visible()) update({ pairing: { ...state.pairing, status: 'idle' }, failure: 'scan' })
    }
    if (pendingInitialLink) void consumeLink()
  }

  function lifecycle(event: NativeEvents['lifecycle']) {
    const foreground = event.state === 'foreground'
    if (!foreground) stopRetry()
    if (event.locked) {
      clearPendingCache()
      attempt++
      selection++
      privacy++
      const selected = state.selected
      update({ foreground, locked: true, pairing: pairIdle, failure: undefined,
        selected: selected && { computer: selected.computer, status: 'offline', cacheReady: false } })
      return
    }
    update({ foreground })
    if (!foreground || !visible()) return
    void consumeLink().then(() => {
      if (!retryBlocked && state.selected?.status === 'offline' && state.page === 'workspace') void connect()
    })
  }

  async function unlock() {
    if (!state.locked || state.authenticating || !state.foreground) return
    update({ authenticating: true, failure: undefined })
    const authenticatingPrivacy = privacy
    try {
      if (!await native.unlock()) return
      const snapshot = await native.initialize()
      if (authenticatingPrivacy !== privacy || snapshot.locked || !state.foreground) return
      const computers = snapshot.computers ?? []
      const computer = computers.find((entry) => entry.key === state.selected?.computer.key)
      pendingInitialLink = snapshot.pendingLink ?? pendingInitialLink
      update({ computers, locked: false, lockEnabled: snapshot.settings.lock,
        selected: computer ? { computer, status: 'offline', cacheReady: false } : undefined,
        page: !computer && state.page === 'workspace' ? 'computers' : state.page })
      await consumeLink()
      if (state.selected && state.page === 'workspace') {
        void loadCache(state.selected.computer.key)
        if (!retryBlocked) void connect()
      }
    } catch {
      update({ failure: 'unlock' })
    } finally {
      update({ authenticating: false })
    }
  }

  async function setLock(enabled: boolean) {
    if (!visible() || state.authenticating) return
    update({ authenticating: true, failure: undefined })
    try {
      const result = await native.setLock(enabled)
      update({ lockEnabled: result.lock })
    } catch {
      update({ failure: 'lock' })
    } finally {
      update({ authenticating: false })
    }
  }

  async function initialize() {
    if (starting || state.phase === 'ready') return starting
    if (!nativeStops.length) nativeStops = [
      native.on('pairing', (confirmation) => {
        if (visible() && state.pairing.status === 'connecting' &&
          (confirmation.state === 'enter-code' || confirmation.state === 'incorrect-code' || confirmation.state === 'verified')) {
          update({ pairing: { ...state.pairing, confirmation, submitting: false }, failure: undefined })
        }
      }),
      native.on('disconnected', didDisconnect),
      native.on('lifecycle', lifecycle),
      native.on('link', () => void consumeLink())
    ]
    update({ phase: 'loading', failure: undefined })
    const startingPrivacy = privacy
    starting = (async () => {
      try {
        const snapshot = await native.initialize()
        pendingInitialLink = snapshot.pendingLink ?? ''
        update({ phase: 'ready', computers: snapshot.computers ?? [], locked: snapshot.locked || privacy !== startingPrivacy,
          lockEnabled: snapshot.settings.lock, androidUpdates: snapshot.androidUpdates === true, migration: snapshot.migration })
        void consumeLink()
      } catch {
        update({ phase: 'error', failure: 'initialize' })
      }
    })()
    try {
      await starting
    } finally {
      starting = undefined
    }
  }

  async function openRecentComputer(matches?: (computer: Computer) => boolean) {
    await (consumingLink ?? consumeLink())
    if (!visible() || !state.foreground || state.page !== 'home') return
    const eligible = matches ? state.computers.filter(matches) : state.computers
    const recent = eligible.reduce<Computer | undefined>((latest, computer) =>
      !latest || computer.lastOnlineAt > latest.lastOnlineAt ? computer : latest, undefined)
    if (recent) select(recent.key)
  }

  function isCurrent(connectionId: string) {
    return visible() && state.selected?.connection?.connectionId === connectionId
  }

  function captureSelection() {
    const current = selection
    return () => visible() && state.page === 'workspace' && current === selection
  }

  function createRpc(connection: Connection): Pick<RpcClient, 'call' | 'on'> {
    const { connectionId, computer, welcome } = connection
    return {
      async call(method, params) {
        if (!isCurrent(connectionId)) throw new Error('Connection closed')
        if (!mobileMayCall(method, welcome.access)) throw new RpcError('Permission denied', -32003, 'permission-denied')
        const response = await native.request(connectionId, method, params)
        if (!isCurrent(connectionId)) throw new Error('Connection closed')
        if ('error' in response) {
          const { code, message, data } = response.error
          const reason = data && typeof data === 'object' && 'reason' in data && typeof data.reason === 'string' ? data.reason : null
          throw new RpcError(message, code, reason)
        }
        return rpcSchemas[method].result.parse(response.result)
      },
      on(name, listener) {
        if (!MOBILE_NOTIFICATIONS.has(name)) return () => {}
        return native.on('notification', (event) => {
          if (!isCurrent(connectionId) || event.connectionId !== connectionId || event.computerKey !== computer.key || event.method !== name) return
          const parsed = rpcNotificationSchemas[name].safeParse(event.params)
          if (parsed.success) listener(parsed.data)
        })
      }
    }
  }

  return {
    initialize, select, connect, forget, showPage, openPair, startPair, submitPairingCode, cancelPair, scan, unlock, setLock, saveCache, createRpc, isCurrent, captureSelection,
    openRecentComputer,
    setLink: (link: string) => {
      if (state.page === 'pair' && state.pairing.status === 'idle') {
        update(link.trim().length <= maxPairingLinkLength ? { pairing: { ...state.pairing, link }, failure: undefined } : { failure: 'invalidLink' })
      }
    },
    getState: () => state,
    subscribe(subscriber: () => void) {
      subscribers.add(subscriber)
      return () => { subscribers.delete(subscriber) }
    },
    dispose() {
      for (const stop of nativeStops) stop()
      nativeStops = []
      attempt++
      selection++
      privacy++
      stopRetry()
      clearPendingCache()
      subscribers.clear()
    }
  }
}
