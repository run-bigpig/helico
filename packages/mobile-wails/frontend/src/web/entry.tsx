import { useCallback, useState } from 'react'
import type { Root } from 'react-dom/client'
import { App } from '../App'
import type { Computer } from '../native-contract'
import { createMobileSession } from '../session'
import { createBrowserNative } from './browser'
import { relayID, takeWebLink, webPairingLink, type WebTarget } from './links'
import { PairingScanner } from './pairing-scanner'

function WebApp({ pairing, target }: { pairing: string; target?: WebTarget }) {
  const [scan, setScan] = useState<(link: string) => void>()
  const [client] = useState(() => {
    const scanAvailable = isSecureContext && typeof navigator.mediaDevices?.getUserMedia === 'function'
    const native = createBrowserNative(pairing, () => new Promise((resolve) => setScan(() => resolve)))
    return {
      native,
      session: createMobileSession(native),
      web: {
        scanAvailable,
        target: target?.workspace,
        matches: target && ((computer: Computer) => computer.bridges.some((url) => relayID(url, location.origin) === target.computerId)),
        normalizePairingLink: (value: string) => webPairingLink(value, location.origin)
      }
    }
  })
  const finishScan = useCallback((link: string) => {
    setScan(undefined)
    scan?.(link)
  }, [scan])

  return <>
    <App {...client} />
    {scan && <PairingScanner onResult={finishScan} />}
  </>
}

export function renderWeb(root: Root) {
  const { pairing, target } = takeWebLink()
  root.render(<WebApp pairing={pairing} target={target} />)
}
