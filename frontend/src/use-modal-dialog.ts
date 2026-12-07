import { useLayoutEffect, useRef, type RefObject } from 'react'

export function useModalDialog(initialFocus?: RefObject<HTMLElement | null>, fallback?: string, returnFocus?: RefObject<HTMLElement | null>) {
  const ref = useRef<HTMLDialogElement>(null)

  useLayoutEffect(() => {
    const dialog = ref.current
    if (!dialog) return
    const opener = returnFocus?.current ?? (document.activeElement instanceof HTMLElement ? document.activeElement : null)
    if (!dialog.open) dialog.showModal()
    initialFocus?.current?.focus()

    return () => {
      dialog.close()
      // React can remove the dialog before cleanup. Restore focus after commit, unless
      // another dialog or the destination of a successful action already has it.
      queueMicrotask(() => {
        const active = document.activeElement
        if (active !== document.body && active?.isConnected) return
        if (opener?.isConnected) opener.focus({ preventScroll: true })
        if (fallback && document.activeElement === document.body) {
          document.querySelector<HTMLElement>(fallback)?.focus({ preventScroll: true })
        }
      })
    }
  }, [initialFocus, fallback, returnFocus])

  return ref
}

export function revealModalError(element: HTMLElement | null) {
  element?.scrollIntoView({ block: 'nearest' })
}

export function focusModalError(element: HTMLElement | null) {
  revealModalError(element)
  element?.focus({ preventScroll: true })
}
