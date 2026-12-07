import { useEffect, useEffectEvent, useRef, useState, type CSSProperties } from 'react'
import { BUILTIN_PET_ID } from '@helico/protocol'
import type { DesktopPetState, PetGesture } from '../desktop-pet'
import type { DesktopPetSignal } from '../desktop-pet-activity'
import { desktopPetActions, desktopPetLanding, desktopPetRest, desktopPetSteps, desktopPetWave, type DesktopPetStep } from '../desktop-pet-actions'
import { t, useLocale } from '../i18n'
import { freshMemory, pickBit, remember } from '../pet-brain'
import { PET_FRAME_SIZE } from '../pet-art-layout'
import { usePetResource } from '../pet-library'
import type { Spot } from '../pet-path'
import { useReducedMotion } from '../reduced-motion'
import { PetSprite } from './PetSprite'
import { desktopPetMask } from './desktop-pet-mask'
import type { PetPose } from './pet-skin'
import './desktop-pet.css'

type Action = { idle: boolean; notice?: string; steps: readonly DesktopPetStep[] }
const pet = window.helico?.desktopPet
const speech = {
  running: 'Pet.agentRunning',
  approval: 'Pet.agentApproval',
  question: 'Pet.agentQuestion',
  reply: 'Pet.agentReply',
  review: 'Pet.agentReview',
  failed: 'Pet.agentFailed',
} as const satisfies Record<Exclude<DesktopPetSignal, 'idle'>, string>

export function DesktopPet() {
  const [state, setState] = useState<DesktopPetState | null>(null)
  const { size = 80, level = 'off', style = BUILTIN_PET_ID } = state?.preferences ?? {}
  const mood = state?.activity.mood ?? 'idle'
  const signal = state?.activity.signal ?? 'idle'
  const target = state?.activity.target
  const message = signal === 'idle' ? null : t(speech[signal])
  const title = state?.activity.title
  const statusLabel = message && [message, title].filter(Boolean).join(' · ')
  const bubble = state?.bubble
  const attentionKey = (signal === 'approval' || signal === 'question' || signal === 'reply') && target
    ? JSON.stringify([signal, target.kind, target.id, target.conversationId, state?.activity.revision]) : null
  const paused = state?.paused ?? true
  const receivedState = state !== null
  const locale = useLocale((state) => state.locale)
  const resource = usePetResource(style)
  const reduced = useReducedMotion()
  const [active, setActive] = useState(!document.hidden)
  const [pointer, setPointer] = useState<'held' | 'grabbed' | null>(null)
  const [gaze, setGaze] = useState<Spot | null>(null)
  const [action, setAction] = useState<Action | null>(null)
  const memory = useRef(freshMemory())
  const facingLeft = useRef(false)
  const asleepWhenPressed = useRef(false)
  const wasGrabbed = useRef(false)
  const noticed = useRef<string | null>(null)
  const presentQueue = useRef(Promise.resolve())
  const canAnimate = active && !paused && !reduced && level !== 'off'
  const idleMood = mood === 'idle'

  const candidate = action?.steps[0]
  const walkingCandidate = !!candidate?.move && candidate.pose !== 'jumping'
  const applicable = (!action?.notice || action.notice === attentionKey) && (!action?.idle || (idleMood && !(gaze && walkingCandidate)))
  const step = canAnimate && !pointer && applicable ? candidate : undefined
  const grabbed = canAnimate && pointer === 'grabbed'
  const moodPose: PetPose = mood === 'review' ? 'sit' : mood
  const pose = grabbed ? 'hang' : step?.pose ?? moodPose
  const airborne = !!step?.move && pose === 'jumping'
  const walking = !!step?.move && !airborne
  const flipped = step?.move?.facingLeft ?? facingLeft.current
  const foot = Math.round(resource.manifest.rig.layout.idleFloor / PET_FRAME_SIZE * size)

  const gesture = useEffectEvent((event: PetGesture) => {
    if (event === 'held') asleepWhenPressed.current = pose === 'nap'
    const landing = event === 'released' && wasGrabbed.current
    wasGrabbed.current = event === 'grabbed'
    setPointer(event === 'held' || event === 'grabbed' ? event : null)
    if (event === 'greet' && canAnimate) {
      const steps = asleepWhenPressed.current ? [desktopPetLanding, desktopPetWave] : [desktopPetWave]
      setAction({ idle: false, steps })
    } else if (landing && canAnimate) {
      setAction({ idle: false, steps: [desktopPetLanding] })
    } else {
      setAction(null)
    }
  })

  useEffect(() => {
    const visible = () => setActive(!document.hidden)
    document.addEventListener('visibilitychange', visible)
    let live = true
    let received = false
    const acceptState = (snapshot: DesktopPetState) => {
      setState(snapshot)
      setGaze(snapshot.gaze ?? null)
    }
    const stopState = pet?.onState((snapshot) => {
      received = true
      acceptState(snapshot)
    })
    const stopGesture = pet?.onGesture((event) => gesture(event))
    const stopGaze = pet?.onGaze(setGaze)
    void pet?.State().then((snapshot) => {
      if (live && !received && snapshot) acceptState(snapshot)
    }).catch(() => {})
    return () => {
      live = false
      document.removeEventListener('visibilitychange', visible)
      stopState?.()
      stopGesture?.()
      stopGaze?.()
    }
  }, [])

  useEffect(() => {
    if (!attentionKey) noticed.current = null
    else if (canAnimate && !pointer && noticed.current !== attentionKey) {
      noticed.current = attentionKey
      setAction({ idle: false, notice: attentionKey, steps: [desktopPetWave] })
    }
  }, [attentionKey, canAnimate, pointer])

  useEffect(() => {
    if (action && !step) setAction((current) => current === action ? null : current)
  }, [action, step])

  useEffect(() => {
    if (!canAnimate || !idleMood || pointer || gaze || action || !pet) return
    const host = pet
    let live = true
    let timer: ReturnType<typeof setTimeout>
    function next() {
      timer = setTimeout(() => { void act().catch(() => { if (live) next() }) }, desktopPetRest(level, Math.random))
    }
    async function act() {
      const now = performance.now()
      const bit = pickBit(desktopPetActions, {
        now, level, mood, reduced, typingUntil: 0, idleFor: 0,
        pointer: null, pointerDistance: null, urge: null, message: null, on: 'floor', random: Math.random,
      }, memory.current)
      const area = bit?.id === 'walk' || bit?.id === 'hop' ? await host.Area() : null
      if (!live) return
      if (bit) {
        const steps = desktopPetSteps(bit.id, size, area, Math.random)
        memory.current = remember(memory.current, bit.id, now)
        if (steps.length) {
          setAction({ idle: true, steps })
          return
        }
      }
      next()
    }
    next()
    return () => { live = false; clearTimeout(timer) }
  }, [canAnimate, idleMood, pointer, gaze, action, level, mood, reduced, size])

  useEffect(() => {
    if (!pet || !receivedState) return
    const host = pet
    let live = true
    let started = false
    let timer: ReturnType<typeof setTimeout> | undefined
    function finish() {
      setAction((current) => {
        if (!step || current?.steps[0] !== step) return current
        return current.steps.length > 1 ? { ...current, steps: current.steps.slice(1) } : null
      })
    }

    // Install the native silhouette before moving the window. A superseded move
    // finishes stopping on this same queue before any later pose can start.
    const update = presentQueue.current.then(async () => {
      if (!live) return
      const mask = await desktopPetMask(resource, pose, walking, flipped, airborne)
      if (!live) return
      await host.Present(size, foot, mask)
      if (!live || !step) return
      if (step.move) {
        started = await host.Move(step.move.points, step.duration)
        if (!live) return
        if (!started) { finish(); return }
        facingLeft.current = step.move.facingLeft
      }
      timer = setTimeout(finish, step.duration + (started ? 34 : 0))
    })
    presentQueue.current = update.catch(() => { if (live) finish() })
    return () => {
      live = false
      clearTimeout(timer)
      if (step?.move) {
        presentQueue.current = presentQueue.current.then(async () => { if (started) await host.Stop() }).catch(() => {})
      }
    }
  }, [receivedState, resource, pose, walking, flipped, airborne, size, foot, step])

  const look = canAnimate && !pointer && !step?.move ? gaze ?? step?.look : undefined
  const lookX = (look?.x ?? 0) * .72 * (flipped ? -1 : 1)
  const lookY = (look?.y ?? 0) * .42
  if (!receivedState) return null
  return <button type="button" tabIndex={-1} className="desktop-pet" aria-label={statusLabel || t('Pet.ariaName')} title={statusLabel ?? undefined}
    data-airborne={airborne || undefined} data-grabbed={grabbed || undefined} data-paused={paused || undefined}
    style={{ '--custom-contextmenu': locale === 'zh-CN' ? 'desktop-pet-zh' : 'desktop-pet-en' } as CSSProperties}>
    <span className="desktop-pet-sprite" data-flipped={flipped || undefined}
      style={{ left: bubble?.spriteX ?? 0, top: bubble?.spriteY ?? 0, width: size, height: size }}>
      <PetSprite resource={resource} pose={pose} walking={walking} lookX={lookX} lookY={lookY} reduced={reduced} size={size} workstation={false} />
    </span>
    {bubble && message && <span className="desktop-pet-bubble" data-signal={signal} data-below={bubble.below || undefined}
      data-actionable={!!target || undefined} aria-hidden="true"
      style={{ left: bubble.x, top: bubble.y, width: bubble.width, height: bubble.height, '--bubble-tail-x': `${bubble.tailX}px` } as CSSProperties}>
      <span className="desktop-pet-message">{message}</span>
      {title && <span className="desktop-pet-topic" dir="auto">{title}</span>}
    </span>}
  </button>
}
