import { grow, type Rect } from './pet-path'
import { COMPOSER_LEDGES } from './pet-perches'

// What the pet keeps out of the way of. It is a guest on the interface: it never covers the box
// the user types in, the text they selected, a message that just came up, or the built-in
// browser, which is a native view nothing drawn here can cover anyway. While a dialog or a menu is
// up, it is not there at all.

// The little of a document this reads, so a test can hand it a stand-in.
export type YieldDocument = {
  hidden: boolean
  activeElement: Element | null
  querySelector(selectors: string): Element | null
  querySelectorAll(selectors: string): Iterable<Element>
  getSelection?(): { isCollapsed: boolean; rangeCount: number; getRangeAt(index: number): { getBoundingClientRect(): DOMRectReadOnly } } | null
}

const HIDES = 'dialog[open], .context-menu, .menu, .conversation-peek'
const AVOIDS = '.browser-stage, .toast, .usage-card, [data-pet-avoid]'
const EDITABLE = 'input, textarea, select, [contenteditable="true"], .xterm'
const TYPING_MARGIN = 24

export const rectOf = (element: Element): Rect => {
  const box = element.getBoundingClientRect()
  return { left: box.left, top: box.top, right: box.right, bottom: box.bottom }
}

const shown = (rect: Rect) => rect.right > rect.left && rect.bottom > rect.top

export function hideReason(doc: YieldDocument): 'hidden' | 'overlay' | null {
  if (doc.hidden) return 'hidden'
  return doc.querySelector(HIDES) ? 'overlay' : null
}

export function avoidRects(doc: YieldDocument): Rect[] {
  const rects: Rect[] = []
  for (const element of doc.querySelectorAll(AVOIDS)) {
    const rect = rectOf(element)
    if (shown(rect)) rects.push(rect)
  }
  const active = doc.activeElement
  if (active && active.matches(EDITABLE)) {
    const rect = rectOf(active)
    if (shown(rect)) {
      const margin = grow(rect, TYPING_MARGIN)
      const card = active.closest(COMPOSER_LEDGES)
      if (card) margin.top = Math.min(rect.top, Math.max(margin.top, rectOf(card).top + card.clientTop))
      rects.push(margin)
    }
  }
  const selection = doc.getSelection?.()
  if (selection && !selection.isCollapsed && selection.rangeCount > 0) {
    const box = selection.getRangeAt(0).getBoundingClientRect()
    const rect = { left: box.left, top: box.top, right: box.right, bottom: box.bottom }
    if (shown(rect)) rects.push(rect)
  }
  return rects
}
