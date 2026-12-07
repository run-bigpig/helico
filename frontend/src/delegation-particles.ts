import type { AgentCall } from '@helico/protocol'
import { onThemeChange } from './appearance'
import { useBackgroundRest } from './background-rest'

export type LineState = 'queued' | 'running' | 'awaiting' | 'completed' | 'failed' | 'cancelled'

export function lineState(call: Pick<AgentCall, 'state'>): LineState {
  return call.state === 'starting' ? 'running' : call.state
}

export type FanoutMood = 'running' | 'awaiting' | 'completed' | 'failed'

export function fanoutMood(states: readonly LineState[]): FanoutMood {
  if (states.includes('awaiting')) return 'awaiting'
  if (states.some((state) => state === 'running' || state === 'queued')) return 'running'
  return states.includes('failed') ? 'failed' : 'completed'
}

export function lineOver(state: LineState): boolean {
  return state === 'completed' || state === 'failed' || state === 'cancelled'
}

type Point = { x: number; y: number }
type Path = { from: Point; to: Point; c1: Point; c2: Point }
type Dot = { line: number; returning: boolean; startedAt: number }
type Palette = Record<LineState | 'track', string>

export type FanoutLayout = { caller: Point; ends: Point[] }

const FLOW_MS = 320
const MAX_DOTS = 2

function at(path: Path, t: number): Point {
  const u = 1 - t
  return {
    x: u * u * u * path.from.x + 3 * u * u * t * path.c1.x + 3 * u * t * t * path.c2.x + t * t * t * path.to.x,
    y: u * u * u * path.from.y + 3 * u * u * t * path.c1.y + 3 * u * t * t * path.c2.y + t * t * t * path.to.y
  }
}

// Relationships remain visible. Only new dispatches and returned results move along them;
// a running or waiting call never keeps the canvas drawing by itself.
export class DelegationParticles {
  private readonly context: CanvasRenderingContext2D | null
  private readonly media = matchMedia('(prefers-reduced-motion: reduce)')
  private readonly observer: IntersectionObserver | null
  private readonly offTheme: () => void
  private readonly offRest: () => void
  private states: LineState[] = []
  private dots: Dot[] = []
  private frame = 0
  private visible = true
  private disposed = false
  private colors: Palette | null = null

  private readonly onVisibility = () => this.wake()
  private readonly onMotion = () => this.wake()

  constructor(private readonly canvas: HTMLCanvasElement, private readonly measure: () => FanoutLayout | null) {
    this.context = canvas.getContext('2d')
    this.observer = typeof IntersectionObserver === 'undefined' ? null : new IntersectionObserver(([entry]) => {
      this.visible = entry?.isIntersecting ?? true
      this.wake()
    })
    this.observer?.observe(canvas)
    document.addEventListener('visibilitychange', this.onVisibility)
    this.media.addEventListener('change', this.onMotion)
    this.offRest = useBackgroundRest.subscribe(() => this.wake())
    this.offTheme = onThemeChange(() => {
      this.colors = null
      this.wake()
    })
  }

  dispose(): void {
    this.disposed = true
    cancelAnimationFrame(this.frame)
    this.dots = []
    this.observer?.disconnect()
    document.removeEventListener('visibilitychange', this.onVisibility)
    this.media.removeEventListener('change', this.onMotion)
    this.offRest()
    this.offTheme()
  }

  private get still(): boolean {
    return this.media.matches || !this.visible || document.hidden || useBackgroundRest.getState().resting
  }

  setStates(states: LineState[]): void {
    const previous = this.states
    this.states = [...states]
    states.forEach((state, line) => {
      if (previous[line] !== undefined && previous[line] !== state && (state === 'completed' || state === 'failed')) {
        this.queue(line, true)
      }
    })
    this.wake()
  }

  dispatch(lines: readonly number[]): void {
    for (const line of lines) this.queue(line, false)
    this.wake()
  }

  // The group supplies its one short border emphasis. There is no terminal burst or ring.
  converge(): void {
    this.wake()
  }

  private queue(line: number, returning: boolean): void {
    if (this.still || this.dots.length >= MAX_DOTS || this.dots.some((dot) => dot.line === line && dot.returning === returning)) return
    this.dots.push({ line, returning, startedAt: performance.now() })
  }

  wake(): void {
    if (this.disposed) return
    if (this.still) this.dots = []
    if (!this.frame) this.frame = requestAnimationFrame((now) => this.draw(now))
  }

  private palette(): Palette {
    if (this.colors) return this.colors
    const read = (name: string, fallback: string) => {
      this.canvas.style.color = `var(${name}, ${fallback})`
      return getComputedStyle(this.canvas).color || fallback
    }
    this.colors = {
      queued: read('--accent', '#c2542d'),
      running: read('--status-running', '#2f6fdb'),
      awaiting: read('--warning', '#c79a1c'),
      completed: read('--status-done', '#3b8a4f'),
      failed: read('--danger', '#b3261e'),
      cancelled: read('--text-3', '#999'),
      track: read('--border-2', '#e3e3e3')
    }
    this.canvas.style.color = ''
    return this.colors
  }

  private path(line: number, layout: FanoutLayout): Path | null {
    const end = layout.ends[line]
    if (!end) return null
    const dx = end.x - layout.caller.x
    return {
      from: layout.caller, to: end,
      c1: { x: layout.caller.x + dx * 0.5, y: layout.caller.y },
      c2: { x: end.x - dx * 0.5, y: end.y }
    }
  }

  private draw(now: number): void {
    this.frame = 0
    const context = this.context
    const layout = this.measure()
    if (!context || !layout) { this.dots = []; return }
    const dpr = devicePixelRatio || 1
    const { clientWidth: width, clientHeight: height } = this.canvas
    if (this.canvas.width !== Math.round(width * dpr) || this.canvas.height !== Math.round(height * dpr)) {
      this.canvas.width = Math.round(width * dpr)
      this.canvas.height = Math.round(height * dpr)
    }
    context.setTransform(dpr, 0, 0, dpr, 0, 0)
    context.clearRect(0, 0, width, height)
    const palette = this.palette()
    this.states.forEach((state, line) => {
      const path = this.path(line, layout)
      if (!path) return
      context.beginPath()
      context.moveTo(path.from.x, path.from.y)
      context.bezierCurveTo(path.c1.x, path.c1.y, path.c2.x, path.c2.y, path.to.x, path.to.y)
      context.strokeStyle = state === 'queued' ? palette.track : palette[state]
      context.globalAlpha = state === 'queued' ? 1 : 0.35
      context.lineWidth = 1
      context.setLineDash(state === 'queued' || state === 'cancelled' || state === 'failed' ? [3, 4] : [])
      context.stroke()
    })
    context.setLineDash([])
    context.globalAlpha = 1
    if (this.still) this.dots = []
    this.dots = this.dots.filter((dot) => {
      const progress = Math.max(0, (now - dot.startedAt) / FLOW_MS)
      const path = this.path(dot.line, layout)
      if (progress >= 1 || !path) return false
      const point = at(path, dot.returning ? 1 - progress : progress)
      context.fillStyle = palette[this.states[dot.line] ?? 'queued']
      context.beginPath()
      context.arc(point.x, point.y, 2, 0, Math.PI * 2)
      context.fill()
      return true
    })
    if (this.dots.length) this.frame = requestAnimationFrame((next) => this.draw(next))
  }
}
