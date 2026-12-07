import { t } from './i18n'
import { useEffect, useState, type ClipboardEvent, type Dispatch, type SetStateAction } from 'react'
import { markdownLanguage } from '@codemirror/lang-markdown'
import { ATTACHMENT_CHUNK_BYTES, IMAGE_MIME_TYPES, MAX_ATTACHMENT_BYTES, MAX_IMAGE_NAME_LENGTH, type SourceSnapshot, type TaskImage } from '@helico/protocol'
import { base64ToBytes, bytesToBase64 } from './base64'
import { perform, useCore } from './core-store'
import { ImageCache } from './image-cache'

// Images come from core in chunks and are shown through object URLs; nothing loads from the web.
async function loadImage(id: string): Promise<string | null> {
  const { rpc } = useCore.getState()
  if (!rpc) {
    return null
  }
  const info = await rpc.call('attachments.stat', { id })
  const parts: Uint8Array<ArrayBuffer>[] = []
  for (let offset = 0; offset < info.size; offset += ATTACHMENT_CHUNK_BYTES) {
    const length = Math.min(ATTACHMENT_CHUNK_BYTES, info.size - offset)
    parts.push(base64ToBytes((await rpc.call('attachments.read', { id, offset, length })).data))
  }
  return URL.createObjectURL(new Blob(parts, { type: info.mime }))
}

const cache = new ImageCache(loadImage, (url) => URL.revokeObjectURL(url))

export function acquireImageUrl(id: string) {
  return cache.acquire(id)
}

export function sourceGalleryImages(snapshot: SourceSnapshot) {
  const markdown = snapshot.inlineMarkdown
  if (!markdown || snapshot.images.length === 0) return snapshot.images
  const inlineImages = new Set<string>()
  markdownLanguage.parser.parse(markdown).iterate({ enter: (node) => {
    if (node.name !== 'Image') return
    const url = node.node.getChild('URL')
    if (url) inlineImages.add(markdown.slice(url.from, url.to))
  } })
  return snapshot.images.filter(({ id }) => !inlineImages.has('helico-attachment:' + id))
}

export function useImageResource(id: string): { url: string | null; failed: boolean } {
  const [loaded, setLoaded] = useState<{ id: string; url: string | null } | null>(null)
  useEffect(() => {
    // No id: the image comes from elsewhere (a file a reply names), not from core.
    if (!id) {
      setLoaded(null)
      return
    }
    const handle = cache.acquire(id)
    let live = true
    void handle.url.then((loaded) => {
      if (live) {
        setLoaded({ id, url: loaded })
      }
    })
    return () => {
      live = false
      handle.release()
    }
  }, [id])
  return { url: loaded?.id === id ? loaded.url : null, failed: Boolean(id && loaded?.id === id && loaded.url === null) }
}

export function useImageUrl(id: string): string | null {
  return useImageResource(id).url
}

export async function imageAsPng(source: Blob): Promise<Blob> {
  if (source.type === 'image/png') return source
  const bitmap = await createImageBitmap(source)
  try {
    const canvas = new OffscreenCanvas(bitmap.width, bitmap.height)
    const context = canvas.getContext('2d')
    if (!context) throw new Error('cannot create an image canvas')
    context.drawImage(bitmap, 0, 0)
    return await canvas.convertToBlob({ type: 'image/png' })
  } finally {
    bitmap.close()
  }
}

// For a browser clipboard, start the write during the click and let ClipboardItem wait for
// loading and conversion of JPEG, GIF or WebP images.
export function copyImageToClipboard(url: string): Promise<void> {
  const png = fetch(url).then((response) => response.blob()).then(imageAsPng)
  const write = window.helico?.writeClipboardImage
  if (write) return png.then(async (blob) => {
    if (!await write(bytesToBase64(new Uint8Array(await blob.arrayBuffer())))) {
      await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })])
    }
  })
  return navigator.clipboard.write([new ClipboardItem({ 'image/png': png })])
}

// Only image files count; text or HTML on the clipboard alongside them is left alone.
export function imageFilesOf(data: DataTransfer | null): File[] {
  return [...(data?.files ?? [])].filter((file) => IMAGE_MIME_TYPES.some((type) => type === file.type))
}

export function pasteImageFiles(event: ClipboardEvent, add: (files: File[]) => void, setUploading: Dispatch<SetStateAction<number>>) {
  if (event.defaultPrevented) return
  const files = imageFilesOf(event.clipboardData)
  if (files.length > 0) {
    event.preventDefault()
    add(files)
    return
  }
  // Some WebKitGTK builds omit PNG from the data in a trusted system paste.
  const read = window.helico?.readClipboardImage
  if (!read || !event.isTrusted || event.clipboardData.types.length > 0) return
  setUploading((count) => count + 1)
  void read().then((png) => {
    if (png) add([new File([base64ToBytes(png)], 'image.png', { type: 'image/png' })])
  }).catch(() => {
    useCore.setState({ error: t('desktopFiles.couldNotRead', { name: 'image.png' }) })
  }).finally(() => setUploading((count) => count - 1))
}

// A pasted screenshot is called "image.png"; the image's number says more than that.
function nameOf(file: File): string {
  const base = file.name.replace(/\.[^.]+$/, '')
  return base === 'image' ? '' : base.slice(0, MAX_IMAGE_NAME_LENGTH)
}

export async function uploadImageFiles(files: readonly File[]): Promise<TaskImage[]> {
  const uploaded: TaskImage[] = []
  for (const file of files) {
    if (file.size > MAX_ATTACHMENT_BYTES) {
      useCore.setState({ error: t('attachmentImages.exceeds10mbAndWasNotAdded', { value1: file.name }) })
      continue
    }
    const bytes = new Uint8Array(await file.arrayBuffer())
    const info = await perform(async (rpc) => {
      const { uploadId } = await rpc.call('attachments.begin', { size: bytes.byteLength })
      for (let offset = 0; offset < bytes.byteLength; offset += ATTACHMENT_CHUNK_BYTES) {
        const data = bytesToBase64(bytes.subarray(offset, offset + ATTACHMENT_CHUNK_BYTES))
        await rpc.call('attachments.append', { uploadId, offset, data })
      }
      return rpc.call('attachments.commit', { uploadId })
    })
    if (info) {
      uploaded.push({ id: info.id, name: nameOf(file), width: info.width, height: info.height })
    }
  }
  return uploaded
}
