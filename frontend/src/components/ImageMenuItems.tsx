import { copyImageToClipboard } from '../attachment-images'
import { useCore } from '../core-store'
import { referenceImage, saveImageAs, withImageUrl } from '../image-actions'
import { t } from '../i18n'
import { MenuItem } from './ContextMenu'
import { CopyIcon, DownloadIcon, QuoteIcon } from './icons'
import type { ViewerImage } from './ImageViewer'

export function ImageMenuItems({ image, url, conversationId, onClose, onReferenced, onError }: {
  image: ViewerImage
  url: string | null
  conversationId?: string
  onClose: () => void
  onReferenced?: () => void
  onError?: (message: string) => void
}) {
  const run = (action: () => Promise<unknown>, fallback: string) => {
    onClose()
    void action().catch((cause) => {
      const message = cause instanceof Error && cause.message ? cause.message : fallback
      if (onError) onError(message)
      else useCore.setState({ error: message })
    })
  }
  return <>
    {conversationId && <MenuItem label={t('ImageViewer.referenceImage')} icon={<QuoteIcon />} onSelect={() => run(async () => {
      if (await referenceImage(conversationId, image, url)) onReferenced?.()
    }, t('ImageViewer.referenceFailed'))} />}
    <MenuItem label={t('ChatImages.copyImage')} icon={<CopyIcon />} onSelect={() => run(() => withImageUrl(image, url, copyImageToClipboard), t('ChatImages.failedToCopyImage'))} />
    <MenuItem label={t('ImageViewer.saveAs')} icon={<DownloadIcon />} onSelect={() => run(() => withImageUrl(image, url, (src) => saveImageAs(image, src)), t('ImageViewer.saveFailed'))} />
  </>
}
