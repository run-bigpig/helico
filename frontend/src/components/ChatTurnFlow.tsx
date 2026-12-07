import { useId, useLayoutEffect, useRef, type RefObject } from 'react'
import './chat-runtime.css'

// Run in ConversationChat's layout phase, after its viewport refs, scroll pinning
// and message landing animation are ready, so the first paint already connects.
export function useChatTurnFlow(view: RefObject<HTMLDivElement | null>, list: RefObject<HTMLDivElement | null>, messageId: string | null) {
  const layer = useRef<SVGSVGElement>(null)
  const refresh = useRef<(() => void) | null>(null)

  useLayoutEffect(() => {
    const container = list.current
    const host = view.current
    const svg = layer.current
    if (!messageId || !container || !host || !svg) return
    let frame = 0
    let disposed = false
    let source: HTMLElement | null = null
    let target: HTMLElement | null = null
    const reduced = window.matchMedia('(prefers-reduced-motion: reduce)')
    const finishReveal = () => { svg.dataset.connected = 'true' }
    const motionChanged = () => { if (reduced.matches) finishReveal() }
    const animationEnded = (event: AnimationEvent) => {
      if (event.animationName === 'turn-runtime-reveal') finishReveal()
    }
    motionChanged()
    reduced.addEventListener('change', motionChanged)
    svg.addEventListener('animationend', animationEnded)
    // ResizeObserver runs before paint. Deferring it by another frame leaves the
    // connection behind the pinned list when the composer or reply changes size.
    const observer = new ResizeObserver(() => measure())

    const measure = () => {
      if (disposed) return
      const nextSource = container.querySelector<HTMLElement>(`.chat-user[data-message-id="${CSS.escape(messageId)}"]`)
      const nextTarget = container.querySelector<HTMLElement>(`.chat-turn-head[data-relay-for="${CSS.escape(messageId)}"] .chat-turn-head-icon`)
      if (source !== nextSource || target !== nextTarget) {
        if (source) observer.unobserve(source)
        if (target) observer.unobserve(target)
        source = nextSource
        target = nextTarget
        if (source) {
          observer.observe(source)
        }
        if (target) observer.observe(target)
      }
      if (!source || !target) {
        svg.style.display = 'none'
        return
      }
      // Both the acknowledged bubble and the fresh reply header can move without
      // resizing. Follow those short entrance animations on every painted frame.
      const moving = [source, target.closest('.chat-entry')].some((element) =>
        element?.getAnimations().some((animation) => animation.playState === 'running' || animation.pending))
      if (moving) schedule()
      const bounds = container.getBoundingClientRect()
      const origin = host.getBoundingClientRect()
      const bubble = source.getBoundingClientRect()
      const icon = target.getBoundingClientRect()
      const startX = bubble.left + bubble.width / 2 - bounds.left - container.clientLeft
      const startY = bubble.bottom - bounds.top - container.clientTop
      const endX = icon.left + icon.width / 2 - bounds.left - container.clientLeft
      const endY = icon.top - bounds.top - container.clientTop
      // Leave the bubble's bottom centre, then turn through the gap to the avatar.
      if (!bubble.width || !icon.width || startX <= endX || endY <= startY
        || startY > container.clientHeight || endY < 0) {
        svg.style.display = 'none'
        return
      }
      const middleY = (startY + endY) / 2
      const radius = Math.min(8, (startX - endX) / 2, (endY - startY) / 4)
      const path = `M ${startX} ${startY} V ${middleY - radius} Q ${startX} ${middleY} ${startX - radius} ${middleY} H ${endX + radius} Q ${endX} ${middleY} ${endX} ${middleY + radius} V ${endY}`
      // Apply the measurement in this frame. A queued React state commit can lag
      // behind a scroll or the browser's scroll anchoring and detach the wire.
      Object.assign(svg.style, {
        display: 'block',
        left: `${bounds.left - origin.left + container.clientLeft}px`,
        top: `${bounds.top - origin.top + container.clientTop}px`,
        width: `${container.clientWidth}px`,
        height: `${container.clientHeight}px`
      })
      for (const segment of svg.querySelectorAll('path')) {
        if (segment.getAttribute('d') !== path) segment.setAttribute('d', path)
      }
    }
    const schedule = () => {
      if (!disposed && !frame) frame = requestAnimationFrame(() => {
        frame = 0
        measure()
      })
    }
    refresh.current = measure
    observer.observe(container)
    const mutations = new MutationObserver(schedule)
    mutations.observe(container, { subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ['open', 'hidden', 'class', 'style'] })
    container.addEventListener('scroll', measure, { passive: true })
    container.addEventListener('animationstart', schedule, true)
    container.addEventListener('load', schedule, true)
    window.addEventListener('resize', schedule)
    document.fonts.addEventListener('loadingdone', schedule)
    measure()
    schedule()
    return () => {
      disposed = true
      refresh.current = null
      cancelAnimationFrame(frame)
      observer.disconnect()
      mutations.disconnect()
      reduced.removeEventListener('change', motionChanged)
      svg.removeEventListener('animationend', animationEnded)
      container.removeEventListener('scroll', measure)
      container.removeEventListener('animationstart', schedule, true)
      container.removeEventListener('load', schedule, true)
      window.removeEventListener('resize', schedule)
      document.fonts.removeEventListener('loadingdone', schedule)
    }
  }, [list, view, messageId])

  useLayoutEffect(() => { refresh.current?.() })

  return layer
}

// Clipped to the message viewport, with no effect on scrolling, selection or hit testing.
export function ChatTurnFlow({ layer, messageId }: {
  layer: RefObject<SVGSVGElement | null>
  messageId: string
}) {
  const revealId = useId()
  return <svg ref={layer} className="chat-turn-flow" style={{ display: 'none' }} aria-hidden="true" focusable="false" data-message-id={messageId}>
    <defs>
      <mask id={revealId} maskUnits="userSpaceOnUse" x="0" y="0" width="100%" height="100%">
        <path className="chat-turn-flow-reveal" pathLength="1" />
      </mask>
    </defs>
    <g mask={`url(#${revealId})`}>
      <path className="chat-turn-flow-track" />
      <path className="chat-turn-flow-stream chat-turn-flow-glow" />
      <path className="chat-turn-flow-stream" />
    </g>
  </svg>
}
