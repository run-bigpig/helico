import { markdownLanguage } from '@codemirror/lang-markdown'
import { isPreviewImage, isPreviewTool, previewRequest, toolImagePath, type ChatItem } from '@helico/protocol'
import { fileCandidates, isAbsolutePath, isImagePath, linkTarget } from './file-links'
import { withStoredImages } from './preview-images'
import type { ViewerImage } from './components/ImageViewer'

// Settled replies keep their parsed links while streaming updates replace other items.
const replyPaths = new WeakMap<ChatItem, readonly string[]>()

// Collect from history rather than mounted thumbnails: collapsed turns remain navigable.
export function conversationImages(items: readonly ChatItem[], roots: readonly string[]): ViewerImage[] {
  const images: ViewerImage[] = []
  const add = (image: ViewerImage) => {
    const existing = images.find((known) => known.id === image.id)
    if (!existing) images.push(image)
    else if (image.path && !existing.path) existing.path = image.path
  }
  const addPath = (path: string) => {
    const [absolute] = fileCandidates(path, roots)
    if (absolute && isAbsolutePath(absolute) && isImagePath(absolute) && !images.some((image) => image.path === absolute)) {
      add({ id: absolute, path: absolute, name: absolute.split(/[\\/]/).at(-1) ?? absolute, width: 0, height: 0 })
    }
  }
  for (const item of items) {
    if (item.kind === 'user') {
      for (const image of item.images) add({ ...image, name: '' })
    } else if (item.kind === 'tool') {
      if (item.status === 'failed' || item.status === 'denied') continue
      const path = toolImagePath(item)
      if (isPreviewTool(item.name)) {
        for (const file of withStoredImages(previewRequest(item.input, item.title).files, item.images)) {
          if (!isPreviewImage(file.path)) continue
          if (file.stored) add({ ...file.stored, name: file.title ?? '', path: file.path })
          else if (item.status === 'done') addPath(file.path)
        }
      } else {
        for (const image of item.images ?? []) add({ ...image, name: '', ...(path && item.images?.length === 1 ? { path } : {}) })
        if (path && !item.images?.length && item.status === 'done') addPath(path)
      }
    } else if (item.kind === 'assistant' && !item.streaming) {
      let paths = replyPaths.get(item)
      if (!paths) {
        const found: string[] = []
        markdownLanguage.parser.parse(item.text).iterate({ enter: (node) => {
          if (node.name !== 'URL') return
          const target = linkTarget(item.text.slice(node.from, node.to))
          if (target?.kind === 'file' && isImagePath(target.path)) found.push(target.path)
        } })
        paths = found
        replyPaths.set(item, paths)
      }
      for (const path of paths) addPath(path)
    }
  }
  return images
}
