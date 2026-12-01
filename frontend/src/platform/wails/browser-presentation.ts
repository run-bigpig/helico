import type { BrowserBounds, BrowserPresentation } from '../../desktop-bridge'

// Each WebView owns its CSS geometry and overlays. Go gives the selected
// Chromium tab to one browser panel at a time.
export function browserPresentation(attach: (tabId: string) => Promise<string>, detach: (token: string) => Promise<void>) {
  let state: BrowserPresentation = { tabId: null, token: '', bounds: null, occluded: false }
  let pending = Promise.resolve()
  let selection = 0
  let revokedDuringAttach: Set<string> | undefined
  const listeners = new Set<() => void>()
  const update = (patch: Partial<BrowserPresentation>) => {
    state = { ...state, ...patch }
    listeners.forEach(listener => listener())
  }

  return {
    read: () => state,
    subscribe(listener: () => void) {
      listeners.add(listener)
      return () => { listeners.delete(listener) }
    },
    show(tabId: string | null) {
      if (tabId !== null && state.tabId === tabId && state.token) return Promise.resolve()
      const selected = ++selection
      const previous = state.token
      update({ tabId, token: '' })
      const result = pending.then(async () => {
        if (previous) await detach(previous)
        if (selected !== selection || tabId === null) return
        const revoked = new Set<string>()
        revokedDuringAttach = revoked
        try {
          const token = await attach(tabId)
          if (revoked.has(token)) return
          if (selected === selection) update({ token })
          else await detach(token)
        } finally {
          revokedDuringAttach = undefined
        }
      })
      pending = result.catch(() => {})
      return result
    },
    revoke(token: string) {
      if (state.token === token) update({ token: '' })
      else revokedDuringAttach?.add(token)
    },
    setBounds(bounds: BrowserBounds | null) {
      if (!bounds || typeof bounds !== 'object') return
      const { x, y, width, height } = bounds
      if (![x, y, width, height].every(Number.isFinite) || width < 0 || height < 0) return
      const old = state.bounds
      if (!old || old.x !== x || old.y !== y || old.width !== width || old.height !== height) {
        update({ bounds: { x, y, width, height } })
      }
    },
    async setOccluded(occluded: boolean) {
      if (state.occluded !== occluded) update({ occluded })
    },
  }
}
