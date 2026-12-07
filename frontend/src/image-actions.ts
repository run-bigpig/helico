import { AttachmentId, IMAGE_MIME_TYPES, MAX_CHAT_IMAGES } from '@helico/protocol'
import { acquireImageUrl, imageAsPng, uploadImageFiles } from './attachment-images'
import { bytesToBase64 } from './base64'
import { insertIntoComposer } from './composer-insertions'
import { composerDraft } from './composer-drafts'
import { useCore } from './core-store'
import { focusChatInput } from './helper-conversations'
import { t } from './i18n'
import { fitChatImage } from './image-fit'
import type { ViewerImage } from './components/ImageViewer'

// Use the response's format, not the displayed scale, rotation or a guessed PNG extension.
export function imageFilename(image: ViewerImage, mime: string): string {
  const extension = ({ 'image/png': 'png', 'image/jpeg': 'jpg', 'image/webp': 'webp', 'image/gif': 'gif', 'image/svg+xml': 'svg', 'image/avif': 'avif', 'image/bmp': 'bmp', 'image/x-icon': 'ico' } as Record<string, string>)[mime.split(';')[0] ?? '']
    ?? image.id.match(/\.([a-z0-9]+)$/i)?.[1] ?? 'png'
  const base = (image.name || image.path || 'image').split(/[\\/]/).at(-1)?.replace(/[<>:"|?*\x00-\x1f]/g, '_').replace(/[. ]+$/, '') || 'image'
  return /\.(png|jpe?g|webp|gif|svg|avif|bmp|ico)$/i.test(base) ? base.replace(/\.[^.]+$/, `.${extension}`) : `${base}.${extension}`
}

export async function saveImageAs(image: ViewerImage, url: string): Promise<void> {
  const response = await fetch(url)
  if (!response.ok) throw new Error(t('ImageViewer.saveFailed'))
  const blob = await response.blob()
  if (blob.size > 64 * 1024 * 1024) throw new Error(t('ImageViewer.saveFailed'))
  const filename = imageFilename(image, blob.type)
  if (window.helico?.saveImage) {
    await window.helico.saveImage(filename, bytesToBase64(new Uint8Array(await blob.arrayBuffer())))
    return
  }
  const address = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = address
  link.download = filename
  document.body.append(link)
  link.click()
  link.remove()
  setTimeout(() => URL.revokeObjectURL(address), 30_000)
}

// Reuse stored attachments; a local preview is uploaded once through the existing image API.
export async function referenceImage(conversationId: string, image: ViewerImage, url: string | null): Promise<boolean> {
  const draft = composerDraft(conversationId)
  if (draft.images.length >= MAX_CHAT_IMAGES && !draft.images.some((each) => each.id === image.id)) {
    useCore.setState({ error: t('ChatImages.upToImagesPerMessage', { MAX_CHAT_IMAGES }) })
    return false
  }
  let attached = image
  if (!AttachmentId.safeParse(image.id).success) {
    if (!url) throw new Error(t('ImageViewer.cannotOpenImageFileDoesNotExistOr'))
    const response = await fetch(url).catch(() => null)
    if (!response?.ok) throw new Error(t('ImageViewer.cannotOpenImageFileDoesNotExistOr'))
    const blob = await response.blob()
    const compatible = IMAGE_MIME_TYPES.some((mime) => mime === blob.type) ? blob : await imageAsPng(blob)
    const file = await fitChatImage(new File([compatible], imageFilename(image, compatible.type), { type: compatible.type }))
    const [uploaded] = await uploadImageFiles([file])
    if (!uploaded) return false
    attached = uploaded
  }
  if (attached.width <= 0 || attached.height <= 0) {
    const info = await useCore.getState().rpc?.call('attachments.stat', { id: attached.id })
    if (!info) throw new Error(t('ImageViewer.referenceFailed'))
    attached = { ...attached, width: info.width, height: info.height }
  }
  insertIntoComposer(conversationId, { text: '', images: [{ id: attached.id, width: attached.width, height: attached.height }] })
  focusChatInput(conversationId)
  return true
}

export async function withImageUrl(image: ViewerImage, current: string | null, action: (url: string) => Promise<unknown>): Promise<void> {
  if (current) { await action(current); return }
  const handle = acquireImageUrl(image.id)
  try {
    const url = await handle.url
    if (!url) throw new Error(t('ImageViewer.cannotOpenImageFileDoesNotExistOr'))
    await action(url)
  } finally { handle.release() }
}
