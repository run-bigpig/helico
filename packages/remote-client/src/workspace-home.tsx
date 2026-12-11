import { useState, type Dispatch, type SetStateAction } from 'react'
import { agentDescriptor, MAX_CHAT_IMAGES, type AgentKind, type RpcParams, type UiLocale } from '@helico/protocol'
import { cameraIconPath, sendIconPath } from '../../../shared/composer-icons'
import { ComposerIcon, type Draft } from './chat'
import { Attachment, type SaveImage } from './content'
import type { WorkspaceLabels } from './labels'
import { useLaunchOptions } from './launch'
import { remoteError, type RemoteSession } from './session'

export type HomeChatChoice = Pick<RpcParams<'conversations.create'>, 'agent' | 'model' | 'permissionMode'> & { explicitAgent: boolean }

export function WorkspaceHome({ title, slogan, brandImage, labels, session, connected, enabled, locale, draft, setDraft, pickImage, saveImage,
  agents, onRetryAgents, onSend, sending, sendError }: {
  title: string; slogan: string; brandImage: string; labels: WorkspaceLabels; session: RemoteSession; connected: boolean; enabled: boolean; locale: UiLocale
  draft: Draft; setDraft: Dispatch<SetStateAction<Draft>>; pickImage?: () => Promise<File | null>; saveImage?: SaveImage
  agents: AgentKind[] | null; onRetryAgents: () => void; onSend: (choice: HomeChatChoice) => Promise<void>; sending: boolean; sendError: string | null
}) {
  const [picking, setPicking] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [pickedAgent, setPickedAgent] = useState<AgentKind | null>(null)
  const agent = pickedAgent && agents?.includes(pickedAgent) ? pickedAgent : agents?.[0] ?? null
  const launch = useLaunchOptions(session, agent, enabled)
  const ready = enabled && !sending
  const hasContent = !!draft.text.trim() || draft.images.length > 0
  const canSend = ready && !picking && !!agent && !!launch && !launch.loading && hasContent
  async function attach() {
    if (picking || sending || !enabled || !pickImage || draft.images.length >= MAX_CHAT_IMAGES) return
    setPicking(true)
    setError(null)
    try {
      const file = await pickImage()
      if (!file) return
      const { id } = await session.uploadImage(file)
      setDraft((latest) => latest.images.length >= MAX_CHAT_IMAGES || latest.images.some((image) => image.id === id)
        ? latest : { ...latest, images: [...latest.images, { id }] })
    } catch (failure) {
      setError(remoteError(failure))
    } finally {
      setPicking(false)
    }
  }

  return <div className="hrw-home">
    <div className="mobile-brand-home">
      <img src={brandImage} alt="" width="64" height="64" />
      <h2>{title}</h2>
      <p>{slogan}</p>
    </div>
    <form className="hrw-composer hrw-start-composer" onSubmit={(event) => {
      event.preventDefault()
      if (canSend) {
        setError(null)
        void onSend({ agent, explicitAgent: agent === pickedAgent, ...(launch.mode ? { permissionMode: launch.mode } : {}),
          ...(launch.modelId ? { model: launch.modelId } : {}) })
      }
    }}>
      {(error || sendError) && <div className="hrw-note hrw-error" role="alert">
        <span>{error || sendError}</span>
        {enabled && agents === null && sendError && <button type="button" onClick={onRetryAgents}>{labels.retry}</button>}
      </div>}
      {ready && agents?.length === 0 && !sendError && <p className="hrw-note" role="status">{labels.noEnabledAgents}</p>}
      {sending && <p className="hrw-note" role="status">{labels.startingChat}</p>}
      <div className="hrw-compose-card">
        {draft.images.length > 0 && <div className="hrw-images">
          {draft.images.map(({ id }) => <div key={id}>
            <Attachment session={session} id={id} online={connected} labels={labels} saveImage={saveImage} />
            <button type="button" disabled={picking || sending} onClick={() => setDraft((latest) => ({ ...latest, images: latest.images.filter((image) => image.id !== id) }))}>{labels.removeImage}</button>
          </div>)}
        </div>}
        <textarea rows={3} aria-label={labels.typeMessage} maxLength={100000} value={draft.text} disabled={!enabled || sending}
          placeholder={enabled ? labels.typeMessage : connected ? labels.view : labels.offline}
          onChange={(event) => { const text = event.currentTarget.value; setDraft((latest) => ({ ...latest, text })) }} />
        <div className="hrw-compose-actions">
          {pickImage && <button type="button" className="hrw-compose-attach" aria-label={labels.addImage} aria-haspopup="dialog"
            disabled={!enabled || picking || sending || draft.images.length >= MAX_CHAT_IMAGES} onClick={() => void attach()}><ComposerIcon path={cameraIconPath} /></button>}
          <div className="hrw-home-pickers">
            <div>
              <select aria-label={labels.agent} value={agent ?? ''} disabled={!ready || !agents?.length}
                onChange={(event) => setPickedAgent(agents?.find((item) => item === event.currentTarget.value) ?? null)}>
                {!agent && <option value="">{ready && agents === null && !sendError ? labels.loading : labels.agent}</option>}
                {agents?.map((item) => <option key={item} value={item}>{agentDescriptor(item, locale).label}</option>)}
              </select>
            </div>
            <div>
              <select aria-label={labels.model} value={launch?.modelId ?? ''} disabled={!ready || !launch?.models.length || launch.loading}
                onChange={(event) => launch?.pick({ model: event.currentTarget.value || undefined })}>
                <option value="">{launch?.loading ? labels.loading : labels.defaultModel}</option>
                {launch?.models.map((model) => <option key={model.id} value={model.id}>{model.label}</option>)}
              </select>
            </div>
          </div>
          <button type="submit" className="hrw-primary hrw-compose-send" aria-label={labels.send} disabled={!canSend}>
            <ComposerIcon path={sendIconPath} />
          </button>
        </div>
      </div>
    </form>
  </div>
}
