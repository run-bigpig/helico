import { create } from 'zustand'
import { useCore } from './core-store'
import { desktopPetActivity, type DesktopPetActivity } from './desktop-pet-activity'
import type { PetLevel } from './pet-brain'
import type { Spot } from './pet-path'
import { usePreferences } from './preferences'

type PetDisplay = 'inactive' | 'loading' | 'visible' | 'hidden'
export type PetGesture = 'held' | 'grabbed' | 'greet' | 'released'
type DesktopPetPreferences = { enabled: boolean; style: string; size: number; level: PetLevel }
type PetBubbleLayout = {
  x: number; y: number; width: number; height: number; tailX: number; below: boolean; spriteX: number; spriteY: number
}
export type DesktopPetState = { activity: DesktopPetActivity; preferences: DesktopPetPreferences; paused: boolean; gaze: Spot | null; bubble: PetBubbleLayout | null }

export type PetHitRun = { y: number; from: number; to: number }
export type PetTravelArea = { x: number; y: number; left: number; top: number; right: number; bottom: number }
export type PetTravelPoint = { x: number; y: number; offset: number }

export type DesktopPetBridge = {
  Area(): Promise<PetTravelArea | null>
  Move(points: PetTravelPoint[], duration: number): Promise<boolean>
  Present(size: number, foot: number, mask: PetHitRun[]): Promise<void>
  SetPreferences(preferences: DesktopPetPreferences): Promise<string>
  SetActivity(activity: DesktopPetActivity): Promise<void>
  State(): Promise<DesktopPetState | null>
  Show(): Promise<string>
  Stop(): Promise<void>
  onDisplay(listener: (display: PetDisplay) => void): () => void
  onState(listener: (state: DesktopPetState) => void): () => void
  onGesture(listener: (gesture: PetGesture) => void): () => void
  onGaze(listener: (direction: Spot | null) => void): () => void
}

export const useDesktopPet = create<{ display: PetDisplay }>(() => ({ display: 'inactive' }))

let displayRevision = 0
function receiveDisplay(display: string) {
  if (display === 'inactive' || display === 'loading' || display === 'visible' || display === 'hidden') {
    displayRevision++
    useDesktopPet.setState({ display })
  }
}

export function followDesktopPetHost(): void {
  const bridge = window.helico?.desktopPet
  if (!bridge) return
  const pet = bridge

  pet.onDisplay(receiveDisplay)
  let previousPreferences = ''
  let delivery = Promise.resolve()
  function applyPreferences() {
    const { petLevel: level, petStyle: style, petSize: size, setup } = usePreferences.getState()
    const settings = { enabled: level !== 'off' && setup.status !== 'active', level, style, size }
    const key = JSON.stringify(settings)
    if (key === previousPreferences) return
    previousPreferences = key
    delivery = delivery.then(async () => {
      if (previousPreferences !== key) return
      const revision = displayRevision
      const display = await pet.SetPreferences(settings)
      if (revision === displayRevision) receiveDisplay(display)
    }).catch(() => {
      if (previousPreferences === key) previousPreferences = ''
      receiveDisplay('inactive')
    })
  }

  let previousState = ''
  function applyActivity() {
    const core = useCore.getState()
    const current = desktopPetActivity(core.connection === 'connected' ? core : null)
    const title = Array.from(current.title.replace(/\s+/g, ' ').trim()).slice(0, 96).join('')
    const activity = { ...current, title }
    const key = JSON.stringify(activity)
    if (key === previousState) return
    previousState = key
    delivery = delivery.then(() => pet.SetActivity(activity)).catch(() => { previousState = '' })
  }

  usePreferences.subscribe(applyPreferences)
  useCore.subscribe((next, previous) => {
    if (next.connection !== previous.connection || next.tasks !== previous.tasks ||
        next.conversations !== previous.conversations || next.unseen !== previous.unseen ||
        next.viewedFailures !== previous.viewedFailures ||
        next.squadRuns !== previous.squadRuns || next.schedules !== previous.schedules) applyActivity()
  })
  applyActivity()
  applyPreferences()
}

export async function showDesktopPet(): Promise<void> {
  const pet = window.helico?.desktopPet
  if (!pet) return
  const revision = displayRevision
  const display = await pet.Show()
  if (revision === displayRevision) receiveDisplay(display)
}
