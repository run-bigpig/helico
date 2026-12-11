import { IMAGE_MIME_TYPES, MAX_IMAGE_NAME_LENGTH } from '@helico/protocol'
import type { NativeImage } from './native-contract'

const maxNativeImageBytes = 4 * 1024 * 1024

function supported(mimeType: string) {
  return IMAGE_MIME_TYPES.some((type) => type === mimeType)
}

export function fileFromNative(image: NativeImage, invalid: string): File {
  if (!supported(image.mimeType) || image.data.length > Math.ceil(maxNativeImageBytes / 3) * 4) throw new Error(invalid)
  let bytes: Uint8Array<ArrayBuffer>
  try {
    bytes = Uint8Array.from(atob(image.data), (character) => character.charCodeAt(0))
  } catch {
    throw new Error(invalid)
  }
  if (!bytes.length || bytes.length > maxNativeImageBytes) throw new Error(invalid)
  return new File([bytes], image.name.slice(0, MAX_IMAGE_NAME_LENGTH), { type: image.mimeType })
}

export function base64FromImage(image: Blob, invalid: string): Promise<string> {
  if (!supported(image.type) || !image.size || image.size > maxNativeImageBytes) return Promise.reject(new Error(invalid))
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(reader.error ?? new Error(invalid))
    reader.onload = () => {
      const encoded = typeof reader.result === 'string' ? reader.result.split(',', 2)[1] : undefined
      if (encoded) resolve(encoded)
      else reject(new Error(invalid))
    }
    reader.readAsDataURL(image)
  })
}
