import { z } from 'zod'
import type { CSSProperties } from 'react'

export const MAX_PHOTO_BYTES = 20 * 1024 * 1024
const MAX_STORED_PHOTO_LENGTH = 700_000

// Keep one normalized, bounded image with this client's other appearance settings. No remote
// URL or original file path is retained, so the photo survives moving the source file.
export const BackgroundPhoto = z.object({
  name: z.string().min(1).max(200),
  dataUrl: z.string().max(MAX_STORED_PHOTO_LENGTH).regex(/^data:image\/jpeg;base64,[A-Za-z0-9+/]+={0,2}$/)
})
export type BackgroundPhoto = z.infer<typeof BackgroundPhoto>

type PhotoSettings = {
  backdrop: 'none' | 'photo'
  backgroundPhoto: BackgroundPhoto | null
  backgroundOverlay: number
  backgroundBlur: number
  backgroundFit: 'cover' | 'contain'
}

export function photoBackgroundStyle(settings: PhotoSettings): CSSProperties {
  if (settings.backdrop !== 'photo' || !settings.backgroundPhoto) return {}
  return {
    '--background-photo': `url("${settings.backgroundPhoto.dataUrl}")`,
    '--background-overlay': `${settings.backgroundOverlay}%`,
    '--background-blur': `${settings.backgroundBlur}px`,
    '--background-size': settings.backgroundFit
  } as CSSProperties
}

export async function readBackgroundPhoto(file: File): Promise<BackgroundPhoto> {
  if (!['image/jpeg', 'image/png', 'image/webp'].includes(file.type)) throw new Error('format')
  if (!file.size || file.size > MAX_PHOTO_BYTES) throw new Error('size')
  const bitmap = await createImageBitmap(file)
  try {
    if (!bitmap.width || !bitmap.height || bitmap.width * bitmap.height > 40_000_000) throw new Error('dimensions')
    const scale = Math.min(1, 2560 / Math.max(bitmap.width, bitmap.height))
    const canvas = document.createElement('canvas')
    canvas.width = Math.max(1, Math.round(bitmap.width * scale))
    canvas.height = Math.max(1, Math.round(bitmap.height * scale))
    const context = canvas.getContext('2d')
    if (!context) throw new Error('canvas')
    // Transparent PNGs receive a neutral base instead of turning black when encoded as JPEG.
    for (let attempt = 0; attempt < 3; attempt++) {
      context.fillStyle = '#f4f4f2'
      context.fillRect(0, 0, canvas.width, canvas.height)
      context.drawImage(bitmap, 0, 0, canvas.width, canvas.height)
      for (const quality of [0.88, 0.72, 0.56, 0.4]) {
        const dataUrl = canvas.toDataURL('image/jpeg', quality)
        if (dataUrl.length <= MAX_STORED_PHOTO_LENGTH) {
          return BackgroundPhoto.parse({ name: file.name.slice(0, 200) || 'Photo', dataUrl })
        }
      }
      canvas.width = Math.max(1, Math.round(canvas.width * 0.75))
      canvas.height = Math.max(1, Math.round(canvas.height * 0.75))
    }
    throw new Error('size')
  } finally {
    bitmap.close()
  }
}
