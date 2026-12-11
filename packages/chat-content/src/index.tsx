import { useMemo, type ComponentProps, type ReactNode } from 'react'
import Markdown, { type ExtraProps, type Options } from 'react-markdown'
import rehypeHighlight from 'rehype-highlight'
import { remarkPlugins } from './markdown-syntax'

type HastElement = NonNullable<ExtraProps['node']>
type HastChild = HastElement['children'][number]

export type CodeBlockContent = { language: string | null; text: string; pre: ReactNode }

const highlighting = [rehypeHighlight]

export function ChatImageButton({ src, alt = '', onImageError, children, ...button }: ComponentProps<'button'> & {
  src?: string
  alt?: string
  onImageError?: ComponentProps<'img'>['onError']
}) {
  return <button type="button" {...button}>
    {src && <img src={src} alt={alt} draggable={false} onError={onImageError} />}
    {children}
  </button>
}

function textOf(node: HastElement | HastChild): string {
  if (node.type === 'text') return node.value
  return 'children' in node ? node.children.map(textOf).join('') : ''
}

export function CodeBlock({ language, children, actions }: { language: string | null; children: ReactNode; actions?: ReactNode }) {
  return <div className="chat-code">
    <div className="chat-code-header">
      <span className="chat-code-language">{language ?? ''}</span>
      <span className="chat-code-actions">{actions}</span>
    </div>
    {children}
  </div>
}

export function ChatMarkdownContent({ text, highlight = true, plugins = remarkPlugins, components, urlTransform, skipHtml,
  renderCodeBlock }: {
  text: string
  highlight?: boolean
  plugins?: Options['remarkPlugins']
  components?: Omit<NonNullable<Options['components']>, 'pre'>
  urlTransform?: Options['urlTransform']
  skipHtml?: boolean
  renderCodeBlock?: (block: CodeBlockContent) => ReactNode
}) {
  // Preserve a code block's selected view and running frame when the conversation updates.
  const markdownComponents = useMemo<NonNullable<Options['components']>>(() => ({
    ...components,
    pre: ({ node, ...props }) => {
      const code = node?.children.find((child): child is HastElement => child.type === 'element' && child.tagName === 'code')
      const classes = code?.properties.className
      const fence = Array.isArray(classes) ? classes.map(String).find((value) => value.startsWith('language-')) : undefined
      const language = fence?.slice('language-'.length) ?? null
      const pre = <pre className="code__pre" {...props} />
      return renderCodeBlock ? renderCodeBlock({ language, pre, text: code ? textOf(code) : '' })
        : <CodeBlock language={language}>{pre}</CodeBlock>
    }
  }), [components, renderCodeBlock])
  return <Markdown remarkPlugins={plugins} rehypePlugins={highlight ? highlighting : undefined}
    urlTransform={urlTransform} skipHtml={skipHtml} components={markdownComponents}>{text}</Markdown>
}
