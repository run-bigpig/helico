import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type PointerEvent } from 'react'
import type { BrowserTab } from '@helico/protocol'
import { watchBrowserStage } from '../browser-stage-bounds'
import { showNativeBrowserTab, type BrowserBounds, type BrowserSurfaceFrame, type BrowserSurfaceInput } from '../desktop-bridge'
import { t } from '../i18n'

const navigationKeys = new Set(['Enter', 'Tab', 'Escape', 'Backspace', 'Delete', 'ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown', 'Home', 'End', 'PageUp', 'PageDown'])
const zoomKeys = new Set(['=', '+', '-', '0'])
const readNoPresentation = () => null
const subscribeNoPresentation = () => () => {}

function modifiers(event: Pick<KeyboardEvent, 'altKey' | 'ctrlKey' | 'metaKey' | 'shiftKey'>): number {
  return Number(event.altKey) | (Number(event.ctrlKey) << 1) | (Number(event.metaKey) << 2) | (Number(event.shiftKey) << 3)
}

export function BrowserSurface({ tab, devTools = false }: { tab: Pick<BrowserTab, 'id' | 'url' | 'title' | 'viewport'>; devTools?: boolean }) {
  const stage = useRef<HTMLDivElement>(null)
  const image = useRef<HTMLImageElement>(null)
  const keyboard = useRef<HTMLTextAreaElement>(null)
  const token = useRef('')
  const queued = useRef<Promise<void>>(Promise.resolve())
  const currentFrame = useRef<BrowserSurfaceFrame | null>(null)
  const composing = useRef(false)
  const focused = useRef(false)
  const moves = useRef<BrowserSurfaceInput | null>(null)
  const pendingMove = useRef(false)
  const [frame, setFrame] = useState<BrowserSurfaceFrame | null>(null)
  const view = window.helico?.browserSurface
  const controller = devTools ? undefined : view?.presentation
  const presentation = useSyncExternalStore(controller?.subscribe ?? subscribeNoPresentation, controller?.read ?? readNoPresentation)
  const [stageBounds, setStageBounds] = useState<BrowserBounds | null>(null)
  const bounds = presentation?.bounds
  const blocked = Boolean(presentation && (presentation.occluded || !presentation.token || !bounds?.width || !bounds.height))
  const hidden = useRef(blocked)
  hidden.current = blocked

  useLayoutEffect(() => {
    if (!controller) return
    showNativeBrowserTab(tab.id)
    return () => showNativeBrowserTab(null)
  }, [controller, tab.id])

  useLayoutEffect(() => {
    const element = stage.current
    if (!controller || !element) return
    return watchBrowserStage(element, setStageBounds)
  }, [controller])

  useLayoutEffect(() => {
    if (!blocked) return
    moves.current = null
    composing.current = false
    keyboard.current?.blur()
  }, [blocked])

  const selection = presentation?.token
  const geometry = useRef(bounds)
  geometry.current = bounds

  useEffect(() => {
    if (!view) return
    currentFrame.current = null
    setFrame(null)
    let released = false
    let timer = 0
    let handle = ''

    const capture = async () => {
      const element = stage.current
      if (!element || released) return
      try {
        const rect = geometry.current
        const width = Math.round(rect?.width ?? element.clientWidth)
        const height = Math.round(rect?.height ?? element.clientHeight)
        if (!document.hidden && !hidden.current && width > 0 && height > 0) {
          const frame = await view.frame(handle, { width, height })
          if (released) return
          if (currentFrame.current?.jpeg !== frame.jpeg) setFrame(frame)
          currentFrame.current = frame
        }
      } catch {
        if (!released) {
          currentFrame.current = null
          setFrame(null)
        }
      }
      if (!released) timer = window.setTimeout(() => void capture(), document.hidden ? 350 : 80)
    }

    const start = (attached: string) => {
      if (released) return view.detach(attached)
      handle = attached
      token.current = attached
      return capture()
    }
    if (controller) {
      if (selection) void start(selection)
    } else {
      void view.attach(tab.id).then(start).catch(() => {})
    }

    return () => {
      released = true
      window.clearTimeout(timer)
      moves.current = null
      if (token.current === handle) token.current = ''
      if (handle && !controller) void view.detach(handle).catch(() => {})
      if (!devTools && focused.current) {
        focused.current = false
        view.focusChanged(tab.id, false)
      }
    }
  }, [controller, selection, tab.id, devTools, view])

  const changeFocus = (value: boolean) => {
    if (devTools || focused.current === value) return
    focused.current = value
    window.helico?.browserSurface?.focusChanged(tab.id, value)
  }

  const send = (event: BrowserSurfaceInput) => {
    const view = window.helico?.browserSurface
    const handle = token.current
    if (!view || !handle || hidden.current) return Promise.resolve()
    queued.current = queued.current.then(() => {
      const state = controller?.read()
      if (token.current !== handle || hidden.current || state && (state.occluded || state.token !== handle)) return
      return view.input(handle, event)
    }).catch(() => {})
    return queued.current
  }

  const position = (clientX: number, clientY: number) => {
    const bounds = image.current?.getBoundingClientRect()
    const viewport = currentFrame.current?.viewport
    if (!bounds || !viewport || !bounds.width || !bounds.height) return null
    return {
      x: Math.min(viewport.width - 1, Math.max(0, (clientX - bounds.left) * viewport.width / bounds.width)),
      y: Math.min(viewport.height - 1, Math.max(0, (clientY - bounds.top) * viewport.height / bounds.height)),
    }
  }

  useEffect(() => {
    const element = stage.current
    if (!element) return
    const wheel = (event: WheelEvent) => {
      if (event.target !== image.current) return
      const point = position(event.clientX, event.clientY)
      if (!point) return
      event.preventDefault()
      const scale = event.deltaMode === 0 ? 1 : event.deltaMode === 1 ? 16 : element.clientHeight
      void send({ kind: 'wheel', ...point, deltaX: event.deltaX * scale, deltaY: event.deltaY * scale, modifiers: modifiers(event) })
    }
    element.addEventListener('wheel', wheel, { passive: false })
    return () => element.removeEventListener('wheel', wheel)
  }, [])

  const pointer = (kind: 'down' | 'up' | 'move', event: PointerEvent<HTMLImageElement>) => {
    const point = position(event.clientX, event.clientY)
    if (!point) return
    if (kind === 'down') {
      event.preventDefault()
      event.currentTarget.setPointerCapture(event.pointerId)
      const bounds = stage.current?.getBoundingClientRect()
      if (keyboard.current && bounds) {
        keyboard.current.style.left = `${event.clientX - bounds.left}px`
        keyboard.current.style.top = `${event.clientY - bounds.top}px`
        keyboard.current.focus({ preventScroll: true })
      }
    }
    const payload = { kind, ...point, button: event.button, buttons: event.buttons, clicks: event.detail, modifiers: modifiers(event) }
    if (kind !== 'move') {
      if (moves.current && kind === 'up') void send(moves.current)
      moves.current = null
      void send(payload)
      return
    }
    moves.current = payload
    if (pendingMove.current) return
    pendingMove.current = true
    void queued.current.then(() => {
      const latest = moves.current
      moves.current = null
      pendingMove.current = false
      if (latest) void send(latest)
    })
  }

  const label = tab.title || (tab.url && tab.url !== 'about:blank' ? tab.url : t('BrowserPanel.newTab'))
  return <div ref={stage} className="browser-stage" data-held={tab.viewport ? '' : undefined}>
    <div className="browser-surface-viewport" style={bounds && stageBounds ? {
      inset: 'auto', left: bounds.x - stageBounds.x, top: bounds.y - stageBounds.y, width: bounds.width, height: bounds.height,
    } : undefined}>
    {!blocked && frame && <img ref={image} className="browser-surface-frame" draggable={false} alt={label}
      width={frame.viewport.width} height={frame.viewport.height} src={`data:image/jpeg;base64,${frame.jpeg}`}
      onContextMenu={(event) => event.preventDefault()}
      onPointerDown={(event) => pointer('down', event)} onPointerUp={(event) => pointer('up', event)} onPointerMove={(event) => pointer('move', event)} />}
    </div>
    <textarea ref={keyboard} className="browser-surface-keyboard" aria-label={label}
      disabled={blocked}
      onFocus={() => changeFocus(true)} onBlur={() => changeFocus(false)}
      onCompositionStart={() => { composing.current = true }}
      onCompositionEnd={(event) => {
        composing.current = false
        if (event.data) void send({ kind: 'text', text: event.data })
        event.currentTarget.value = ''
      }}
      onInput={(event) => {
        const input = event.nativeEvent as InputEvent
        if (composing.current || input.isComposing) return
        const text = event.currentTarget.value
        if (text && input.inputType !== 'insertFromComposition') void send({ kind: 'text', text })
        event.currentTarget.value = ''
      }}
      onKeyDown={(event) => {
        if (composing.current || event.nativeEvent.isComposing || event.defaultPrevented) return
        if (!devTools) {
          if (window.helico?.browserSurface?.shortcut(event.nativeEvent)) {
            event.preventDefault()
            return
          }
          if (event.key === 'Escape') {
            event.preventDefault()
            if (event.shiftKey) void send({ kind: 'key', key: 'Escape' })
            else event.currentTarget.blur()
            return
          }
          const command = window.helico?.platform === 'darwin' ? event.metaKey : event.ctrlKey
          if (command && !event.altKey && zoomKeys.has(event.key)) {
            event.preventDefault()
            return
          }
        }
        const shortcut = (event.ctrlKey || event.metaKey || event.altKey) && event.key.length === 1
        if (!shortcut && !navigationKeys.has(event.key) && !/^F(?:[1-9]|1[0-2])$/.test(event.key)) return
        if (shortcut && event.key.toLowerCase() === 'v') return
        event.preventDefault()
        void send({ kind: 'key', key: event.key, modifiers: modifiers(event) })
      }} />
  </div>
}
