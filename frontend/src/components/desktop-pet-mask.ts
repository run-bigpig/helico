import type { PetHitRun } from '../desktop-pet'
import { PET_FRAME_SIZE, petWalkLayout } from '../pet-art-layout'
import type { PetResource } from '../pet-resource-cache'
import { PET_POSE_FRAME, wingbeatAtlases } from './PetSprite'
import type { PetPose } from './pet-skin'

const MASK_SIZE = 64
const cache = new WeakMap<PetResource, Map<string, Promise<PetHitRun[]>>>()

function decode(url: string): Promise<HTMLImageElement> {
  const image = new Image()
  image.src = url
  return image.decode().then(() => image)
}

async function buildMask(resource: PetResource, pose: PetPose, walking: boolean, flipped: boolean, airborne: boolean): Promise<PetHitRun[]> {
  const canvas = document.createElement('canvas')
  canvas.width = canvas.height = MASK_SIZE
  const context = canvas.getContext('2d', { willReadFrequently: true })
  if (!context) return []
  const atlas = await decode(resource.atlas)
  const { id, rig: { layout } } = resource.manifest
  const flapping = airborne && pose === 'jumping' && wingbeatAtlases.has(id)
  const scale = MASK_SIZE / PET_FRAME_SIZE
  context.scale(flipped ? -scale : scale, scale)
  if (flipped) context.translate(-PET_FRAME_SIZE, 0)
  const draw = (art: HTMLImageElement, frame: number, x = 0, y = 0, scaleY = 1) => {
    context.drawImage(art, frame % 4 * PET_FRAME_SIZE, Math.floor(frame / 4) * PET_FRAME_SIZE, PET_FRAME_SIZE, PET_FRAME_SIZE,
      x, y, PET_FRAME_SIZE, PET_FRAME_SIZE * scaleY)
  }
  if (walking) {
    const walk = await decode(resource.walk)
    if (!layout.walkFullFrame) {
      context.save()
      context.beginPath()
      context.rect(0, 0, PET_FRAME_SIZE, layout.idleNeck.y)
      context.clip()
      draw(atlas, PET_POSE_FRAME[pose])
      context.restore()
    }
    for (let frame = 0; frame < 12; frame++) {
      if (layout.walkFullFrame) draw(walk, frame)
      else {
        const { x, y, scaleY } = petWalkLayout(layout, frame)
        draw(walk, frame, x, y, scaleY)
      }
    }
  } else if (flapping) {
    for (let frame = 12; frame < 16; frame++) draw(atlas, frame)
  } else {
    const seated = (id === 'helico-butterfly' || id === 'helico-jade') && (pose === 'sit' || pose === 'nap')
    draw(atlas, PET_POSE_FRAME[pose], 0, seated ? -4 : 0)
  }

  // Include antialiasing and the small movement of a wave. Moving poses share a region
  // across their frames so the WebView's animation does not trigger native region updates.
  const alpha = context.getImageData(0, 0, MASK_SIZE, MASK_SIZE).data
  const padding = pose === 'waving' ? 3 : 1
  const hit = new Uint8Array(MASK_SIZE * MASK_SIZE)
  for (let y = 0; y < MASK_SIZE; y++) for (let x = 0; x < MASK_SIZE; x++) {
    if (alpha[(y * MASK_SIZE + x) * 4 + 3]! < 8) continue
    for (let row = Math.max(0, y - padding); row <= Math.min(MASK_SIZE - 1, y + padding); row++) {
      hit.fill(1, row * MASK_SIZE + Math.max(0, x - padding), row * MASK_SIZE + Math.min(MASK_SIZE, x + padding + 1))
    }
  }
  const runs: PetHitRun[] = []
  for (let y = 0; y < MASK_SIZE; y++) {
    let from = -1
    for (let x = 0; x <= MASK_SIZE; x++) {
      if (x < MASK_SIZE && hit[y * MASK_SIZE + x]) {
        if (from < 0) from = x
      } else if (from >= 0) {
        runs.push({ y, from, to: x })
        from = -1
      }
    }
  }
  return runs
}

export function desktopPetMask(resource: PetResource, pose: PetPose, walking: boolean, flipped: boolean, airborne: boolean): Promise<PetHitRun[]> {
  let masks = cache.get(resource)
  if (!masks) {
    masks = new Map()
    cache.set(resource, masks)
  }
  const key = [pose, walking, flipped, airborne].join('/')
  let mask = masks.get(key)
  if (!mask) {
    mask = buildMask(resource, pose, walking, flipped, airborne)
    masks.set(key, mask)
    void mask.catch(() => masks.delete(key))
  }
  return mask
}
