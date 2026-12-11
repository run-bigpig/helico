import { useLayoutEffect, useRef, type ReactNode } from 'react'

export function BottomSheet({ label, closeLabel, onDismiss, children }: {
  label: string
  closeLabel: string
  onDismiss: () => void
  children: ReactNode
}) {
  const ref = useRef<HTMLDialogElement>(null)
  useLayoutEffect(() => {
    const dialog = ref.current
    dialog?.showModal()
    return () => dialog?.close()
  }, [])
  return (
    <dialog ref={ref} className="hrw-sheet" aria-label={label} onCancel={(event) => {
      event.preventDefault()
      onDismiss()
    }}>
      <div className="hrw-sheet-header">
        <h2>{label}</h2>
        <button type="button" className="hrw-sheet-close" aria-label={closeLabel} onClick={onDismiss}>×</button>
      </div>
      {children}
    </dialog>
  )
}
