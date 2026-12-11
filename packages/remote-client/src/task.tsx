import { useEffect, useRef, useState } from 'react'
import {
  agentDescriptor, checkCancel, checkMove, checkStart, checkStartMode, MAX_TASK_REPOS,
  type AgentKind, type AgentUsage, type ChatPermissionMode, type Task, type UiLocale
} from '@helico/protocol'
import { Attachment, RichText, type SaveImage } from './content'
import { folderName, type WorkspaceLabels } from './labels'
import { LaunchOptionsFields, QuotaWarning, readLaunchAgents, useLaunchOptions } from './launch'
import { remoteError, type RemoteSession } from './session'

export const taskStatusLabel = { pending: 'pendingTask', running: 'runningTask', review: 'reviewTask', done: 'doneTask', abandoned: 'abandonedTask' } as const

export function TaskDetails({ session, task, tasks, online, canOperate, labels, locale, openChat, saveImage }: {
  session: RemoteSession; task: Task; tasks: ReadonlyMap<string, Task>; online: boolean; canOperate: boolean; labels: WorkspaceLabels;
  locale: UiLocale; openChat: (id: string) => void; saveImage?: SaveImage
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [confirm, setConfirm] = useState<'finish' | 'cancel' | null>(null)
  const [reason, setReason] = useState('')
  const active = useRef(false)
  const actionActive = useRef(false)
  useEffect(() => { active.current = true; return () => { active.current = false } }, [])
  const dependencies = task.dependsOn.flatMap((id) => {
    const dependency = tasks.get(id)
    return dependency ? [dependency] : []
  })
  const wantedMode = task.launch.permissionMode ?? 'plan'
  const mode = checkStartMode(dependencies, wantedMode) ? 'plan' : wantedMode
  const blocker = checkStart(task, dependencies)
  const blockerLabel = blocker === 'missing-repo' ? labels.missingRepo : blocker === 'missing-agent' ? labels.missingAgent
    : blocker === 'planning' ? labels.planning : blocker === 'dependencies-unfinished' ? labels.blocked : null
  const start = (permissionMode: ChatPermissionMode) => session.taskAction('tasks.start', {
    id: task.id, permissionMode, ...(permissionMode === 'bypass' ? { allowBypass: true } : {})
  })
  const act = async (action: 'start' | 'finish' | 'cancel') => {
    if (actionActive.current) return
    actionActive.current = true
    setBusy(true)
    setError(null)
    try {
      if (action === 'start') {
        const started = await start(mode)
        if (active.current && started.conversationId) openChat(started.conversationId)
      } else if (action === 'finish') await session.taskAction('tasks.move', { id: task.id, status: 'done' })
      else await session.taskAction('tasks.cancel', { id: task.id, ...(reason.trim() ? { reason: reason.trim() } : {}) })
      setConfirm(null)
    } catch (failure) { setError(remoteError(failure)) } finally {
      actionActive.current = false
      setBusy(false)
    }
  }
  return <section className="hrw-document" aria-label={task.title}>
    <header className="hrw-detail-header"><h2>{task.title}</h2><p>
      <span className="hrw-status" data-status={task.status}>{labels[taskStatusLabel[task.status]]}</span>
      {task.agent && <> · {agentDescriptor(task.agent, locale).label}</>}
      {task.repos[0] && <> · {folderName(task.repos[0].path)}</>}
    </p></header>
    <div className="hrw-document-body">
      {task.details.trim() && <RichText text={task.details} />}
      {task.images.length > 0 && <div className="hrw-images">{task.images.map((image) => <Attachment key={image.id} session={session} id={image.id}
        name={image.name} online={online} labels={labels} saveImage={saveImage} />)}</div>}
      {task.plan && <details className="hrw-event"><summary>{labels.taskPlan}</summary><RichText text={task.plan.markdown} /></details>}
      {task.abandonReason && <p className="hrw-note">{task.abandonReason}</p>}
      {error && <p className="hrw-note hrw-error" role="alert">{error}</p>}
      {canOperate && blockerLabel && <p className="hrw-muted">{blockerLabel}</p>}
      {(!confirm || !canOperate) && <div className="hrw-actions">
        {canOperate && !blocker && <button type="button" className="hrw-primary" disabled={busy} onClick={() => void act('start')}>
          {mode === 'plan' ? labels.plan : mode === 'readOnly' ? labels.analyze : labels.start}
        </button>}
        {task.conversationId && <button type="button" onClick={() => openChat(task.conversationId!)}>{labels.showChat}</button>}
        {canOperate && !checkMove(task, 'done') && <button type="button" disabled={busy} onClick={() => setConfirm('finish')}>{task.status === 'review' ? labels.accept : labels.finish}</button>}
        {canOperate && !checkCancel(task) && <button type="button" className="hrw-task-cancel" disabled={busy} onClick={() => setConfirm('cancel')}>{labels.cancel}</button>}
      </div>}
      {canOperate && confirm && <form className="hrw-confirm" onSubmit={(event) => { event.preventDefault(); void act(confirm) }}>
        <strong>{confirm === 'finish' ? labels.finishConfirm : labels.cancelConfirm}</strong>
        {confirm === 'cancel' && <label>{labels.cancelReason}<input maxLength={500} value={reason} onChange={(event) => setReason(event.currentTarget.value)} /></label>}
        <div className="hrw-actions">
          <button type="button" disabled={busy} onClick={() => setConfirm(null)}>{labels.back}</button>
          <button type="submit" className={confirm === 'cancel' ? 'hrw-danger' : 'hrw-primary'} disabled={busy}>{labels.confirm}</button>
        </div>
      </form>}
    </div>
  </section>
}

export function CreationForm({ session, kind, enabled, usage, labels, locale, onCreate, enabledAgentsOnly }: {
  session: RemoteSession; kind: 'chat' | 'task'; enabled: boolean; usage: ReadonlyMap<string, AgentUsage>;
  labels: WorkspaceLabels; locale: UiLocale; onCreate: (id: string, unsent?: string, error?: string) => void; enabledAgentsOnly?: boolean
}) {
  const [choices, setChoices] = useState<{ projects: string[]; agents: AgentKind[] } | null>(null)
  const [title, setTitle] = useState('')
  const [details, setDetails] = useState('')
  const [agent, setAgent] = useState<AgentKind | null>(null)
  const [project, setProject] = useState<string | null>(null)
  const [extras, setExtras] = useState<string[]>([])
  const [worktree, setWorktree] = useState(false)
  const [firstMessage, setFirstMessage] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const form = useRef<HTMLFormElement>(null)
  const actionActive = useRef(false)
  const upgradeMessage = enabledAgentsOnly ? labels.enabledAgentsUpgrade : undefined

  useEffect(() => {
    if (!enabled) return
    let active = true
    setChoices(null)
    setError(null)
    void Promise.all([session.call('projects.recent', {}), readLaunchAgents(session, upgradeMessage)]).then(([projects, agents]) => {
      if (!active) return
      setChoices({ projects: [...new Set(projects)], agents })
    }, (failure) => { if (active) setError(remoteError(failure)) })
    return () => { active = false }
  }, [session, attempt, enabled, upgradeMessage])

  const selectedAgent = agent && choices?.agents.includes(agent) ? agent : choices?.agents[0] ?? null
  const primary = project !== null && (project === '' || choices?.projects.includes(project)) ? project : choices?.projects[0] ?? ''
  const paths = primary ? [primary, ...extras.filter((path) => path !== primary && choices?.projects.includes(path))].slice(0, MAX_TASK_REPOS) : []
  const launch = useLaunchOptions(session, kind === 'chat' ? selectedAgent : null, enabled)
  const projectNames = choices?.projects.map(folderName) ?? []
  const disabled = !enabled || busy
  const canSubmit = !disabled && !!selectedAgent && (kind === 'chat' ? !!launch?.mode && !launch.loading : !!primary && !!title.trim())
  const submit = async () => {
    if (!canSubmit || !selectedAgent || actionActive.current) return
    actionActive.current = true
    setBusy(true)
    setError(null)
    try {
      if (upgradeMessage !== undefined) {
        const latest = await readLaunchAgents(session, upgradeMessage).catch((failure) => {
          setChoices(null)
          throw failure
        })
        if (!form.current) return
        setChoices((current) => current && { ...current, agents: latest })
        if (!latest.includes(selectedAgent)) {
          setError(latest.length ? labels.enabledAgentsChanged : labels.noEnabledAgents)
          return
        }
      }
      if (kind === 'task') {
        const created = await session.taskAction('tasks.create', { title: title.trim(), details, agent: selectedAgent, repos: paths })
        if (form.current) onCreate(created.id)
        return
      }
      if (worktree && paths.length) {
        const checks = await Promise.all(paths.map((path) => session.call('projects.branches', { path })))
        if (checks.some((check) => !check.git)) throw new Error(labels.worktreeNeedsGit)
        if (!form.current) return
      }
      const created = await session.createConversation({
        agent: selectedAgent, projectPaths: paths, permissionMode: launch?.mode, deferStart: true,
        ...(launch?.modelId ? { model: launch.modelId } : {}), ...(launch?.effort ? { effort: launch.effort } : {}),
        ...(launch?.mode === 'bypass' ? { allowBypass: true } : {}), ...(worktree && paths.length ? { worktree: true } : {})
      })
      let unsent = firstMessage.trim()
      let sendError: string | undefined
      if (unsent && form.current) {
        try {
          if (await session.send({ id: created.id, text: unsent }) || session.getSnapshot().deliveries.has(created.id)) unsent = ''
        } catch (failure) {
          sendError = remoteError(failure)
        }
      }
      onCreate(created.id, unsent, sendError)
    } catch (failure) { setError(remoteError(failure)) } finally {
      actionActive.current = false
      setBusy(false)
    }
  }

  return <section className="hrw-document">
    <header className="hrw-detail-header"><h2>{kind === 'chat' ? labels.newChat : labels.newTask}</h2></header>
    <form className="hrw-document-body hrw-form" ref={form} onSubmit={(event) => { event.preventDefault(); void submit() }}>
      {!enabled && <p className="hrw-muted">{labels.permissionsChanged}</p>}
      {error && <div className="hrw-note hrw-error" role="alert">{error}{!choices && <button type="button" disabled={disabled} onClick={() => { setError(null); setAttempt((current) => current + 1) }}>{labels.retry}</button>}</div>}
      {enabled && !choices && !error && <p role="status">{labels.loading}</p>}
      {choices && <>
        {kind === 'task' ? <>
          <label>{labels.taskTitle}<input autoFocus required maxLength={200} value={title} disabled={disabled} onChange={(event) => setTitle(event.currentTarget.value)} /></label>
          <label>{labels.taskDetails}<textarea rows={5} maxLength={100000} value={details} disabled={disabled} onChange={(event) => setDetails(event.currentTarget.value)} /></label>
        </> : <label>{labels.firstMessage}<textarea rows={3} maxLength={100000} value={firstMessage} disabled={disabled}
          onChange={(event) => setFirstMessage(event.currentTarget.value)} /></label>}
        {choices.agents.length === 0 ? <p className="hrw-muted">{enabledAgentsOnly ? labels.noEnabledAgents : labels.noAgent}</p> : <label>{labels.agent}
          <select value={selectedAgent ?? ''} disabled={disabled} onChange={(event) => setAgent(choices.agents.find((choice) => choice === event.currentTarget.value) ?? null)}>
            {choices.agents.map((entry) => <option key={entry} value={entry}>{agentDescriptor(entry, locale).label}</option>)}
          </select>
        </label>}
        {kind === 'task' && !choices.projects.length ? <p className="hrw-muted">{labels.noRecentProjects}</p> : <label>{labels.primary}
          <select value={primary} disabled={disabled} onChange={(event) => {
            const picked = event.currentTarget.value
            setProject(picked)
            setExtras((current) => picked ? current.filter((entry) => entry !== picked) : [])
            if (!picked) setWorktree(false)
          }}>
            {kind === 'chat' && <option value="">{labels.noProject}</option>}
            {choices.projects.map((path) => {
              const name = folderName(path)
              const duplicate = projectNames.indexOf(name) !== projectNames.lastIndexOf(name)
              return <option key={path} value={path} title={path}>{duplicate ? path : name}</option>
            })}
          </select>
        </label>}
        {primary && choices.projects.length > 1 && <details className="hrw-event"><summary>{labels.projects}</summary>
          {choices.projects.filter((path) => path !== primary).map((path) => <label className="hrw-question-option" key={path}>
            <input type="checkbox" checked={paths.includes(path)} disabled={disabled || (!paths.includes(path) && paths.length >= MAX_TASK_REPOS)} onChange={(event) => {
              const checked = event.currentTarget.checked
              setExtras((current) => checked ? [...current, path] : current.filter((entry) => entry !== path))
            }} />{path}
          </label>)}
        </details>}
        {kind === 'chat' && primary && <label className="hrw-question-option">
          <input type="checkbox" checked={worktree} disabled={disabled} onChange={(event) => setWorktree(event.currentTarget.checked)} />{labels.worktree}
        </label>}
        {selectedAgent && launch && <LaunchOptionsFields agent={selectedAgent} options={launch} labels={labels} locale={locale} disabled={disabled || launch.loading} />}
        {kind === 'chat' && enabled && selectedAgent && launch && <QuotaWarning usage={usage} agent={selectedAgent} model={launch.model} labels={labels} locale={locale} />}
        <div className="hrw-actions"><button type="submit" className="hrw-primary" disabled={!canSubmit}>
          {busy ? labels.loading : kind === 'chat' && firstMessage.trim() ? labels.send : labels.new}
        </button></div>
      </>}
    </form>
  </section>
}
