import { createContext, useLayoutEffect, useRef, type RefObject } from 'react'
import type { ChatItem } from '@helico/protocol'
import { relayMessage } from '../chat-message-relay'
import { useChatDeliveries } from '../chat-deliveries'
import { useBackgroundRest } from '../background-rest'

type BeginRelay = (ref: string, source: HTMLElement | null) => void
export const ChatMessageRelay = createContext<BeginRelay>(() => {})

// Messages recorded by core settle once in place. No cloned bubble crosses the editor or hides
// the real content, and an optimistic local message never receives a success animation.
function settleMessage(message: HTMLElement, view: HTMLElement): () => void {
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)')
  const animation = message.animate([
    { opacity: 0.85, transform: 'translateY(2px)' },
    { opacity: 1, transform: 'none' }
  ], { duration: 240, easing: 'cubic-bezier(0.2, 0.8, 0.2, 1)' })
  const cleanup = () => {
    animation.cancel()
    view.removeEventListener('wheel', cleanup)
    window.removeEventListener('resize', cleanup)
    reduced.removeEventListener('change', cleanup)
    offRest()
  }
  const offRest = useBackgroundRest.subscribe((state) => { if (state.resting) cleanup() })
  view.addEventListener('wheel', cleanup, { passive: true })
  window.addEventListener('resize', cleanup)
  reduced.addEventListener('change', cleanup)
  void animation.finished.then(cleanup, cleanup)
  return cleanup
}

export function useMessageRelay(view: RefObject<HTMLDivElement | null>, list: RefObject<HTMLDivElement | null>, items: readonly ChatItem[], conversationId: string): BeginRelay {
  const deliveries = useChatDeliveries((state) => state[conversationId])
  const pending = useRef<string | null>(null)
  const activeConversation = useRef<string | null>(conversationId)
  const playing = useRef<(() => void) | null>(null)
  const expiry = useRef<ReturnType<typeof setTimeout> | null>(null)

  useLayoutEffect(() => {
    activeConversation.current = conversationId
    return () => {
      activeConversation.current = null
      pending.current = null
      playing.current?.()
      if (expiry.current) clearTimeout(expiry.current)
    }
  }, [conversationId])

  useLayoutEffect(() => {
    const ref = pending.current
    if (!ref || !view.current || !list.current || !relayMessage(items, ref)) return
    const delivery = deliveries?.find((entry) => entry.ref === ref)
    // Core's chat notification can precede the RPC response. Start with that
    // recorded message, alongside its reply connection, rather than landing twice.
    if (delivery?.phase === 'failed') return
    const bubble = list.current.querySelector<HTMLElement>(`[data-message-id="${CSS.escape(`u:${ref}`)}"]`)
    if (!bubble) return
    pending.current = null
    if (expiry.current) clearTimeout(expiry.current)
    if (useBackgroundRest.getState().resting || window.matchMedia('(prefers-reduced-motion: reduce)').matches) return
    const target = bubble.getBoundingClientRect()
    const visible = list.current.getBoundingClientRect()
    if (target.top < visible.top || target.bottom > visible.bottom || target.width === 0) return
    playing.current?.()
    playing.current = settleMessage(bubble, view.current)
  }, [items, deliveries, view, list])

  return (ref, source) => {
    if (!source || activeConversation.current !== conversationId) return
    playing.current?.()
    if (expiry.current) clearTimeout(expiry.current)
    pending.current = ref
    expiry.current = setTimeout(() => { if (pending.current === ref) pending.current = null }, 10_000)
  }
}
