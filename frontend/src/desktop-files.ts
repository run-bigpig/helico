import { useId, useLayoutEffect, useRef } from 'react'
import { base64ToBytes } from './base64'
import { useCore } from './core-store'
import { localPathForFile, type NativeDropFile, type NativeFileDrop } from './desktop-bridge'
import { t } from './i18n'
import { registerNativeImage } from './native-file-paths'

export function isNativeFileDrag(event: DragEvent): boolean {
  return event.isTrusted && canPickLocalFiles() && (event.dataTransfer?.types.includes('Files') ?? false)
}

export function canPickLocalFiles(): boolean {
  return window.helico?.pickLocalFiles !== undefined
}

export function useNativeFileDrop(callback: (drop: NativeFileDrop, event: Event) => void, enabled = true) {
  const id = useId()
  const current = useRef(callback)
  useLayoutEffect(() => { current.current = callback })
  const active = enabled && canPickLocalFiles()
  useLayoutEffect(() => {
    if (!active) return
    const node = document.getElementById(id)
    if (!node) return
    const receive = (event: Event) => current.current((event as CustomEvent<NativeFileDrop>).detail, event)
    node.addEventListener('helico:file-drop', receive)
    return () => node.removeEventListener('helico:file-drop', receive)
  }, [id, active])
  return active ? { id, 'data-file-drop-target': '' } : {}
}

export async function readNativeImages(entries: readonly NativeDropFile[]): Promise<File[]> {
  const read = window.helico?.readLocalDropImage
  if (!read) return []
  const images: File[] = []
  for (const entry of entries) {
    const path = localPathForFile(entry)
    if (!path || !entry.mime) continue
    try {
      const parts: Uint8Array<ArrayBuffer>[] = []
      for (let offset = 0; offset < entry.size;) {
        const bytes = base64ToBytes(await read(path, offset))
        if (bytes.length === 0 || offset + bytes.length > entry.size) throw new Error('image changed during read')
        parts.push(bytes)
        offset += bytes.length
      }
      const image = new File(parts, entry.name, { type: entry.mime })
      registerNativeImage(image, entry)
      images.push(image)
    } catch {
      useCore.setState({ error: t('desktopFiles.couldNotRead', { name: entry.name }) })
    }
  }
  return images
}

export function useNativeImageDrop(add: (images: File[]) => void, enabled = true) {
  return useNativeFileDrop((drop, event) => {
    if (!drop.files.some((file) => file.mime)) return
    event.stopPropagation()
    const images = drop.files.filter((file) => file.mime)
    void readNativeImages(images).then((files) => { if (files.length > 0) add(files) })
  }, enabled)
}
