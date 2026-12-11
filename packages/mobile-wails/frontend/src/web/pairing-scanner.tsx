import { useEffect, useRef, useState } from 'react'
import { BottomSheet } from '@helico/remote-client'
import { getLanguage, getLocale, strings } from '../strings'
import { webPairingLink } from './links'
import './scanner.css'

type ScanStatus = 'cameraPermission' | 'cameraAim' | 'cameraInvalid' | 'scan'

export function PairingScanner({ onResult }: { onResult: (link: string) => void }) {
  const [status, setStatus] = useState<ScanStatus>('cameraPermission')
  const videoRef = useRef<HTMLVideoElement>(null)
  const text = strings[getLocale(getLanguage())]

  useEffect(() => {
    const video = videoRef.current
    if (!video) return
    let stream: MediaStream | undefined
    let timer: ReturnType<typeof setTimeout> | undefined
    let stopped = false
    const stop = () => {
      stopped = true
      clearTimeout(timer)
      stream?.getTracks().forEach((track) => track.stop())
      video.srcObject = null
    }
    const fail = () => {
      if (stopped) return
      stop()
      setStatus('scan')
    }
    const dismiss = () => {
      stop()
      onResult('')
    }
    const checkVisibility = () => { if (document.hidden) dismiss() }

    const start = async () => {
      const camera = await navigator.mediaDevices.getUserMedia({
        audio: false, video: { facingMode: { ideal: 'environment' }, width: { ideal: 960 } }
      })
      if (stopped) {
        camera.getTracks().forEach((track) => track.stop())
        return
      }
      stream = camera
      camera.getVideoTracks().forEach((track) => track.addEventListener('ended', fail, { once: true }))
      video.srcObject = camera
      const [{ default: decode }] = await Promise.all([import('jsqr'), video.play()])
      if (stopped) return
      const canvas = document.createElement('canvas')
      const context = canvas.getContext('2d', { willReadFrequently: true })
      if (!context) throw new Error('QR scanner requires a canvas')
      setStatus('cameraAim')

      const scanFrame = () => {
        if (stopped) return
        const { videoWidth, videoHeight } = video
        if (videoWidth && videoHeight && video.readyState >= 2) {
          const ratio = Math.min(1, 640 / Math.max(videoWidth, videoHeight))
          const width = Math.max(1, Math.round(videoWidth * ratio))
          const height = Math.max(1, Math.round(videoHeight * ratio))
          if (canvas.width !== width || canvas.height !== height) {
            canvas.width = width
            canvas.height = height
          }
          context.drawImage(video, 0, 0, width, height)
          const pixels = context.getImageData(0, 0, width, height)
          const result = decode(pixels.data, width, height, { inversionAttempts: 'dontInvert' })
          if (result) {
            const link = webPairingLink(result.data, location.origin)
            if (link) {
              stop()
              onResult(link)
              return
            }
            setStatus('cameraInvalid')
          }
        }
        timer = setTimeout(() => {
          try { scanFrame() } catch { fail() }
        }, 130)
      }
      scanFrame()
    }

    window.addEventListener('pagehide', dismiss)
    document.addEventListener('visibilitychange', checkVisibility)
    void start().catch(fail)
    return () => {
      window.removeEventListener('pagehide', dismiss)
      document.removeEventListener('visibilitychange', checkVisibility)
      stop()
    }
  }, [onResult])

  const cameraReady = status === 'cameraAim' || status === 'cameraInvalid'
  return <BottomSheet label={text.scanButton} closeLabel={text.dismiss} onDismiss={() => onResult('')}>
    <div className="web-pair-scanner">
      <div className="web-pair-camera" data-ready={cameraReady} hidden={status === 'scan'}>
        <video ref={videoRef} autoPlay muted playsInline aria-hidden="true" />
      </div>
      <p role={status === 'scan' ? 'alert' : 'status'}>{text[status]}</p>
      {status === 'scan' && <button type="button" onClick={() => onResult('')}>{text.cameraBack}</button>}
    </div>
  </BottomSheet>
}
