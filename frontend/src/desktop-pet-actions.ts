import type { PetTravelArea, PetTravelPoint } from './desktop-pet'
import { between, type Bit, type PetLevel } from './pet-brain'
import { planFlight } from './pet-flight'
import { petGait } from './pet-gait'
import type { Spot } from './pet-path'
import type { PetPose } from './components/pet-skin'

export type DesktopPetStep = {
  pose: PetPose
  duration: number
  look?: Spot
  move?: { points: PetTravelPoint[]; facingLeft: boolean }
}

type IdleAction = 'look' | 'sit' | 'nap' | 'walk' | 'hop'

export const desktopPetActions: ReadonlyArray<Omit<Bit<never>, 'run'> & { id: IdleAction }> = [
  { id: 'look', cooldownMs: 9_000, score: () => 4 },
  { id: 'sit', cooldownMs: 12_000, score: () => 4 },
  { id: 'nap', weight: { quiet: 1.4, lively: .55 }, cooldownMs: 35_000, score: () => 3 },
  { id: 'walk', weight: { quiet: 0 }, cooldownMs: 14_000, score: () => 4 },
  { id: 'hop', weight: { quiet: 0, medium: 0 }, cooldownMs: 28_000, score: () => 1.5 },
]

export function desktopPetRest(level: PetLevel, random: () => number) {
  if (level === 'lively') return between(random, 4_000, 10_000)
  if (level === 'medium') return between(random, 8_000, 20_000)
  return between(random, 18_000, 40_000)
}

export const desktopPetLanding: DesktopPetStep = { pose: 'sit', duration: 600 }
export const desktopPetWave: DesktopPetStep = { pose: 'waving', duration: 950 }

export function desktopPetSteps(id: IdleAction, size: number, area: PetTravelArea | null, random: () => number): DesktopPetStep[] {
  switch (id) {
    case 'look': {
      const x = random() < .5 ? -.75 : .75
      return [
        { pose: 'idle', look: { x, y: .15 }, duration: 750 },
        { pose: 'idle', look: { x: -x, y: -.15 }, duration: 850 },
      ]
    }
    case 'sit':
      return [{ pose: 'sit', duration: between(random, 3_500, 6_500) }]
    case 'nap':
      return [desktopPetLanding, { pose: 'nap', duration: between(random, 7_000, 14_000) }, desktopPetLanding]
  }
  if (!area) return []
  const left = area.x - area.left, right = area.right - area.x
  const span = size * (id === 'hop' ? .6 : .5)
  const facingLeft = right < span ? left >= right : left >= span && random() < .5
  const available = facingLeft ? left : right
  const dx = Math.min(available, between(random, span, size * (id === 'hop' ? 1.05 : 1.12)))
  if (dx < Math.max(6, size * .2)) return []
  const from = { x: area.x, y: area.y }
  const to = { x: from.x + (facingLeft ? -dx : dx), y: from.y }
  if (id === 'hop') {
    // A hop stays on the same desktop perch, even when the screen edge limits the lift.
    const flight = planFlight(from, to, [], area, size * .64)
    if (flight && flight.points.some(({ at }) => at.y <= from.y - 3)) {
      const duration = Math.round(Math.max(360, flight.duration))
      const points = flight.points.map(({ at, offset }) => ({ ...at, offset }))
      return [{ pose: 'jumping', duration, move: { points, facingLeft } }, desktopPetLanding]
    }
  }
  const duration = Math.round(dx / petGait(size).speed * 1000)
  const points = [{ ...from, offset: 0 }, { ...to, offset: 1 }]
  return [{ pose: 'idle', duration, move: { points, facingLeft } }]
}
