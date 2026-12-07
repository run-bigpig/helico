import { useOccludesBrowser } from '../browser-occlusion'
import { useModalDialog } from '../use-modal-dialog'
import { getLocale, t, tr } from '../i18n'
import { useEffect, useId, useLayoutEffect, useRef, useState, type FormEvent } from 'react'
import { translatedText, type LoginPrompt } from '@helico/protocol'
import { answerLogin, closeLogin, useCore } from '../core-store'
import { sourceProblemText } from '../labels'
import { ChatMultiPicker, ChatPicker } from './ChatPicker'
import { CloseIcon } from './icons'

// One question of a sign-in flow. Keyed by prompt id, so each question starts empty.
function PromptForm({ prompt, formId, onReady }: { prompt: LoginPrompt; formId: string; onReady(ready: boolean): void }) {
  prompt = translatedText(prompt, getLocale())
  const field = useRef<HTMLDivElement>(null)
  const options = (prompt.options ?? []).map((option) => translatedText(option, getLocale()))
  const [value, setValue] = useState(prompt.defaultValue ?? prompt.options?.[0]?.value ?? '')
  const [selected, setSelected] = useState(() => new Set(options.filter(({ value }) => prompt.defaultValues?.includes(value)).map(({ value }) => value)))
  const multiple = prompt.kind === 'multi-select'
  const answer = multiple ? options.flatMap(({ value }) => selected.has(value) ? [value] : []) : value
  const canSubmit = typeof answer === 'string' ? answer.trim().length > 0 : answer.length > 0

  useEffect(() => {
    field.current?.querySelector<HTMLElement>('summary, input, button')?.focus()
  }, [])

  useLayoutEffect(() => { onReady(canSubmit) }, [canSubmit, onReady])

  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (canSubmit) void answerLogin(answer)
  }

  return (
    <form id={formId} className="login-form" onSubmit={submit}>
      <div className="modal-field" ref={field}>
        {multiple || prompt.kind === 'select' ? (
          <>
            <span className="modal-label">{prompt.label}</span>
            {multiple ? (
              <ChatMultiPicker label={prompt.label} options={options} selected={selected}
                summary={selected.size ? t('SourceLoginDialog.choicesSelected', { count: selected.size }) : t('SourceLoginDialog.chooseOptions')}
                search={{ label: t('SourceLoginDialog.searchOptions'), empty: t('SourceLoginDialog.noOptions') }}
                onToggle={(value) => setSelected((current) => {
                  const next = new Set(current)
                  if (next.has(value)) next.delete(value)
                  else next.add(value)
                  return next
                })} />
            ) : (
              <ChatPicker label={prompt.label} value={value} placeholder={t('SourceLoginDialog.chooseOptions')} options={options}
                placement="below" size="field" onChange={setValue} />
            )}
          </>
        ) : (
          <>
            <label className="modal-label" htmlFor={`${formId}-answer`}>{prompt.label}</label>
            <input
              id={`${formId}-answer`}
              className={prompt.kind === 'secret' ? 'input modal-input mono' : 'input modal-input'}
              type={prompt.kind === 'secret' ? 'password' : 'text'}
              value={value}
              onChange={(e) => setValue(e.target.value)}
              placeholder={prompt.placeholder}
              autoComplete={prompt.kind === 'secret' ? 'new-password' : 'off'}
              spellCheck={false}
            />
          </>
        )}
      </div>
      {prompt.error && <p className="modal-error" role="alert">{prompt.error}</p>}
      {(prompt.hint || prompt.link) && (
        <p className="settings-field-hint">
          {prompt.hint}
          {prompt.link && (
            <>
              {' '}
              <a href={prompt.link.url} target="_blank" rel="noreferrer">
                {translatedText(prompt.link, getLocale()).label}
              </a>
            </>
          )}
        </p>
      )}
    </form>
  )
}

// Renders whatever a source's sign-in flow asks, in the vocabulary every client shares.
export function SourceLoginDialog() {
  const login = useCore((s) => s.login)
  const dialog = useModalDialog()
  useOccludesBrowser(Boolean(login))
  const ids = useId()
  const formId = `${ids}-form`
  const [canSubmit, setCanSubmit] = useState(false)

  if (!login) {
    return null
  }
  const { result, prompt, notices } = login

  return (
    <dialog
      ref={dialog}
      className="modal login-dialog"
      aria-labelledby={`${ids}-heading`}
      onCancel={(event) => {
        event.preventDefault()
        closeLogin()
      }}
    >
      <div className="modal-body modal-layout">
        <header className="modal-header">
          <h2 id={`${ids}-heading`}>{tr('SourceLoginDialog.signInTo', { value1: login.name })}</h2>
          <button type="button" className="icon-button modal-close" aria-label={t('BackdropPicker.close')} onClick={closeLogin}>
            <CloseIcon />
          </button>
        </header>

        <div className="modal-scroll">
          {notices.map((notice, index) => (
            <div key={index} className="login-notice">
              <p>{translatedText(notice, getLocale()).message}</p>
              {notice.code && (
                <div className="login-code">
                  <code>{notice.code}</code>
                  <button type="button" className="button" onClick={() => void navigator.clipboard.writeText(notice.code ?? '').catch(() => {})}>{t('CopyButton.copy')}</button>
                </div>
              )}
              {notice.url && (
                <a href={notice.url} target="_blank" rel="noreferrer">
                  {notice.url}
                </a>
              )}
            </div>
          ))}

          {result ? (
            <p className={result.problem ? 'modal-error' : 'login-success'} role="status">
              {result.problem ? t('SourceLoginDialog.signInFailed', { value1: sourceProblemText(result.problem) }) : t('SourceLoginDialog.signedIn', { value1: result.account ?? '' })}
            </p>
          ) : prompt ? (
            <PromptForm key={prompt.promptId} formId={formId} prompt={prompt.prompt} onReady={setCanSubmit} />
          ) : (
            <p className="muted" role="status">{t('SourceLoginDialog.connecting')}</p>
          )}
        </div>
        <footer className="modal-footer">
          <button type="button" className={result ? 'button primary' : 'button ghost'} onClick={closeLogin}>
            {result ? t('ChatSubagents.done') : t('ChatCommandSettings.cancel')}
          </button>
          {!result && prompt && <button type="submit" form={formId} className="button primary" disabled={!canSubmit}>{t('DiscussionView.continue')}</button>}
        </footer>
      </div>
    </dialog>
  )
}
