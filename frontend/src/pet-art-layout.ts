import type { Spot } from './pet-path'

export const PET_FRAME_SIZE = 256

export function petWalkLayout(layout: { idleNeck: Spot; walkNecks: readonly Spot[]; idleFloor: number; walkFloor: number }, frame = 0) {
  const { idleNeck, walkNecks, idleFloor, walkFloor } = layout
  const walkNeck = walkNecks[frame] ?? walkNecks[0] ?? idleNeck
  const scaleY = (idleFloor - idleNeck.y) / (walkFloor - walkNeck.y)
  return { x: idleNeck.x - walkNeck.x, y: idleFloor - walkFloor * scaleY, scaleY }
}
