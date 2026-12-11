import { useEffect, useMemo, useState } from 'react'
import { previewUrl } from './file-links'

export function isPreviewAddress(address: unknown): address is string {
  return typeof address === 'string' && /^http:\/\/127\.0\.0\.1:\d{1,5}\/preview\/[a-f0-9-]{36}\//.test(address)
}

export function usePreviewAddresses(paths: readonly string[], version?: string | number): ReadonlyMap<string, string> {
  const key = JSON.stringify(paths)
  const required = useMemo(() => [...new Set(JSON.parse(key) as string[])], [key])
  const bridge = typeof window === 'undefined' ? undefined : window.helico
  const suffix = version === undefined ? '' : `?v=${encodeURIComponent(version)}`
  const fallback = useMemo(() => new Map(required.map(path => [path, previewUrl(path) + suffix])), [required, suffix])
  const [result, setResult] = useState<{ files: string; version?: string | number; addresses: Map<string, string> }>()
  useEffect(() => {
    if (!bridge?.previewCreate || required.length === 0) return
    let stopped = false
    const opened = new Map<string, string>()
    void Promise.all(required.map(async path => {
      try {
        const address = await bridge.previewCreate?.(path)
        if (!isPreviewAddress(address)) return
        if (stopped) { void bridge.previewRemove?.(address); return }
        opened.set(path, address)
      } catch { /* An unavailable native preview falls through to the component's error state. */ }
    })).then(() => {
      if (!stopped) setResult({ files: key, version, addresses: new Map(required.map(path => [path, opened.get(path) ?? previewUrl(path) + suffix])) })
    })
    return () => {
      stopped = true
      for (const address of opened.values()) void bridge.previewRemove?.(address)
    }
  }, [bridge, key, required, suffix, version])
  if (!bridge?.previewCreate) return fallback
  return result?.files === key && result.version === version ? result.addresses : new Map()
}

export function usePreviewAddress(path: string | null | undefined, version?: string | number): string | undefined {
  return usePreviewAddresses(path ? [path] : [], version).get(path ?? '')
}
