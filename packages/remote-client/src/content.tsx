import { createContext, memo, useContext, useEffect, useRef, useState, type ComponentProps, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { ChatImageButton, ChatMarkdownContent, CodeBlock, type CodeBlockContent } from '@helico/chat-content'
import type { RpcParams } from '@helico/protocol'
import { BottomSheet } from './bottom-sheet'
import { HtmlPreview } from './html-preview'
import { remoteError, type RemoteSession } from './session'
import type { WorkspaceLabels } from './labels'

type ImageReference = RpcParams<'conversations.chatImage'>

export function isLocalImageReference(reference: string): boolean {
  if (reference.length > 4096) return false
  let path = reference
  try { path = decodeURIComponent(path) } catch { /* A literal percent is allowed in a file name. */ }
  if (path.startsWith('//') || path.startsWith('\\\\')) return false
  const scheme = /^[a-z][a-z\d+.-]*:/i.exec(path)?.[0].toLowerCase()
  if (scheme && scheme !== 'file:' && !/^[a-z]:[\\/]/i.test(path)) return false
  return /\.(png|jpe?g|gif|webp)$/i.test(path)
}

type RenderImage = (path: string, alt?: string) => ReactNode
const MarkdownImageRenderer = createContext<RenderImage | undefined>(undefined)
const HtmlPreviewLabels = createContext<WorkspaceLabels | undefined>(undefined)

const markdownComponents: NonNullable<ComponentProps<typeof ChatMarkdownContent>['components']> = {
  img: function MarkdownImage({ alt, src }) {
    const renderImage = useContext(MarkdownImageRenderer)
    if (typeof src !== 'string') return alt
    if (/^https?:\/\//i.test(src)) return <a href={src} target="_blank" rel="noreferrer">{alt || src}</a>
    return isLocalImageReference(src) ? renderImage?.(src, alt) ?? alt : alt
  },
  a: function MarkdownLink({ href, children }) {
    const renderImage = useContext(MarkdownImageRenderer)
    if (href && /^https?:\/\//i.test(href)) return <a href={href} target="_blank" rel="noreferrer">{children}</a>
    if (href && isLocalImageReference(href) && renderImage) return renderImage(href, typeof children === 'string' ? children : undefined)
    return <span>{children}</span>
  }
}

function HtmlCodeBlock({ language, text, pre }: CodeBlockContent) {
  const labels = useContext(HtmlPreviewLabels)
  const [preview, setPreview] = useState(false)
  return <CodeBlock language={language} actions={labels && <button type="button" className="hrw-html-toggle"
    aria-expanded={preview} onClick={() => setPreview(!preview)}>{preview ? labels.viewSource : labels.preview}</button>}>
    {labels && preview ? <HtmlPreview source={text} title={labels.htmlPreview} unavailable={labels.htmlPreviewUnavailable} /> : pre}
  </CodeBlock>
}

function renderMessageCodeBlock(block: CodeBlockContent) {
  return block.language && /^html?$/i.test(block.language) ? <HtmlCodeBlock {...block} />
    : <CodeBlock language={block.language}>{block.pre}</CodeBlock>
}

export const RichText = memo(function RichText({ text, streaming, renderImage, previewLabels }: {
  text: string
  streaming?: boolean
  renderImage?: RenderImage
  previewLabels?: WorkspaceLabels
}) {
  return <MarkdownImageRenderer.Provider value={renderImage}>
    <HtmlPreviewLabels.Provider value={streaming ? undefined : previewLabels}>
      <div className="hrw-markdown"><ChatMarkdownContent text={text} highlight={!streaming} skipHtml
        urlTransform={(url) => /^(https?:\/\/)/i.test(url) || isLocalImageReference(url) ? url : ''}
        components={markdownComponents} renderCodeBlock={previewLabels ? renderMessageCodeBlock : undefined}
      /></div>
    </HtmlPreviewLabels.Provider>
  </MarkdownImageRenderer.Provider>
})

export type SaveImage = (name: string, image: Blob) => Promise<void>

type ImageSource = { id: string; reference?: never } | { id?: never; reference: ImageReference }

export function Attachment({ session, id, reference, name, online, labels, saveImage }: ImageSource & {
  session: RemoteSession
  name?: string
  online: boolean
  labels: WorkspaceLabels
  saveImage?: SaveImage
}) {
  const [requested, setRequested] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const [image, setImage] = useState<{ url: string; blob: Blob } | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [viewing, setViewing] = useState(false)
  const element = useRef<HTMLSpanElement>(null)
  const { id: conversationId, stageId, itemId, path } = reference ?? {}
  useEffect(() => {
    if (requested || !online || !element.current) return
    if (typeof IntersectionObserver === 'undefined') return
    const observer = new IntersectionObserver(([entry]) => {
      if (entry?.isIntersecting) setRequested(true)
    }, { rootMargin: '96px' })
    observer.observe(element.current)
    return () => observer.disconnect()
  }, [requested, online])
  useEffect(() => {
    setImage(null)
    setError(null)
    setViewing(false)
    if (!online || !requested) return
    const download = id ? session.downloadImage(id) : conversationId && stageId && itemId && path
      ? session.downloadChatImage({ id: conversationId, stageId, itemId, path }) : null
    if (!download) return
    let active = true
    let url: string | undefined
    void download.then((blob) => {
      if (!active) return
      url = URL.createObjectURL(blob)
      setImage({ url, blob })
    }).catch((failure) => {
      if (active) setError(remoteError(failure))
    })
    return () => {
      active = false
      if (url) URL.revokeObjectURL(url)
    }
  }, [online, session, id, conversationId, stageId, itemId, path, requested, attempt])

  const filename = path?.split(/[\\/]/).at(-1) || name || id || labels.attachment
  const save = () => {
    if (!saveImage || !image) return
    setSaving(true)
    void saveImage(filename, image.blob).catch((failure) => setError(remoteError(failure))).finally(() => setSaving(false))
  }
  const fail = () => {
    setViewing(false)
    setImage(null)
    setError(labels.imageUnavailable)
  }
  return <span className="hrw-attachment" ref={element}>
    {online && image ? <>
      <ChatImageButton className="hrw-image-thumb" aria-label={name || labels.viewImage} alt={name || labels.attachment}
        src={image.url} onClick={() => { setError(null); setViewing(true) }} onImageError={fail} />
      {viewing && createPortal(<BottomSheet label={name || labels.attachment} closeLabel={labels.close} onDismiss={() => setViewing(false)}>
        <div className="hrw-image-preview">
          <img src={image.url} alt={name || labels.attachment} onError={fail} />
          {saveImage ? <button type="button" disabled={saving} onClick={save}>{labels.saveImage}</button>
            : <a href={image.url} download={filename}>{labels.saveImage}</a>}
          {error && <p role="alert">{error}</p>}
        </div>
      </BottomSheet>, document.body)}
    </> : online ? <button type="button" aria-label={name ? `${labels.loadImage} · ${name}` : undefined}
      onClick={() => { setRequested(true); setAttempt(attempt + 1) }} disabled={requested && !error}>
      {error || !requested ? labels.loadImage : labels.loading}
    </button> : <span>{name || labels.attachment}</span>}
    {error && !viewing && online && <small role="status">{error}</small>}
  </span>
}
