import { t } from '../i18n'
import type { ChatModel } from '@helico/protocol'
import { Fragment, useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { ContextMenu, type MenuPoint } from './ContextMenu'
import { BoltIcon, CheckIcon, ChevronDownIcon, SearchIcon, SlidersIcon } from './icons'
import { ReasoningEffortSlider } from './ReasoningEffortSlider'
import './model-picker.css'

// `icon`: a mark before the label, in the menu and on the button, as an agent's.
export type PickerOption = { value: string; label: string; description?: string | null; suffix?: string; disabled?: boolean; icon?: ReactNode }
export type PickerSize = 'large' | 'field'

// What a model takes and what it costs, where its agent tells: "1M · 0.12x".
export function modelMeta(model: Pick<ChatModel, 'contextWindow' | 'costRate'>): string | undefined {
  const window = model.contextWindow ? model.contextWindow >= 1_000_000 ? `${Math.round(model.contextWindow / 1_000_000)}M` : `${Math.round(model.contextWindow / 1000)}K` : null
  const parts = [window, model.costRate].filter(Boolean)
  return parts.length ? parts.join(' · ') : undefined
}

// A choice in the composer's toolbar: its value as a small button as wide as its words, and a menu
// above it. A native select is as wide as its longest option, which left most values far from their
// arrow.
function PickerShell({ label, spoken, tone, disabled, title, align, placement = 'above', size, menuMinWidth = 0, appearance, iconOnly = false, value, onClose, children }: {
  label: string
  // The button's name for a screen reader, which cannot see the value's colour or suffix.
  spoken: string
  tone?: string
  disabled: boolean
  title?: string
  align: 'start' | 'end'
  // Above in the composer, where below is the rest of it; below for one at the top of a panel.
  placement?: 'above' | 'below'
  // Large: as tall as a button, for a row of buttons rather than the composer's toolbar. Field: as
  // large, and as wide as its form, for a labelled field in a dialog or editor.
  size?: PickerSize
  menuMinWidth?: number
  appearance?: 'model' | 'effort'
  // A toolbar button showing only the value's icon, named by its tooltip.
  iconOnly?: boolean
  value: ReactNode
  onClose?: () => void
  children: (close: (restoreFocus?: boolean) => void) => ReactNode
}) {
  const button = useRef<HTMLButtonElement>(null)
  const [at, setAt] = useState<MenuPoint | null>(null)
  const close = useCallback((restoreFocus = false) => {
    if (restoreFocus === true) button.current?.focus({ preventScroll: true })
    setAt(null)
    onClose?.()
  }, [onClose])
  const open = () => {
    const box = button.current?.getBoundingClientRect()
    if (box) setAt({ x: align === 'end' ? box.right : box.left, y: placement === 'above' ? box.top : box.bottom + 4 })
  }
  return (
    <>
      <button
        ref={button}
        type="button"
        className={iconOnly ? 'tool-button' : 'chat-picker'}
        data-tone={tone}
        data-size={size}
        data-appearance={appearance}
        data-tooltip={iconOnly && !at ? spoken : undefined}
        aria-haspopup="menu"
        aria-expanded={at !== null}
        aria-label={spoken}
        title={title}
        disabled={disabled}
        onClick={() => (at ? close() : open())}
      >
        {iconOnly ? value : <><span className="chat-picker-value">{value}</span><ChevronDownIcon /></>}
      </button>
      {at && (
        <ContextMenu at={at} align={align} above={placement === 'above'} trigger={button.current} className={appearance ? `${appearance}-picker-menu` : undefined} width={size === 'field' && button.current ? Math.min(Math.max(menuMinWidth, button.current.getBoundingClientRect().width), document.documentElement.clientWidth - 16) : undefined} label={label} onClose={close}>
          {children(close)}
        </ContextMenu>
      )}
    </>
  )
}

export function PickerItem({ option, checked, onSelect, showDescription = true }: { option: PickerOption; checked: boolean; onSelect: () => void; showDescription?: boolean }) {
  return (
    <button
      type="button"
      role="menuitemradio"
      aria-checked={checked}
      className="menu-item chat-picker-item"
      disabled={option.disabled}
      onClick={onSelect}
    >
      {option.icon && <span className="chat-picker-icon" aria-hidden="true">{option.icon}</span>}
      <span className="chat-picker-item-text">
        <span className="chat-picker-item-line">
          <span className="chat-picker-item-label" title={option.label}>{option.label}</span>
          {option.suffix && <span className="chat-picker-item-suffix">{option.suffix}</span>}
        </span>
        {showDescription && option.description && <span className="chat-picker-item-description" title={option.description}>{option.description}</span>}
      </span>
      {checked && <span className="menu-check"><CheckIcon /></span>}
    </button>
  )
}

// One setting: its options listed with what each means, the current one checked.
export function ChatPicker({ label, value, placeholder, options, onChange, disabled = false, title, tone, align = 'start', placement, size, menuMinWidth, appearance, iconOnly = false, search, showDescriptions = true, footer }: {
  label: string
  value: string | null
  placeholder: string
  options: readonly PickerOption[]
  onChange: (value: string) => void
  disabled?: boolean
  title?: string
  // Colours the value, as the permission mode does for plan and bypass.
  tone?: string
  align?: 'start' | 'end'
  placement?: 'above' | 'below'
  size?: PickerSize
  menuMinWidth?: number
  appearance?: 'model'
  // Only the picked option's icon on the button; every option then needs one.
  iconOnly?: boolean
  search?: { label: string; empty: string }
  showDescriptions?: boolean
  // What else the menu offers below the choices, as a folder picker beside recent projects.
  footer?: (close: () => void) => ReactNode
}) {
  const picked = options.find((option) => option.value === value)
  const current = picked?.label ?? placeholder
  const shown = iconOnly ? picked?.icon : picked?.icon ? <><span className="chat-picker-icon" aria-hidden="true">{picked.icon}</span>{current}</> : current
  return (
    <PickerShell label={label} spoken={`${label}：${current}`} tone={tone} disabled={disabled} title={title} align={align} placement={placement} size={size} menuMinWidth={menuMinWidth ?? (appearance === 'model' ? 360 : undefined)} appearance={appearance} iconOnly={iconOnly} value={shown}>
      {(close) => {
        const choices = <>
          <div className="chat-picker-heading">{label}</div>
          <PickerChoices options={options} value={value} search={search} appearance={appearance} showDescriptions={showDescriptions} onSelect={(next) => {
            close(true)
            if (next !== value) onChange(next)
          }} />
        </>
        return <>
          {appearance === 'model' ? <div className="model-picker-content">{choices}</div> : choices}
          {footer && <><div className="menu-separator" role="separator" />{footer(close)}</>}
        </>
      }}
    </PickerShell>
  )
}

export function ChatMultiPicker({ label, summary, options, selected, search, onToggle }: {
  label: string
  summary: string
  options: readonly PickerOption[]
  selected: ReadonlySet<string>
  search: { label: string; empty: string }
  onToggle: (value: string) => void
}) {
  const trigger = useRef<HTMLElement>(null)
  const searchInput = useRef<HTMLInputElement>(null)
  const [query, setQuery] = useState('')
  const shown = matchingChoices(options, query)
  return (
    <details className="chat-multi-picker" onToggle={(event) => {
      if (event.currentTarget.open) searchInput.current?.focus({ preventScroll: true })
      else setQuery('')
    }} onKeyDown={(event) => {
      if (event.key !== 'Escape' || !event.currentTarget.open || event.nativeEvent.isComposing) return
      event.preventDefault()
      event.currentTarget.open = false
      trigger.current?.focus()
    }}>
      <summary ref={trigger} className="chat-picker" data-size="field" aria-label={`${label}：${summary}`}>
        <span className="chat-picker-value">{summary}</span><ChevronDownIcon />
      </summary>
      <div className="chat-multi-picker-panel">
        <input ref={searchInput} className="input" aria-label={search.label} placeholder={search.label}
          value={query} onChange={(event) => setQuery(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === 'Enter' && !event.nativeEvent.isComposing) event.preventDefault()
          }} />
        <div className="chat-multi-picker-options">
          {shown.map((option) => (
            <label key={option.value}>
              <input type="checkbox" checked={selected.has(option.value)} disabled={option.disabled} onChange={() => onToggle(option.value)} />
              <span title={option.label}>{option.label}</span>
            </label>
          ))}
          {shown.length === 0 && <p className="menu-note">{search.empty}</p>}
        </div>
      </div>
    </details>
  )
}

function matchingChoices(options: readonly PickerOption[], query: string) {
  const needle = query.trim().toLowerCase()
  return needle ? options.filter((option) => `${option.label} ${option.value} ${option.description ?? ''}`.toLowerCase().includes(needle)) : options
}

function PickerChoices({ options, value, search, onSelect, appearance, showDescriptions }: {
  options: readonly PickerOption[]
  value: string | null
  search?: { label: string; empty: string }
  onSelect: (value: string) => void
  appearance?: 'model'
  showDescriptions: boolean
}) {
  const [query, setQuery] = useState('')
  const shown = search ? matchingChoices(options, query) : options
  const searchInput = search && (
    <input
      className={appearance === 'model' ? 'input' : 'input menu-search'}
      data-menu-search
      aria-label={search.label}
      placeholder={search.label}
      value={query}
      onChange={(event) => setQuery(event.target.value)}
      onKeyDown={(event) => {
        if (event.key !== 'Enter' || event.nativeEvent.isComposing) return
        event.preventDefault()
        const first = shown.find((option) => !option.disabled)
        if (first) onSelect(first.value)
      }}
    />
  )
  const choices = <>
    {shown.map((option) => <PickerItem key={option.value} option={option} checked={option.value === value} showDescription={showDescriptions || option.disabled === true} onSelect={() => onSelect(option.value)} />)}
    {search && shown.length === 0 && <p className="menu-note" role="status">{search.empty}</p>}
  </>
  return <>
    {appearance === 'model' && search ? <label className="model-picker-search"><SearchIcon />{searchInput}</label> : searchInput}
    {appearance === 'model' ? <div className="model-picker-options">{choices}</div> : choices}
  </>
}

export type ModelOption = PickerOption & { efforts: readonly PickerOption[]; group?: string; groupKey?: string; triggerLabel?: string }

function ModelChoices({ models, value, onSelect }: {
  models: readonly ModelOption[]
  value: string | null
  onSelect: (option: ModelOption) => void
}) {
  const [query, setQuery] = useState('')
  const searchable = models.length > 7
  const needle = query.trim().toLowerCase()
  const shown = searchable && needle ? models.filter((option) =>
    `${option.label} ${option.value} ${option.group ?? ''} ${option.description ?? ''}`.toLowerCase().includes(needle)) : models
  return (
    <div className="model-picker-content">
      <div className="chat-picker-heading">{t('AgentModelPicker.model')}</div>
      {searchable && <label className="model-picker-search">
        <SearchIcon />
        <input
          className="input"
          data-menu-search
          aria-label={t('ChatPicker.searchModels')}
          placeholder={t('ChatPicker.searchModels')}
          value={query}
          onChange={(event) => setQuery(event.target.value)}
          onKeyDown={(event) => {
            if (event.key !== 'Enter' || event.nativeEvent.isComposing) return
            event.preventDefault()
            const first = shown.find((option) => !option.disabled)
            if (first) onSelect(first)
          }}
        />
      </label>}
      <div className="model-picker-options" role="group" aria-label={t('AgentModelPicker.model')}>
        {shown.map((option, index) => <Fragment key={option.value}>
          {option.group && (index === 0 || option.groupKey !== shown[index - 1]?.groupKey) && <div className="model-picker-group">{option.group}</div>}
          <PickerItem option={option} checked={option.value === value} showDescription={option.disabled === true} onSelect={() => onSelect(option)} />
        </Fragment>)}
        {shown.length === 0 && <p className="menu-note" role="status">{t('ChatPicker.noMatchingModels')}</p>}
      </div>
    </div>
  )
}

// The model and how hard it thinks, as one button: "Opus 5.5 · 高". Its menu lists the models
// first, then the picked one's effort slider pinned to its foot, so a long list cannot scroll
// them away. Picking a model that has efforts keeps the menu open for them.
export function ChatModelPicker({ models, model, effort, onModel, onEffort, disabled = false, title, align = 'end', placement, size, separateEffort = false }: {
  models: readonly ModelOption[]
  model: string | null
  effort: string | null
  onModel: (model: string) => void
  onEffort: (effort: string) => void | Promise<unknown>
  disabled?: boolean
  title?: string
  align?: 'start' | 'end'
  placement?: 'above' | 'below'
  size?: PickerSize
  separateEffort?: boolean
}) {
  // A switch a running agent has yet to confirm: its efforts show, but wait for it.
  const [picked, setPicked] = useState<string | null>(null)
  const [effortChoice, setEffortChoice] = useState<{
    request: number
    model: string | null
    value: string
    from: string | null
    settled: boolean
  } | null>(null)
  const effortRequest = useRef(0)
  const currentEffort = effortChoice?.model === model ? effortChoice.value : effort
  // Keep the requested effort visible until its authoritative value arrives. A response may
  // precede the state notification; an earlier request must not overwrite a newer choice.
  useEffect(() => {
    if (!effortChoice) return
    if (effortChoice.model !== model || (effortChoice.value === effort && (effort !== effortChoice.from || effortChoice.settled))) {
      setEffortChoice(null)
    }
  }, [model, effort, effortChoice])
  const chooseEffort = (next: string) => {
    if (next === currentEffort) return
    const request = ++effortRequest.current
    setEffortChoice({ request, model, value: next, from: effort, settled: false })
    const finish = (saved: unknown) => setEffortChoice((current) => {
      if (current?.request !== request) return current
      if (saved === null || saved === false) return null
      return { ...current, settled: true }
    })
    try {
      const result = onEffort(next)
      if (result) void result.then(finish, () => finish(null))
    } catch (error) {
      finish(null)
      throw error
    }
  }
  const switching = picked !== null && picked !== model ? picked : null
  const shown = models.find((each) => each.value === (switching ?? model))
  const efforts = shown?.efforts ?? []
  const currentModel = models.find((each) => each.value === model)
  const modelLabel = currentModel?.triggerLabel ?? currentModel?.label ?? t('ChatPicker.defaultModel')
  const effortLabel = currentModel?.efforts.find((each) => each.value === currentEffort)?.label ?? null
  const effortTitle = t('ChatPicker.reasoningEffort_373')
  const shownEffort = effortLabel ?? t('ChatPicker.defaultEffort')
  const forget = useCallback(() => setPicked(null), [])
  return <>
    {separateEffort && efforts.length > 0 && (
      <PickerShell label={effortTitle} spoken={`${effortTitle}：${shownEffort}`} title={`${effortTitle}：${shownEffort}`} disabled={disabled} align="start" placement={placement} appearance="effort"
        value={<><span className="chat-picker-icon" aria-hidden="true"><BoltIcon /></span>{shownEffort}</>}>
        {() => <ReasoningEffortSlider key={shown?.value} options={efforts} value={currentEffort} pending={false} onChange={chooseEffort} />}
      </PickerShell>
    )}
    <PickerShell
      label={t(separateEffort ? 'AgentModelPicker.model' : 'ChatPicker.modelAndReasoningEffort')}
      spoken={t('ChatPicker.model', { modelLabel, value2: !separateEffort && effortLabel ? t('ChatPicker.reasoningEffort', { effortLabel }) : '' })}
      disabled={disabled}
      title={title ?? `${modelLabel}${!separateEffort && effortLabel ? ` · ${effortLabel}` : ''}`}
      align={align}
      placement={placement}
      size={size}
      appearance="model"
      menuMinWidth={360}
      value={<><span className="model-picker-name">{modelLabel}</span>{!separateEffort && effortLabel && <span className="model-picker-effort"><SlidersIcon /><span>{effortLabel}</span></span>}</>}
      onClose={forget}
    >
      {(close) => (
        <>
          <ModelChoices models={models} value={switching ?? model} onSelect={(option) => {
            if (separateEffort || option.efforts.length === 0) close(true)
            else setPicked(option.value)
            if (option.value !== model) onModel(option.value)
          }} />
          {!separateEffort && efforts.length > 0 && (
            <div className="chat-picker-efforts">
              <ReasoningEffortSlider key={shown?.value} options={efforts} value={switching === null ? currentEffort : null} pending={switching !== null} onChange={chooseEffort} />
            </div>
          )}
        </>
      )}
    </PickerShell>
  </>
}
