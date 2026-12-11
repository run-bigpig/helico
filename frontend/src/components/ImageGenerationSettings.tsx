import { useEffect, useId, useState } from 'react'
import { providerUrlProblem, RpcError, type ImageSettings, type ModelProvider, type RpcConnection } from '@helico/protocol'
import { useCore } from '../core-store'
import { t } from '../i18n'
import { reasonText } from '../labels'
import { ChatPicker } from './ChatPicker'
import { CheckIcon, WarningIcon } from './icons'
import { SettingsGroup, SettingsRow, Toggle } from './SettingsControls'
import './image-generation-settings.css'

type ImageSettingsLoad = { rpc: RpcConnection; settings: ImageSettings | null }
type SaveState = 'idle' | 'saving' | 'saved' | { error: string }

const normalizedBase = (value: string) => value.trim().replace(/\/+$/, '')
const imageModelsOf = (provider: ModelProvider | undefined) => provider?.models.filter((model) => model.images === true) ?? []

export function ImageGenerationSettings() {
  const rpc = useCore((s) => s.rpc)
  const [load, setLoad] = useState<ImageSettingsLoad | null>(null)
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    if (!rpc) return
    let active = true
    void rpc.call('imageSettings.get', {}).then(
      (settings) => { if (active) setLoad({ rpc, settings }) },
      () => { if (active) setLoad({ rpc, settings: null }) }
    )
    return () => { active = false }
  }, [rpc, attempt])

  if (rpc && load?.rpc === rpc && load.settings) {
    return <ImageConfiguration rpc={rpc} initial={load.settings} />
  }

  const failed = load?.rpc === rpc
  return <SettingsGroup>
    <SettingsRow label={<span role="status">{t(failed ? 'ImageGeneration.loadFailed' : 'ImageGeneration.loading')}</span>}
      control={() => failed ? <button type="button" className="button" onClick={() => {
        setLoad(null)
        setAttempt((value) => value + 1)
      }}>{t('ImageGeneration.retry')}</button> : null} />
  </SettingsGroup>
}

function ImageConfiguration({ rpc, initial }: { rpc: RpcConnection; initial: ImageSettings }) {
  const providers = useCore((s) => s.modelProviders)
  const [current, setCurrent] = useState(initial)
  const [draft, setDraft] = useState(initial)
  const [apiKey, setAPIKey] = useState('')
  const [manualModel, setManualModel] = useState(false)
  const [saveState, setSaveState] = useState<SaveState>('idle')
  const feedbackId = useId()

  const busy = saveState === 'saving'
  const usesResponses = rpc.features.includes('image-cli-responses')
  const choices = providers.filter((provider) => provider.openai !== null)
  const linked = draft.providerId !== ''
  const provider = choices.find((entry) => entry.id === draft.providerId)
  const endpoints = provider?.openai
  const bases = [...new Set((usesResponses ? [endpoints?.responsesUrl ?? endpoints?.chatUrl] : [endpoints?.chatUrl, endpoints?.responsesUrl])
    .filter((address): address is string => Boolean(address)).map(normalizedBase))]
  const model = draft.model.trim()
  const baseUrl = normalizedBase(draft.baseUrl)
  const inlineBase = linked && bases.length === 1 && baseUrl === bases[0]
  const pendingKey = apiKey.trim()
  const keepKey = !current.providerId && current.baseUrl === baseUrl && current.hasKey
  const hasKey = linked ? Boolean(provider?.hasKey) : Boolean(keepKey || pendingKey)
  const invalidAddress = Boolean(baseUrl && providerUrlProblem(baseUrl)) || baseUrl.length > 2048
  const addressProblem = linked
    ? draft.enabled && provider && !bases.includes(baseUrl) && t('ImageGeneration.addressChanged')
    : invalidAddress ? t('ImageGeneration.invalidAddress')
      : !baseUrl && (draft.enabled || pendingKey) && t('ImageGeneration.addressMissing')
  const keyProblem = draft.enabled && !hasKey && (!linked || provider) && t('ImageGeneration.keyMissing')
  const providerProblem = linked && !provider && t('ImageGeneration.missingProvider')
  const modelProblem = draft.enabled && !model && t('ImageGeneration.modelMissing')
  const canSave = !addressProblem && (!draft.enabled || !providerProblem && !keyProblem && !modelProblem)
  const dirty = draft.enabled !== current.enabled || draft.providerId !== current.providerId ||
    baseUrl !== current.baseUrl || model !== current.model || pendingKey !== ''
  const modelChoices = imageModelsOf(provider).map((entry) => ({
    value: entry.id, label: entry.id, description: entry.label !== entry.id ? entry.label : undefined
  }))
  const showModelInput = manualModel || modelChoices.length === 0 || model !== '' && !modelChoices.some((entry) => entry.value === model)
  const providersList = [
    ...choices.map((entry) => ({ value: entry.id, label: entry.name })),
    ...(providerProblem ? [{ value: draft.providerId, label: providerProblem, disabled: true }] : []),
    { value: '', label: t('ImageGeneration.custom') }
  ]

  function update(fields: Partial<ImageSettings>) {
    setDraft((previous) => ({ ...previous, ...fields }))
    setSaveState('idle')
  }

  function selectProvider(id: string) {
    const selected = choices.find((entry) => entry.id === id)
    const models = imageModelsOf(selected)
    const endpoints = selected?.openai
    setAPIKey('')
    setManualModel(false)
    update({
      providerId: id,
      baseUrl: normalizedBase((usesResponses ? endpoints?.responsesUrl ?? endpoints?.chatUrl : endpoints?.chatUrl ?? endpoints?.responsesUrl) ?? ''),
      model: models.find((entry) => entry.id === model)?.id ??
        models.find((entry) => entry.id === 'gpt-image-2')?.id ?? ''
    })
  }

  function selectModel(id: string) {
    setManualModel(false)
    update({ model: id })
  }

  async function save() {
    if (busy || !dirty || !canSave) return
    setSaveState('saving')
    try {
      const next = await rpc.call('imageSettings.save', {
        enabled: draft.enabled, providerId: draft.providerId, baseUrl, model,
        apiKey: linked ? null : pendingKey || null
      })
      setCurrent(next)
      setDraft(next)
      setAPIKey('')
      setSaveState('saved')
    } catch (error) {
      const detail = error instanceof RpcError && error.reason ? reasonText(error.reason, error.message)
        : error instanceof Error ? error.message : t('ImageGeneration.saveFailed')
      setSaveState({ error: detail })
    }
  }

  const activationMessage = current.enabled === draft.enabled
    ? t(current.enabled ? 'ImageGeneration.activeHelp' : 'ImageGeneration.inactiveHelp')
    : t(draft.enabled ? 'ImageGeneration.enablePending' : 'ImageGeneration.disablePending')
  const skillWarning = current.enabled ? current.integrationError : undefined
  const savedMessage = saveState === 'saved'
    ? t(current.enabled ? 'ImageGeneration.savedEnabled' : 'ImageGeneration.saved')
    : ''
  const modelPicker = (selectOnly = false) => (
    <ChatPicker appearance="model" placement="below" size="field" label={t('ImageGeneration.model')}
      value={selectOnly ? null : model || null} disabled={busy}
      placeholder={t(selectOnly ? 'ImageGeneration.pickFromList' : 'ImageGeneration.pickModel')}
      search={{ label: t('ChatPicker.searchModels'), empty: t('ChatPicker.noMatchingModels') }}
      options={modelChoices} onChange={selectModel}
      footer={selectOnly ? undefined : (close) => <button type="button" role="menuitem" className="menu-item"
        onClick={() => { close(); setManualModel(true) }}>{t('ImageGeneration.manualModel')}</button>} />
  )

  return <form className="image-generation-settings" aria-busy={busy} onSubmit={(event) => { event.preventDefault(); void save() }}>
    <SettingsGroup>
      <div className="image-generation-activation">
        <SettingsRow label={t('ImageGeneration.enabled')} description={activationMessage}
          control={(id) => <Toggle labelId={id} checked={draft.enabled} disabled={busy} onChange={(enabled) => update({ enabled })} />} />
      </div>
    </SettingsGroup>

    <SettingsGroup>
      <div className="image-generation-fields">
        <SettingsRow label={t('ImageGeneration.provider')}
          description={providerProblem ? <span className="image-generation-error">{providerProblem}</span>
            : linked && keyProblem ? <span className="image-generation-error">{keyProblem}</span> : undefined}
          control={() => <div className="image-generation-provider">
            <ChatPicker label={t('ImageGeneration.provider')} value={draft.providerId} placeholder={t('ImageGeneration.custom')}
              options={providersList} size="field" placement="below" disabled={busy} onChange={selectProvider} />
            {(inlineBase || linked && hasKey) && <div className="image-generation-connection">
              {inlineBase && <code className="image-generation-address" title={t('ImageGeneration.baseUrl')}>{bases[0]}</code>}
              {linked && hasKey && <span>{t('ImageGeneration.linkedKey')}</span>}
            </div>}
          </div>} />

        {!inlineBase && (!linked || provider) && <SettingsRow label={t('ImageGeneration.baseUrl')}
          description={addressProblem ? <span className="image-generation-error">{addressProblem}</span> : undefined}
          control={(id) => {
            if (!linked) {
              return <input className="input mono" type="text" inputMode="url" autoComplete="off" spellCheck={false}
                aria-labelledby={id} aria-invalid={Boolean(addressProblem)} value={draft.baseUrl} disabled={busy} maxLength={2048}
                placeholder="https://gateway.example/v1" onChange={(event) => update({ baseUrl: event.currentTarget.value })} />
            }
            return <ChatPicker label={t('ImageGeneration.baseUrl')} value={baseUrl} placeholder={baseUrl || t('ImageGeneration.pickAddress')}
              options={bases.map((address) => ({ value: address, label: address }))} size="field" placement="below" disabled={busy}
              onChange={(address) => update({ baseUrl: address })} />
          }} />}

        {!linked && <SettingsRow label={t('ImageGeneration.apiKey')}
          description={keyProblem ? <span className="image-generation-error">{keyProblem}</span> : keepKey ? t('ImageGeneration.keySaved') : undefined}
          control={(id) => <input className="input mono" type="password" autoComplete="new-password" spellCheck={false}
            aria-labelledby={id} aria-invalid={Boolean(keyProblem)} value={apiKey} disabled={busy} maxLength={4096}
            onChange={(event) => { setAPIKey(event.currentTarget.value); setSaveState('idle') }} />} />}

        <SettingsRow label={t('ImageGeneration.model')}
          description={provider && modelChoices.length === 0 ? t('ImageGeneration.noImageModels')
            : modelProblem ? <span className="image-generation-error">{modelProblem}</span> : undefined}
          control={(id) => showModelInput ? (
            <div className="image-generation-model-input">
              <input className="input mono" type="text" spellCheck={false} autoComplete="off" autoFocus={manualModel}
                aria-labelledby={id} aria-invalid={Boolean(modelProblem)} value={draft.model} disabled={busy} maxLength={200}
                placeholder="gpt-image-2" onChange={(event) => update({ model: event.currentTarget.value })} />
              {modelChoices.length > 0 && <div className="image-generation-model-menu">{modelPicker(true)}</div>}
            </div>
          ) : modelPicker()} />
      </div>

      {skillWarning && <p className="image-generation-warning" role="status"><WarningIcon />{t('ImageGeneration.integrationError', { message: skillWarning })}</p>}

      <div className="image-generation-footer">
        <div id={feedbackId} className="image-generation-feedback" role="status" aria-atomic="true">
          {typeof saveState === 'object' ? <span className="image-generation-error">{saveState.error}</span>
            : busy ? t('ImageGeneration.saving')
              : savedMessage ? <span className="image-generation-saved"><CheckIcon />{savedMessage}</span>
                : dirty ? <span className="image-generation-unsaved">{t('ImageGeneration.unsaved')}</span> : null}
        </div>
        <button type="submit" className="button primary" aria-describedby={feedbackId} disabled={busy || !dirty || !canSave}>
          {t('ImageGeneration.save')}
        </button>
      </div>
    </SettingsGroup>
  </form>
}
