import { reportBrowserBounds } from './desktop-bridge'

const settleMs = 400
const wakeEvents = ['resize', 'scroll', 'pointerdown', 'pointerup', 'transitionstart', 'transitionend', 'animationstart', 'animationend'] as const

export function watchBrowserStage(element: HTMLElement, onBounds: (rect: DOMRect) => void) {
  let last = ''
  let handle = 0
  let until = 0
  const measure = () => {
    const rect = element.getBoundingClientRect()
    const key = `${rect.x},${rect.y},${rect.width},${rect.height}`
    if (key === last) return false
    last = key
    onBounds(rect)
    reportBrowserBounds(rect)
    return true
  }
  const tick = () => {
    if (measure()) until = performance.now() + settleMs
    handle = performance.now() < until ? requestAnimationFrame(tick) : 0
  }
  const wake = () => {
    until = performance.now() + settleMs
    if (!handle) handle = requestAnimationFrame(tick)
  }
  measure()
  const observer = new ResizeObserver(wake)
  observer.observe(element)
  observer.observe(document.documentElement)
  // Adjacent panels can move the stage without resizing it.
  const changes = new MutationObserver(records => {
    if (records.some(record => !element.contains(record.target))) wake()
  })
  changes.observe(document.body, { subtree: true, childList: true, attributes: true })
  for (const name of wakeEvents) window.addEventListener(name, wake, { capture: true, passive: true })
  return () => {
    if (handle) cancelAnimationFrame(handle)
    observer.disconnect()
    changes.disconnect()
    for (const name of wakeEvents) window.removeEventListener(name, wake, true)
  }
}
