import { useRef, useState, type ClipboardEvent, type DragEvent } from 'react'
import { IMAGE_MIME_TYPES, MAX_DISCUSSION_MATERIALS, MAX_DISCUSSION_MATERIAL_TEXT, type ChatImage, type DiscussionMedia } from '@helico/protocol'
import { isNativeFileDrag, readNativeImages, useNativeFileDrop } from '../desktop-files'
import { pathForFile, putDropped, type NativeDropFile } from '../desktop-bridge'
import { t } from '../i18n'
import { ChatImageStrip, useComposerImages } from './ChatImages'
import './discussion-attachments.css'

type Material = NonNullable<DiscussionMedia['materials']>[number]

export function useDiscussionAttachments(enabled: boolean, mediaSupported: boolean, disabled: boolean) {
  const attached = useComposerImages()
  const [files, setFiles] = useState<Material[]>([])
  const [pending, setPending] = useState(false)
  const [failed, setFailed] = useState(false)
  const transferring = useRef(false)
  const browserPicker = useRef<HTMLInputElement>(null)
  const nativePicker = mediaSupported ? window.helico?.pickLocalFiles : undefined

  const ingest = async (selected: readonly (File | NativeDropFile)[]) => {
    if (!enabled || disabled || transferring.current || selected.length === 0) return
    transferring.current = true
    setPending(true)
    setFailed(false)
    try {
      const browserImages: File[] = []
      const nativeImages: NativeDropFile[] = []
      const fileEntries: (File | NativeDropFile)[] = []
      for (const file of selected) {
        if (mediaSupported && 'type' in file && IMAGE_MIME_TYPES.some((type) => type === file.type)) browserImages.push(file)
        else if (mediaSupported && 'mime' in file && file.mime) nativeImages.push(file)
        else fileEntries.push(file)
      }
      const pictures = [...browserImages, ...await readNativeImages(nativeImages)]
      if (pictures.length > 0) attached.add(pictures)
      if (fileEntries.length === 0) return
      if (fileEntries.length + files.length > MAX_DISCUSSION_MATERIALS) {
        setFailed(true)
        return
      }
      const decoder = new TextDecoder('utf-8', { fatal: true })
      const found = await Promise.allSettled(fileEntries.map(async (file): Promise<Material> => {
        const name = file.name.slice(0, 200)
        if (mediaSupported) {
          const path = pathForFile(file)
          if (path) return { name, path }
          const transfer = putDropped(file)
          if (transfer) {
            const result = await transfer
            if ('path' in result) return { name, path: result.path }
            throw new Error(result.error)
          }
        }
        if (!('arrayBuffer' in file) || file.size > MAX_DISCUSSION_MATERIAL_TEXT * 4) throw new Error('file path is unavailable')
        const text = decoder.decode(await file.arrayBuffer())
        if (!text.trim() || text.includes('\0')) throw new Error('file is not UTF-8 text')
        return { name, text }
      }))
      const added = found.flatMap((result) => result.status === 'fulfilled' ? [result.value] : [])
      const next = [...files]
      let remaining = MAX_DISCUSSION_MATERIAL_TEXT - next.reduce((sum, file) => sum + (file.text?.length ?? 0), 0)
      for (const file of added) {
        if (file.path && next.some((existing) => existing.path === file.path)) continue
        const length = file.text?.length ?? 0
        if (length > remaining) {
          setFailed(true)
          continue
        }
        next.push(file)
        remaining -= length
      }
      if (added.length < found.length) setFailed(true)
      setFiles(next)
    } catch {
      setFailed(true)
    } finally {
      transferring.current = false
      setPending(false)
    }
  }

  const dropProps = useNativeFileDrop((drop, event) => {
    event.stopPropagation()
    void ingest(drop.files)
  }, enabled && mediaSupported && !disabled)
  const onDragOver = (event: DragEvent) => {
    if (enabled && !disabled && event.dataTransfer.types.includes('Files')) event.preventDefault()
  }
  const onDrop = (event: DragEvent) => {
    if (!enabled || disabled || !event.dataTransfer.files.length) return
    event.preventDefault()
    if (!isNativeFileDrag(event.nativeEvent)) void ingest([...event.dataTransfer.files])
  }
  const choose = () => {
    if (!nativePicker) {
      browserPicker.current?.click()
      return
    }
    void nativePicker().then((selected) => {
      if (selected?.length) void ingest(selected)
    }, () => setFailed(true))
  }
  const clear = () => {
    setFiles([])
    attached.setImages([])
    setFailed(false)
  }
  const media: DiscussionMedia | undefined = files.length || attached.images.length ? {
    ...(files.length ? { materials: files } : {}),
    ...(attached.images.length ? { images: attached.images } : {})
  } : undefined
  return {
    files, attached, media, dropProps, onDragOver, onDrop, choose, clear, failed,
    paste: (event: ClipboardEvent) => { if (enabled && mediaSupported && !disabled) attached.handlers.onPaste(event) },
    pending: pending || attached.uploading > 0,
    remove: (index: number) => setFiles((current) => current.filter((_, position) => position !== index)),
    input: <input ref={browserPicker} type="file" multiple hidden onChange={(event) => {
      const selected = [...(event.target.files ?? [])]
      event.target.value = ''
      void ingest(selected)
    }} />
  }
}

export function DiscussionAttachments({ attachments, disabled }: {
  attachments: ReturnType<typeof useDiscussionAttachments>; disabled: boolean
}) {
  const { files, attached, failed, pending } = attachments
  return <>
    {attachments.input}
    {failed && <p role="alert">{t('DiscussionMeeting.materialError')}</p>}
    <DiscussionMediaStrip files={files} images={attached.images} uploading={attached.uploading}
      removeFile={disabled || pending ? undefined : attachments.remove}
      removeImage={disabled || pending ? undefined : attached.remove} />
  </>
}

export function DiscussionMediaStrip({ files = [], images = [], uploading, removeFile, removeImage }: {
  files?: readonly { name: string; path?: string }[]; images?: readonly ChatImage[]; uploading?: number
  removeFile?: (index: number) => void; removeImage?: (id: string) => void
}) {
  return <>
    <ChatImageStrip images={images} uploading={uploading} onRemove={removeImage} />
    {files.length > 0 && <ul className="discussion-attachment-list">{files.map((file, index) => <li key={`${file.path ?? file.name}-${index}`}>
      <span title={file.path}>{file.name}</span>
      {removeFile && <button className="button ghost" type="button" onClick={() => removeFile(index)}>{t('ChatQuoteCards.remove')}</button>}
    </li>)}</ul>}
  </>
}
