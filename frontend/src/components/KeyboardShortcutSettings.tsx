import { useEffect, useRef, useState, type ReactElement } from 'react'
import { ShortcutAction, SHORTCUTS, SHORTCUT_GROUPS, SHORTCUT_GROUP_LABELS, SHORTCUT_SCOPE_LABELS, shortcutBindings, shortcutConflict, reservedActionShortcut, shortcutBinding, shortcutLabel, formatShortcut, withShortcut, type ShortcutBinding } from '../../../shared/keyboard-shortcuts'
import { messageSearchText, t } from '../i18n'
import { SHORTCUT_PLATFORM } from '../keyboard-shortcuts'
import { setPreference, usePreferences } from '../preferences'
import { SettingsGroup, SettingsRow } from './SettingsControls'
import { BoardIcon, ChatIcon, DocumentIcon, FitPanelIcon, GroupChatIcon, MonitorIcon, PencilIcon, SearchIcon, SlidersIcon } from './icons'
import './keyboard-shortcut-settings.css'

const GROUP_ICONS: Record<(typeof SHORTCUT_GROUPS)[number], () => ReactElement> = {
  app: MonitorIcon, tasks: BoardIcon, conversations: GroupChatIcon, chat: ChatIcon, files: DocumentIcon, panels: FitPanelIcon, forms: SlidersIcon
}

export function KeyboardShortcutSettings() {
  const settings = usePreferences((state) => state.panelShortcuts)
  const [query, setQuery] = useState('')
  const [editor, setEditor] = useState<ShortcutAction | null>(null)
  const [recording, setRecording] = useState<ShortcutAction | null>(null)
  const [error, setError] = useState('')
  const activeButton = useRef<HTMLButtonElement | null>(null)
  const recordButton = useRef<HTMLButtonElement | null>(null)
  const stopRecording = () => {
    setRecording(null)
    setError('')
    recordButton.current?.focus()
  }
  const label = (action: ShortcutAction) => t(SHORTCUTS[action].label)

  const apply = (action: ShortcutAction, binding: ShortcutBinding | null | undefined) => {
    const current = usePreferences.getState().panelShortcuts
    const next = binding === undefined ? SHORTCUTS[action].defaults(SHORTCUT_PLATFORM) : binding === null ? [] : [binding]
    const conflict = shortcutConflict(current, SHORTCUT_PLATFORM, action, next)
    if (conflict) {
      setError(t('KeyboardShortcuts.conflict', { action: label(conflict) }))
      return false
    }
    if (binding && reservedActionShortcut(action, binding, SHORTCUT_PLATFORM)) { setError(t('KeyboardShortcuts.reserved')); return false }
    setPreference('panelShortcuts', withShortcut(current, SHORTCUT_PLATFORM, action, binding))
    stopRecording()
    setEditor(null)
    activeButton.current?.focus()
    return true
  }

  useEffect(() => {
    if (!recording) return
    const capture = (event: KeyboardEvent) => {
      if (event.isComposing || event.keyCode === 229 || event.getModifierState('AltGraph')) return
      event.preventDefault()
      event.stopImmediatePropagation()
      if (event.repeat) return
      if (event.key === 'Escape') { stopRecording(); return }
      const binding = shortcutBinding(event)
      if (!binding) return
      apply(recording, binding)
    }
    window.addEventListener('keydown', capture, true)
    return () => window.removeEventListener('keydown', capture, true)
  }, [recording])

  const needle = query.trim().toLowerCase()
  const actions = ShortcutAction.options.filter((action) => {
    const bindings = shortcutBindings(settings, SHORTCUT_PLATFORM, action)
    const keys = bindings.map((binding) => `${binding.key} ${binding.ctrl ? 'ctrl control' : ''} ${binding.meta ? 'cmd command' : ''} ${binding.alt ? 'alt option' : ''} ${binding.shift ? 'shift' : ''}`).join(' ')
    return `${messageSearchText(label(action))} ${messageSearchText(t(SHORTCUT_GROUP_LABELS[SHORTCUTS[action].group]))} ${messageSearchText(t(SHORTCUT_SCOPE_LABELS[SHORTCUTS[action].scope]))} ${keys} ${shortcutLabel(settings, SHORTCUT_PLATFORM, action)}`.toLowerCase().includes(needle)
  })
  const changed = ShortcutAction.options.some((action) => settings[SHORTCUT_PLATFORM]?.[action] !== undefined)
  const primary = SHORTCUT_PLATFORM === 'darwin' ? '⌘' : 'Ctrl+'
  const references = [
    ['KeyboardShortcuts.copy', `${primary}C`], ['KeyboardShortcuts.cut', `${primary}X`], ['KeyboardShortcuts.paste', `${primary}V`],
    ['KeyboardShortcuts.undo', `${primary}Z`], ['KeyboardShortcuts.redo', SHORTCUT_PLATFORM === 'darwin' ? '⇧⌘Z' : 'Ctrl+Y'],
    ['KeyboardShortcuts.newline', 'Shift+Enter'], ['KeyboardShortcuts.dismiss', 'Esc'], ['KeyboardShortcuts.menuNavigation', '↑ / ↓ / Enter'],
    ['KeyboardShortcuts.terminalInterrupt', 'Ctrl+C']
  ] as const
  const visibleReferences = references.filter(([key, keys]) => `${messageSearchText(t(key))} ${keys}`.toLowerCase().includes(needle))

  return <div className="keyboard-shortcut-settings" data-shortcut-recording={recording ? true : undefined}>
    <div className="keyboard-shortcut-toolbar">
      <label className="keyboard-shortcut-search">
        <SearchIcon />
        <input className="input" type="search" aria-label={t('KeyboardShortcuts.search')} placeholder={t('KeyboardShortcuts.search')} value={query} onChange={(event) => setQuery(event.target.value)} />
      </label>
      <button type="button" className="button" disabled={!changed} onClick={() => {
        setPreference('panelShortcuts', { ...settings, [SHORTCUT_PLATFORM]: undefined })
        setEditor(null)
        setRecording(null)
        setError('')
      }}>{t('KeyboardShortcuts.resetAll')}</button>
    </div>
    {needle && <p className="muted keyboard-shortcut-count" role="status">{t('KeyboardShortcuts.count', { count: actions.length })}</p>}
    <p className="muted keyboard-shortcut-hint">{t('KeyboardShortcuts.hint')}</p>
    {error && !editor && <p className="keyboard-shortcut-error" role="alert">{error}</p>}
    {SHORTCUT_GROUPS.map((group) => {
      const groupActions = actions.filter((action) => SHORTCUTS[action].group === group)
      const Icon = GROUP_ICONS[group]
      return groupActions.length > 0 && <SettingsGroup key={group} title={t(SHORTCUT_GROUP_LABELS[group])} icon={<Icon />}>
      {groupActions.map((action) => {
        const keys = shortcutLabel(settings, SHORTCUT_PLATFORM, action)
        const customized = settings[SHORTCUT_PLATFORM]?.[action] !== undefined
        const editing = editor === action
        const capturing = recording === action
        const defaults = SHORTCUTS[action].defaults(SHORTCUT_PLATFORM).map((binding) => formatShortcut(binding, SHORTCUT_PLATFORM).replace(/Escape$/, 'Esc')).join(' / ')
        const scope = t(SHORTCUT_SCOPE_LABELS[SHORTCUTS[action].scope])
        return <SettingsRow key={action} label={label(action)}
          description={editing || customized ? `${scope} · ${t('KeyboardShortcuts.default', { keys: defaults })}` : scope}
          control={(labelId) => <div className="keyboard-shortcut-editor" role="group" aria-labelledby={labelId}
            onKeyDown={(event) => {
              if (editing && !capturing && event.key === 'Escape') {
                event.preventDefault()
                event.stopPropagation()
                setEditor(null)
                setError('')
                activeButton.current?.focus()
              }
            }}>
            <div className="keyboard-shortcut-controls">
              <button type="button" className="button keyboard-shortcut-binding" aria-label={t('KeyboardShortcuts.modify', { action: label(action) })} aria-expanded={editing}
                data-unbound={!keys || undefined}
                onClick={(event) => {
                  activeButton.current = event.currentTarget
                  setRecording(null)
                  setEditor(editing ? null : action)
                  setError('')
                }}>
                {keys ? <kbd>{keys}</kbd> : t('KeyboardShortcuts.disabled')}
              </button>
              {editing && <>
                <button type="button" ref={recordButton} className="button" aria-pressed={capturing} onClick={() => {
                  if (capturing) stopRecording()
                  else { setRecording(action); setError('') }
                }}>{t(capturing ? 'KeyboardShortcuts.recording' : 'KeyboardShortcuts.record')}</button>
                {keys && <button type="button" className="button ghost" onClick={() => apply(action, null)}>{t('KeyboardShortcuts.disable')}</button>}
              </>}
              {customized && <button type="button" className="button ghost" onClick={(event) => {
                if (!editing) activeButton.current = event.currentTarget.parentElement?.querySelector('.keyboard-shortcut-binding') ?? null
                apply(action, undefined)
              }}>{t('KeyboardShortcuts.reset')}</button>}
            </div>
            {capturing && <span className="keyboard-shortcut-edit-hint muted" role="status">{t('KeyboardShortcuts.recordingHint', { action: label(action) })}</span>}
            {editing && error && <p className="keyboard-shortcut-error" role="alert">{error}</p>}
          </div>} />
      })}
    </SettingsGroup>})}
    {visibleReferences.length > 0 && <SettingsGroup title={t('KeyboardShortcuts.groupEditing')} icon={<PencilIcon />}>
      {visibleReferences.map(([key, keys]) => <SettingsRow key={key} label={t(key)} description={t('KeyboardShortcuts.nativeEditing')}
        control={() => <kbd className="keyboard-shortcut-reference">{keys}</kbd>} />)}
    </SettingsGroup>}
    {actions.length === 0 && visibleReferences.length === 0 && <p className="muted" role="status">{t('KeyboardShortcuts.noResults')}</p>}
  </div>
}
