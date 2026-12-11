import { decodePairingCode, isMobileRelayURL } from '@helico/protocol'
import type { RemoteWorkspaceTarget } from '@helico/remote-client'

export type WebTarget = { computerId: string; workspace: RemoteWorkspaceTarget }

export function relayID(address: string, origin: string) {
  if (!isMobileRelayURL(address)) return undefined
  const url = new URL(address)
  if ('https://' + url.host !== origin) return undefined
  return url.pathname.slice('/v1/phone/'.length)
}

function pairingFromHash(hash: string): string {
  const payload = hash.match(/^#pair=([A-Za-z0-9_-]{1,16384})$/)?.[1]
  return payload ? 'helico://pair?p=' + payload : ''
}

export function webPairingLink(value: string, origin: string): string {
  let link = value.trim()
  if (!link.startsWith('helico://pair?p=')) {
    try {
      const url = new URL(link)
      if (url.origin !== origin || url.username || url.password || url.search ||
        (url.pathname !== '/' && url.pathname !== '/index.html')) return ''
      link = pairingFromHash(url.hash)
    } catch {
      return ''
    }
  }
  if (link.length > 16 * 1024 + 'helico://pair?p='.length) return ''
  const code = decodePairingCode(link)
  return code?.bridges.some((address) => relayID(address, origin)) ? link : ''
}

export function takeWebLink(): { pairing: string; target?: WebTarget } {
  const url = new URL(location.href)
  const pairing = pairingFromHash(url.hash)
  const args = url.searchParams
  const computerId = args.get('computerId')
  const reference = (name: string) => {
    const value = args.get(name)
    return value && value.length <= 200 && !/\p{Cc}/u.test(value) ? value : undefined
  }
  const target = computerId && /^[A-Za-z0-9_-]{22}$/.test(computerId)
    ? { computerId, workspace: { conversationId: reference('conversationId'), taskId: reference('taskId'), requestId: reference('requestId') } }
    : undefined
  if (url.search || url.hash) history.replaceState(null, '', url.pathname)
  return { pairing, target }
}
