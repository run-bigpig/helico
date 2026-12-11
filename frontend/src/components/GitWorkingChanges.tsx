import { useLayoutEffect, useRef, useState, useSyncExternalStore, type ReactNode } from 'react'
import type { GitStatus, GitTarget, GitWorkingFile } from '@helico/protocol'
import { isDarkTheme, onThemeChange } from '../appearance'
import { useCore } from '../core-store'
import { localized, t } from '../i18n'
import { FileTypeIcon } from './FileTypeIcon'
import { FileDiffView } from './Inspector'
import { CheckIcon, ChevronRightIcon, FileChangesIcon, MinusIcon, PlusIcon } from './icons'

type DiffSelection = { path: string; staged: boolean }

const FILE_STATUS: Record<string, string> = localized(() => ({
  A: t('Inspector.added'), M: t('Inspector.modified'), D: t('GitPage.deleted'), R: t('GitPage.renamed'),
  C: t('GitPage.copied'), T: t('GitPage.typeChanged'), '?': t('Inspector.newFile'),
}))

export function GitWorkingChanges({ target, status, refreshKey, hidden, disabled, compose, changeIndex }: {
  target: GitTarget
  status: GitStatus
  refreshKey: string
  hidden: boolean
  disabled: boolean
  compose: ReactNode
  changeIndex: (path: string, stage: boolean) => void
}) {
  const rpc = useCore((s) => s.rpc)
  const dark = useSyncExternalStore(onThemeChange, isDarkTheme, () => false)
  const [picked, setPicked] = useState<DiffSelection | null>(null)
  const returnFocus = useRef<HTMLButtonElement>(null)
  const navigation = useRef<HTMLDivElement>(null)
  const preview = useRef<HTMLDivElement>(null)
  const files = (status.files ?? []).filter((file) => !status.conflicts.includes(file.path))
  const staged = files.filter((file) => file.index !== '.')
  const unstaged = files.filter((file) => file.tree !== '.')
  const group = picked?.staged ? staged : unstaged
  const otherGroup = picked?.staged ? unstaged : staged
  const selected = picked && (group.some((file) => file.path === picked.path) ? picked
    : otherGroup.some((file) => file.path === picked.path) ? { path: picked.path, staged: !picked.staged } : null)

  // Moving to a file in a narrow panel replaces the list. In a split view, keep focus on the row.
  useLayoutEffect(() => {
    if (picked && !hidden && !navigation.current?.getClientRects().length) {
      preview.current?.querySelector<HTMLButtonElement>('.file-diff-back')?.focus()
    }
  }, [picked, hidden])

  const back = () => {
    setPicked(null)
    requestAnimationFrame(() => {
      if (returnFocus.current?.isConnected) returnFocus.current.focus()
      else navigation.current?.focus()
    })
  }
  const renderGroup = (entries: GitWorkingFile[], staged: boolean) => <details className="git-working-group" open>
    <summary>
      <ChevronRightIcon />
      <span>{t(staged ? 'GitPage.stagedChanges' : 'GitPage.unstagedChanges')}</span>
      <span className="git-group-count">{entries.length}</span>
    </summary>
    <ul className="git-working-files">
      {entries.map((file) => {
        const slash = file.path.lastIndexOf('/')
        const code = staged ? file.index : file.tree
        const active = selected?.path === file.path && selected.staged === staged
        const action = t(staged ? 'GitPage.unstage' : 'GitPage.stage')
        return <li key={file.path} className="git-working-file" data-selected={active || undefined}>
          <button type="button" className="git-working-file-pick" aria-pressed={active}
            title={file.oldPath ? `${file.oldPath} → ${file.path}` : file.path}
            onClick={(event) => { returnFocus.current = event.currentTarget; setPicked({ path: file.path, staged }) }}>
            <FileTypeIcon path={file.path} dark={dark} />
            <span className="git-working-file-name">{file.path.slice(slash + 1)}</span>
            {slash >= 0 && <span className="git-working-folder">{file.path.slice(0, slash)}</span>}
            <span className="git-file-status" data-code={code} aria-label={FILE_STATUS[code] ?? code} title={FILE_STATUS[code]}>{code === '?' ? 'U' : code}</span>
          </button>
          <button type="button" className="tool-button git-index-action" aria-label={`${action} ${file.path}`} data-tooltip={action} disabled={disabled}
            onClick={() => changeIndex(file.path, !staged)}>{staged ? <MinusIcon /> : <PlusIcon />}</button>
        </li>
      })}
    </ul>
  </details>

  const clean = !files.length && !status.conflicts.length
  return <div className="git-working-layout" hidden={hidden} data-file-open={selected ? '' : undefined}>
    <div className="git-working-navigation" ref={navigation} tabIndex={-1}>
      {compose}
      <div className="git-working-groups">
        {staged.length > 0 && renderGroup(staged, true)}
        {unstaged.length > 0 && renderGroup(unstaged, false)}
        {clean && <p className="git-working-clean"><CheckIcon />{t('GitPage.noWorkingChanges')}</p>}
      </div>
    </div>
    <div className="git-working-preview" ref={preview}>
      {selected && rpc
        ? <FileDiffView file={selected.path} scope={t(selected.staged ? 'GitPage.stagedChanges' : 'GitPage.unstagedChanges')}
          splitLabels={selected.staged ? [t('GitPage.lastCommit'), t('GitPage.index')] : [t('GitPage.index'), t('GitPage.workingTree')]}
          loadKey={`${refreshKey}:${selected.staged}:${selected.path}`}
          load={() => rpc.call('git.workingDiff', { ...target, file: selected.path, staged: selected.staged })} onBack={back} />
        : !clean && files.length > 0 && <p className="git-working-placeholder"><FileChangesIcon />{t('GitPage.selectDiff')}</p>}
    </div>
  </div>
}
