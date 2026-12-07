import { useRef, useState, type CSSProperties, type KeyboardEvent } from 'react'
import { t } from '../i18n'
import type { PickerOption } from './ChatPicker'
import { SlidersIcon } from './icons'
import './reasoning-effort-slider.css'

// The agent supplies the order and values. Dragging previews locally; release commits one value.
export function ReasoningEffortSlider({ options, value, pending, onChange }: {
  options: readonly PickerOption[]
  value: string | null
  pending: boolean
  onChange: (value: string) => void
}) {
  const choices = options.filter((option) => !option.disabled)
  const selected = choices.findIndex((option) => option.value === value)
  const [preview, setPreview] = useState<number | null>(null)
  const dragging = useRef(false)
  const index = preview ?? Math.max(0, selected)
  const unset = preview === null && selected < 0
  const fraction = choices.length > 1 ? index / (choices.length - 1) : 0.5
  const label = pending ? t('ChatPicker.switchingModel') : unset ? t('ChatPicker.defaultEffort') : choices[index]?.label ?? t('ChatPicker.defaultEffort')
  const disabled = pending || choices.length === 0
  const dense = choices.length > 5

  const commit = (index: number) => {
    const option = choices[index]
    if (!disabled && option && option.value !== value) onChange(option.value)
    setPreview(null)
  }
  const cancel = () => {
    dragging.current = false
    setPreview(null)
  }
  const onKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    let next: number
    switch (event.key) {
      case 'ArrowRight':
      case 'ArrowUp': next = selected < 0 ? 0 : index + 1; break
      case 'ArrowLeft':
      case 'ArrowDown': next = index - 1; break
      case 'Home': next = 0; break
      case 'End': next = choices.length - 1; break
      case 'PageUp': next = index + Math.max(1, Math.floor(choices.length / 4)); break
      case 'PageDown': next = index - Math.max(1, Math.floor(choices.length / 4)); break
      default: return
    }
    // These keys adjust the slider, rather than moving focus to another menu item.
    event.preventDefault()
    event.stopPropagation()
    commit(Math.min(choices.length - 1, Math.max(0, next)))
  }

  return (
    <div className="effort-slider" data-disabled={disabled || undefined} data-unset={unset || undefined} data-dragging={preview !== null || undefined} data-dense={dense || undefined}
      style={{ '--effort-count': Math.max(1, choices.length), '--effort-progress': `${fraction * 100}%` } as CSSProperties}>
      <div className="effort-slider-heading">
        <span><SlidersIcon />{t('ChatPicker.reasoningEffort_373')}</span>
        <span className="effort-slider-value">{label}</span>
      </div>
      <div className="effort-slider-control">
        <div className="effort-slider-rail" aria-hidden="true">
          <span className="effort-slider-fill" />
          {choices.map((option, tick) => <i key={option.value} className="effort-slider-tick" data-filled={!unset && tick <= index || undefined}
            style={{ left: `${choices.length > 1 ? tick / (choices.length - 1) * 100 : 50}%` }} />)}
          <span className="effort-slider-thumb"><span className="effort-slider-butterfly" /></span>
        </div>
        <input
          className="effort-slider-input"
          type="range"
          min={0}
          max={Math.max(0, choices.length - 1)}
          step={1}
          value={index}
          aria-label={t('ChatPicker.reasoningEffort_373')}
          aria-valuetext={label}
          disabled={disabled || choices.length === 1}
          onChange={(event) => {
            const next = Number(event.currentTarget.value)
            if (dragging.current) setPreview(next)
            else commit(next)
          }}
          onPointerDown={(event) => {
            dragging.current = true
            setPreview(index)
            event.currentTarget.setPointerCapture(event.pointerId)
          }}
          onPointerUp={(event) => {
            if (!dragging.current) return
            dragging.current = false
            commit(Number(event.currentTarget.value))
          }}
          onPointerCancel={cancel}
          onLostPointerCapture={() => { if (dragging.current) cancel() }}
          onBlur={cancel}
          onKeyDown={onKeyDown}
        />
      </div>
      <div className="effort-slider-labels" role="group" aria-label={t('ChatPicker.reasoningEffort_373')}>
        {choices.map((option, tick) => (!dense || tick === 0 || tick === choices.length - 1) && <button key={option.value} className="effort-slider-label" type="button" role="menuitemradio"
          aria-checked={!pending && !unset && index === tick} disabled={disabled} title={option.description ?? option.label}
          onClick={() => commit(tick)}>{option.label}</button>)}
      </div>
    </div>
  )
}
