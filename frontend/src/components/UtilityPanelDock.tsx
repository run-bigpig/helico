import { t } from '../i18n'
import { Fragment, useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { UTILITY_PANEL_NAME, visibleUtilityPanelOrder, type UtilityPanelKind, type UtilityPanelsOpen } from '../utility-panel-order'
import { BrowserSidePanel } from './BrowserSidePanel'
import { PanelSeparator } from './PanelSeparator'
import {
  DEFAULT_UTILITY_PANEL_RATIO,
  DEFAULT_STACKED_PANEL_RATIO,
  MAX_SIDE_PANEL_RATIO,
  MAX_STACKED_PANEL_RATIO,
  MIN_SIDE_PANEL_RATIO,
  MIN_STACKED_PANEL_RATIO,
  clampSidePanelRatio,
  clampStackedPanelRatio,
  stackedPanelRatioAtPointer
} from './side-panel-size'
import { TerminalPanel } from './TerminalPanel'
import { PortsPanel } from './PortsPanel'
import { FilesPanel } from './FilesPanel'
import { GitPanel } from './GitPanel'

function StackedPanelSeparator({ ratio, upperPanel, lowerPanel, onRatioChange }: {
  ratio: number
  upperPanel: UtilityPanelKind
  lowerPanel: UtilityPanelKind
  onRatioChange: (ratio: number) => void
}) {
  const separator = useRef<HTMLDivElement>(null)
  const [dragging, setDragging] = useState(false)

  useEffect(() => {
    if (!dragging) return
    document.body.classList.add('stacked-panel-resizing')
    return () => document.body.classList.remove('stacked-panel-resizing')
  }, [dragging])

  const resizeAtPointer = (event: PointerEvent<HTMLDivElement>) => {
    const element = separator.current
    const container = element?.parentElement
    if (!element || !container) return
    const bounds = container.getBoundingClientRect()
    onRatioChange(stackedPanelRatioAtPointer(event.clientY, bounds.top, bounds.height, element.offsetHeight))
  }
  const stopDragging = (event: PointerEvent<HTMLDivElement>) => {
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId)
    }
    setDragging(false)
  }
  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    const direction = event.key === 'ArrowUp' ? -1 : event.key === 'ArrowDown' ? 1 : 0
    if (direction === 0) return
    event.preventDefault()
    onRatioChange(clampStackedPanelRatio(ratio + direction * 0.02))
  }

  return (
    <div
      ref={separator}
      className="stacked-panel-separator"
      data-dragging={dragging || undefined}
      role="separator"
      aria-label={t('UtilityPanelDock.resizeAnd', { value1: UTILITY_PANEL_NAME[upperPanel], value2: UTILITY_PANEL_NAME[lowerPanel] })}
      aria-orientation="horizontal"
      aria-valuemin={MIN_STACKED_PANEL_RATIO * 100}
      aria-valuemax={MAX_STACKED_PANEL_RATIO * 100}
      aria-valuenow={Math.round(ratio * 100)}
      aria-valuetext={t('UtilityPanelDock.uses', { value1: UTILITY_PANEL_NAME[upperPanel], value2: Math.round(ratio * 100) })}
      tabIndex={0}
      onKeyDown={handleKeyDown}
      onPointerDown={(event) => {
        if (event.button !== 0) return
        event.preventDefault()
        event.currentTarget.setPointerCapture(event.pointerId)
        setDragging(true)
        resizeAtPointer(event)
      }}
      onPointerMove={(event) => dragging && resizeAtPointer(event)}
      onPointerUp={stopDragging}
      onPointerCancel={stopDragging}
      onLostPointerCapture={() => setDragging(false)}
    />
  )
}

// Tools share one right-hand dock, two at most, the one opened first above.
// A maximized one shows alone.
export function UtilityPanelDock({ open, maximized, order }: {
  open: UtilityPanelsOpen
  maximized?: UtilityPanelKind
  order: readonly UtilityPanelKind[]
}) {
  const dock = useRef<HTMLElement>(null)
  const [widthRatio, setWidthRatio] = useState(DEFAULT_UTILITY_PANEL_RATIO)
  const [maxWidthRatio, setMaxWidthRatio] = useState(MAX_SIDE_PANEL_RATIO)
  const [upperRatio, setUpperRatio] = useState(DEFAULT_STACKED_PANEL_RATIO)
  const shownWidthRatio = Math.min(widthRatio, maxWidthRatio)
  const visibleOrder = visibleUtilityPanelOrder(order, open).filter((panel) => !maximized || panel === maximized)
  const [upperPanel = 'browser', lowerPanel = 'terminal'] = visibleOrder
  const stacked = visibleOrder.length > 1
  const rows = stacked
    ? `${upperRatio}fr var(--stacked-panel-separator-size) ${1 - upperRatio}fr`
    : 'minmax(0, 1fr)'

  useLayoutEffect(() => {
    const panel = dock.current
    const workspace = panel?.parentElement
    const separator = panel?.previousElementSibling
    if (maximized || !panel || !workspace || !(separator instanceof HTMLElement)) return

    let leftPane: HTMLElement | null = null
    const measure = () => {
      const nextLeftPane = workspace.querySelector<HTMLElement>(':scope > .sidebar, :scope > .settings > .settings-nav')
      if (nextLeftPane !== leftPane) {
        if (leftPane) resize.unobserve(leftPane)
        leftPane = nextLeftPane
        if (leftPane) resize.observe(leftPane)
      }

      const workspaceStyle = getComputedStyle(workspace)
      const panelStyle = getComputedStyle(panel)
      const available = workspace.clientWidth - parseFloat(workspaceStyle.paddingLeft) - parseFloat(workspaceStyle.paddingRight) - separator.offsetWidth
      if (available <= 0) return
      // Leave space for the primary page beside the navigation, even when the tools are widened.
      const pageWidth = Math.min(240, available * MIN_SIDE_PANEL_RATIO)
      const reserved = (leftPane?.offsetWidth ?? 0) + pageWidth + parseFloat(panelStyle.marginLeft) + parseFloat(panelStyle.marginRight)
      setMaxWidthRatio(clampSidePanelRatio((available - reserved) / available))
    }
    const resize = new ResizeObserver(measure)
    resize.observe(workspace)
    resize.observe(separator)
    const changes = new MutationObserver(measure)
    changes.observe(workspace, { childList: true })
    measure()
    return () => { resize.disconnect(); changes.disconnect() }
  }, [maximized])

  return (
    <>
      {!maximized && (
        <PanelSeparator
          panelName={stacked ? t('UtilityPanelDock.andToolbar', { value1: UTILITY_PANEL_NAME[upperPanel], value2: UTILITY_PANEL_NAME[lowerPanel] }) : t('UtilityPanelDock.panel', { value1: UTILITY_PANEL_NAME[upperPanel] })}
          ratio={shownWidthRatio}
          maxRatio={maxWidthRatio}
          onRatioChange={setWidthRatio}
        />
      )}
      <section
        ref={dock}
        className="utility-panel-dock"
        aria-label={t('UtilityPanelDock.toolbar')}
        data-maximized={maximized || undefined}
        data-stacked={stacked || undefined}
        style={{
          flexBasis: maximized ? undefined : `calc((100% - var(--side-panel-separator-size)) * ${shownWidthRatio})`,
          gridTemplateRows: rows
        }}
      >
        {visibleOrder.map((panel, index) => (
          <Fragment key={panel}>
            {index > 0 && (
              <StackedPanelSeparator
                ratio={upperRatio}
                upperPanel={upperPanel}
                lowerPanel={lowerPanel}
                onRatioChange={setUpperRatio}
              />
            )}
            {panel === 'browser' ? <BrowserSidePanel /> : panel === 'terminal' ? <TerminalPanel /> : panel === 'files' ? <FilesPanel /> : panel === 'git' ? <GitPanel /> : <PortsPanel />}
          </Fragment>
        ))}
      </section>
    </>
  )
}
