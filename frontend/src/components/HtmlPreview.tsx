import { useEffect, useState } from 'react'
import { t } from '../i18n'
import { isPreviewAddress } from '../preview-address'

type Preview = { html: string; file: string; revision: number; address: string | null; ready: boolean }

export function useHtmlPreview(active: boolean, html: string, file = '', revision = 0) {
  const [page, setPage] = useState<Preview | null>(null)
  const current = page?.html === html && page.file === file && page.revision === revision ? page : null
  // Retain a loaded document across view switches, including its inputs and scroll position.
  const wanted = active || current?.ready === true
  useEffect(() => {
    if (!wanted) { setPage(null); return }
    let disposed = false
    let opened: string | undefined
    const bridge = window.helico
    async function open() {
      try {
        const url = await bridge?.htmlPreviewCreate?.(file, html)
        if (!isPreviewAddress(url)) throw new Error('HTML preview unavailable')
        if (disposed) { void bridge?.previewRemove?.(url); return }
        opened = url
        setPage({ file, html, revision, address: url, ready: false })
      } catch {
        if (!disposed) setPage({ file, html, revision, address: null, ready: false })
      }
    }
    void open()
    return () => {
      disposed = true
      if (opened) void bridge?.previewRemove?.(opened)
    }
  }, [wanted, html, file, revision])

  const visible = active && current?.ready === true
  const frame = current?.address
    ? <iframe key={current.address} className={file ? 'file-html-preview' : 'chat-preview-frame'} title={file || t('HtmlPreview.title')}
        src={current.address} sandbox="allow-scripts" referrerPolicy="no-referrer" inert={!visible} aria-hidden={!visible}
        onLoad={() => setPage(page => page === current && !page.ready ? { ...page, ready: true } : page)} />
    : active && current ? <p className="chat-preview-note muted" role="status">{t('HtmlPreview.unavailable')}</p> : null
  return { visible, frame }
}
