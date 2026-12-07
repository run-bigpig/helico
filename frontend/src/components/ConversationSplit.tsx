import { getLocale, t } from '../i18n'
import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { closeSplitPane, selectConversation, useCore } from '../core-store'
import type { SplitPanes } from '../conversation-split'
import { setPreference, usePreferences } from '../preferences'
import { ConversationInspector } from './ConversationInspector'
import { ConversationPaneContext, type ConversationPane } from './conversation-pane'
import { ConversationView, useConversationPanel } from './ConversationView'
import { PanelSeparator } from './PanelSeparator'
import { DEFAULT_SIDE_PANEL_RATIO, MAX_SIDE_PANEL_RATIO, MIN_SIDE_PANEL_RATIO } from './side-panel-size'

// Narrower than this a column cannot hold the chat's toolbar: below two of them, only the one in
// front shows, the other a keystroke (or a click in the list) away.
const MIN_PANE_WIDTH = 400

// Two conversations side by side. The one in front is the selected conversation: it has the full
// composer, the keys and the inspector, which sits at the far right and names its column.
export function ConversationSplit({ panes, active }: { panes: SplitPanes; active: string }) {
  const ratio = usePreferences((p) => p.splitRatio)
  const [inspectorRatio, setInspectorRatio] = useState(DEFAULT_SIDE_PANEL_RATIO)
  const inspectorOpen = useCore((s) => s.conversationInspectorOpen)
  const leftTitle = useCore((s) => s.conversations[panes[0]]?.title)
  const rightTitle = useCore((s) => s.conversations[panes[1]]?.title)
  const front = useCore((s) => s.conversations[active])
  const { hasPanel, wire } = useConversationPanel(front)
  const box = useRef<HTMLDivElement>(null)
  const [availableWidth, setAvailableWidth] = useState(0)
  useLayoutEffect(() => {
    const element = box.current
    if (!element) return
    const measure = (width: number) => {
      const separatorWidth = parseFloat(getComputedStyle(element).getPropertyValue('--side-panel-separator-size')) || 0
      setAvailableWidth(width - separatorWidth)
    }
    measure(element.getBoundingClientRect().width)
    const observer = new ResizeObserver(([entry]) => { if (entry) measure(entry.contentRect.width) })
    observer.observe(element)
    return () => observer.disconnect()
  }, [])
  const narrow = availableWidth < MIN_PANE_WIDTH * 2
  const minRatio = narrow ? MIN_SIDE_PANEL_RATIO : Math.max(MIN_SIDE_PANEL_RATIO, MIN_PANE_WIDTH / availableWidth)
  const maxRatio = Math.min(MAX_SIDE_PANEL_RATIO, 1 - minRatio)
  const shownRatio = Math.min(maxRatio, Math.max(minRatio, ratio))
  const [left, right] = panes
  const columns = useMemo(() => [left, right].map((id, index): ConversationPane & { id: string; onClose: () => void } => ({
    id,
    index: index === 0 ? 0 : 1,
    active: id === active,
    focus: () => selectConversation(id),
    onClose: () => closeSplitPane(id)
  })), [left, right, active, getLocale()])
  const frontIndex = panes.indexOf(active)
  return (
    <div className="conversation-split" data-narrow={narrow || undefined}>
      <div className="conversation-split-main">
        {narrow && <nav className="conversation-split-switch" aria-label={t('ConversationSplit.switchPane')}>
          {columns.map((column) => {
            const title = column.index === 0 ? leftTitle : rightTitle
            return <button key={column.id} type="button" className="button ghost" aria-pressed={column.active} onClick={column.focus}>
              <span className="pane-chip" data-active={column.active}>{column.index + 1}</span>
              <span title={title}>{title || t('BrowserPanel.conversation')}</span>
            </button>
          })}
        </nav>}
        <div className="conversation-split-panes" ref={box}>
          {columns.map((column) => (
            <ConversationPaneContext.Provider key={column.id} value={column}>
              {column.index === 1 && !narrow && (
                <PanelSeparator panelName={t('ConversationSplit.rightPane')} ratio={shownRatio} minRatio={minRatio} maxRatio={maxRatio} onRatioChange={(value) => setPreference('splitRatio', value)} onReset={() => setPreference('splitRatio', 0.5)} />
              )}
              <div
                className="split-pane"
                hidden={narrow && !column.active}
                style={column.index === 1 && !narrow ? { flex: `0 0 calc((100% - var(--side-panel-separator-size)) * ${shownRatio})` } : undefined}
              >
                <ConversationView id={column.id} pane={column} />
              </div>
            </ConversationPaneContext.Provider>
          ))}
        </div>
      </div>
      {front && hasPanel && inspectorOpen && (
        <ConversationInspector
          key={front.id}
          conversation={front}
          widthRatio={inspectorRatio}
          onWidthRatioChange={setInspectorRatio}
          wire={wire}
          owner={<><span className="pane-chip" data-active="true">{frontIndex + 1}</span><span className="inspector-owner-title">{front.title}</span></>}
        />
      )}
    </div>
  )
}
