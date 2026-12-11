import { useMemo } from 'react'
import { defaultTreeAdapter as tree, html, parse, serializeOuter, type DefaultTreeAdapterTypes } from 'parse5'

const previewPolicy = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; base-uri 'none'; form-action 'none'"
const omittedElements = new Set([
  'script', 'base', 'meta', 'link', 'iframe', 'frame', 'frameset', 'object', 'embed', 'portal', 'fencedframe',
  'template', 'animate', 'set'
])

function removeNavigation(parent: DefaultTreeAdapterTypes.ParentNode) {
  parent.childNodes = parent.childNodes.filter((child) => {
    if (!tree.isElementNode(child)) return true
    const tag = child.tagName.toLowerCase()
    if (omittedElements.has(tag)) return false
    child.attrs = child.attrs.filter((attribute) => {
      const name = attribute.name.toLowerCase()
      if (name.startsWith('on') || name === 'ping') return false
      if (name !== 'href' || (tag !== 'a' && tag !== 'area')) return true
      const fragment = attribute.value.trim()
      if (!fragment.startsWith('#')) return false
      attribute.value = `about:srcdoc${fragment}`
      return true
    })
    removeNavigation(child)
    return true
  })
}

export function previewDocument(source: string): string {
  const document = parse(source, { scriptingEnabled: false })
  removeNavigation(document)
  // The document parser supplies both elements for HTML fragments as well.
  const root = document.childNodes.find(tree.isElementNode)!
  const head = root.childNodes.find((child): child is DefaultTreeAdapterTypes.Element => tree.isElementNode(child) && child.tagName === 'head')!
  const policy = tree.createElement('meta', html.NS.HTML, [{ name: 'http-equiv', value: 'Content-Security-Policy' }, { name: 'content', value: previewPolicy }])
  const viewport = tree.createElement('meta', html.NS.HTML, [{ name: 'name', value: 'viewport' }, { name: 'content', value: 'width=device-width, initial-scale=1' }])
  const first = head.childNodes[0]
  if (first) tree.insertBefore(head, viewport, first)
  else tree.appendChild(head, viewport)
  tree.insertBefore(head, policy, viewport)
  return '<!doctype html>' + serializeOuter(root, { scriptingEnabled: false })
}

export function HtmlPreview({ source, title, unavailable }: { source: string; title: string; unavailable: string }) {
  const document = useMemo(() => {
    try { return previewDocument(source) } catch { return null }
  }, [source])
  if (document === null) return <p className="hrw-html-preview-error" role="status">{unavailable}</p>
  // Android exposes the Wails bridge to every frame in its WebView. Keep this frame script-free.
  return <iframe className="hrw-html-preview" title={title} srcDoc={document} sandbox="" referrerPolicy="no-referrer" />
}
