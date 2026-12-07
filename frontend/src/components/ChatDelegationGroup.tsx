import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { AgentCall } from '@helico/protocol'
import { DelegationParticles, fanoutMood, lineOver, lineState, type FanoutLayout } from '../delegation-particles'
import { t } from '../i18n'
import { messageTime } from '../labels'
import { ChatDelegationCard } from './ChatDelegationCard'
import { useBackgroundRest } from '../background-rest'
import helicoLogo from '../assets/helico.webp'

const FLASH_MS = 280

function summary(calls: readonly AgentCall[]): string {
  const states = calls.map(lineState)
  const count = (...wanted: string[]) => states.filter((state) => wanted.includes(state)).length
  const working = count('running', 'queued'), awaiting = count('awaiting'), done = count('completed'), failed = count('failed')
  return [
    working && t('AgentProfiles.summaryWorking', { count: working }),
    awaiting && t('AgentProfiles.summaryAwaiting', { count: awaiting }),
    done && t('AgentProfiles.summaryDone', { count: done }),
    failed && t('AgentProfiles.summaryFailed', { count: failed })
  ].filter(Boolean).join(' · ')
}

// One quiet source mark, the member cards, and their relationships. New work and returned
// results briefly travel along the lines; historical records and settled calls stay still.
export function ChatDelegationGroup({ calls, fresh = false }: { calls: readonly AgentCall[]; fresh?: boolean }) {
  const ordered = useMemo(() => [...calls].sort((a, b) => a.createdAt - b.createdAt || a.id.localeCompare(b.id)), [calls])
  const states = ordered.map(lineState)
  const mood = fanoutMood(states)
  const single = ordered.length === 1
  const over = states.every(lineOver)
  const root = useRef<HTMLElement>(null)
  const canvas = useRef<HTMLCanvasElement>(null)
  const core = useRef<HTMLDivElement>(null)
  const caller = useRef<HTMLDivElement>(null)
  const particles = useRef<DelegationParticles | null>(null)
  const seen = useRef<Set<string> | null>(null)
  const wasOver = useRef(over)
  const [flash, setFlash] = useState(false)
  const [lift, setLift] = useState(0)

  // Where the lines run, in the canvas's own pixels.
  const measure = (): FanoutLayout | null => {
    const box = root.current?.getBoundingClientRect()
    const mark = core.current?.getBoundingClientRect()
    if (!box || !mark || !root.current || mark.width === 0) return null
    const ends = [...root.current.querySelectorAll('.chat-delegation')].map((card) => {
      const edge = card.getBoundingClientRect()
      const anchor = card.querySelector('[data-line-end]')?.getBoundingClientRect() ?? edge
      return { x: edge.left - box.left - 1, y: anchor.top + anchor.height / 2 - box.top }
    })
    return { caller: { x: mark.right - box.left + 2, y: mark.top + mark.height / 2 - box.top }, ends }
  }
  const measureRef = useRef(measure)
  measureRef.current = measure

  useEffect(() => {
    const element = canvas.current
    if (!element) return
    const engine = new DelegationParticles(element, () => measureRef.current())
    particles.current = engine
    const resized = new ResizeObserver(() => engine.wake())
    if (root.current) resized.observe(root.current)
    return () => { resized.disconnect(); engine.dispose(); particles.current = null }
  }, [])

  // One member: the caller stands level with its agent, so the line runs straight. Measured from
  // the top of the fan-out, so measuring again gives the same answer.
  useLayoutEffect(() => {
    const align = () => {
      const box = root.current?.getBoundingClientRect()
      const avatar = root.current?.querySelector('.chat-delegation [data-line-end]')?.getBoundingClientRect()
      const mark = core.current?.getBoundingClientRect()
      const top = caller.current?.getBoundingClientRect().top
      if (!single || !box || !avatar || !mark || top === undefined) { setLift(0); return }
      setLift(Math.round(avatar.top + avatar.height / 2 - box.top - (mark.top + mark.height / 2 - top)))
    }
    align()
    if (!single || !root.current) return
    const resized = new ResizeObserver(align)
    resized.observe(root.current)
    return () => resized.disconnect()
  }, [single])

  const key = states.join()
  useEffect(() => { particles.current?.setStates(states) }, [key])

  // Work going out: for a batch that arrived while the chat was open, all of it; afterwards, each
  // call that joins it. One already there when the chat opened is simply there.
  useEffect(() => {
    const ids = ordered.map((call) => call.id)
    if (seen.current === null) {
      seen.current = new Set(fresh ? [] : ids)
    }
    const known = seen.current
    const fresher = ids.flatMap((id, line) => known.has(id) ? [] : [line])
    for (const id of ids) known.add(id)
    if (fresher.length) { particles.current?.dispatch(fresher); setFlash(!useBackgroundRest.getState().resting) }
  }, [ordered.map((call) => call.id).join()])

  // A batch ending in view gets one brief emphasis, with its actual terminal colour.
  useEffect(() => {
    if (over && !wasOver.current) { particles.current?.converge(); setFlash(!useBackgroundRest.getState().resting) }
    wasOver.current = over
  }, [over])

  useEffect(() => {
    if (!flash) return
    const timer = setTimeout(() => setFlash(false), FLASH_MS)
    return () => clearTimeout(timer)
  }, [flash])

  const first = ordered[0]
  return <section ref={root} className="chat-delegation-group" data-single={single || undefined} aria-label={t('AgentProfiles.groupLabel', { count: ordered.length })}>
    <canvas ref={canvas} className="chat-delegation-lines" aria-hidden="true" />
    <div ref={caller} className="chat-delegation-caller" data-mood={states.every((state) => state === 'cancelled') ? 'cancelled' : mood} data-flash={flash || undefined} style={lift ? { marginTop: lift } : undefined}>
      <div ref={core} className="chat-delegation-core" aria-hidden="true">
        <img src={helicoLogo} alt="" width={24} height={24} draggable={false} />
      </div>
      <span className="chat-delegation-caller-name">{t('AgentProfiles.mainConversation')}</span>
      {first && <time className="chat-delegation-caller-meta" dateTime={new Date(first.createdAt).toISOString()}>{t('AgentProfiles.dispatchedAt', { time: messageTime(first.createdAt) })}</time>}
      {!single && <span className="chat-delegation-caller-meta" role="status">{summary(ordered)}</span>}
    </div>
    <div className="chat-delegation-cards">
      {ordered.map((call) => <ChatDelegationCard key={call.id} call={call} fresh={fresh} />)}
    </div>
  </section>
}
