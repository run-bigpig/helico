import { useRef, useState } from 'react'
import { t } from '../i18n'
import { useModalDialog } from '../use-modal-dialog'
import { useOccludesBrowser } from '../browser-occlusion'
import { confirmParts, useConfirmDialog } from '../confirm-dialog'
import { WarningIcon } from './icons'

// The app's own confirm box, in every window: the question as the title, what it means under it.
export function ConfirmDialog() {
  const asking = useConfirmDialog((state) => state.asking)
  return asking ? <ConfirmForm key={asking.message} /> : null
}

function ConfirmForm() {
  useOccludesBrowser()
  const cancelButton = useRef<HTMLButtonElement>(null)
  const submit = useRef<HTMLButtonElement>(null)
  const asking = useConfirmDialog((state) => state.asking)
  const [ticked, setTicked] = useState(asking?.option?.checked ?? false)
  const dialog = useModalDialog(asking?.danger ? cancelButton : submit)
  if (!asking) return null
  const { message, confirm, cancel, danger, option, answer } = asking
  const { title, body } = confirmParts(message)
  return <dialog ref={dialog} className="modal confirm-dialog" data-danger={danger || undefined} aria-labelledby="confirm-dialog-title" aria-describedby={body ? 'confirm-dialog-body' : undefined} onCancel={(event) => { event.preventDefault(); answer(false) }}>
    <form className="modal-body modal-layout" onSubmit={(event) => { event.preventDefault(); answer(true, ticked) }}>
      <div className="modal-scroll">
        <div className="confirm-dialog-question">
          {danger && <span className="confirm-dialog-icon" aria-hidden="true"><WarningIcon /></span>}
          <div className="confirm-dialog-text">
            <h2 id="confirm-dialog-title">{title}</h2>
            {body && <p id="confirm-dialog-body">{body}</p>}
            {option && <label className="confirm-dialog-option"><input type="checkbox" checked={ticked} onChange={(event) => setTicked(event.target.checked)} />{option.label}</label>}
          </div>
        </div>
      </div>
      <footer className="modal-footer confirm-dialog-footer">
        <button ref={cancelButton} type="button" className="button" onClick={() => answer(false)}>{cancel ?? t('ChatCommandSettings.cancel')}</button>
        <button ref={submit} type="submit" className={danger ? 'button danger' : 'button primary'}>{confirm}</button>
      </footer>
    </form>
  </dialog>
}
