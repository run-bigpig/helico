import { useCallback, useState } from 'react'
import { checkAddDiscussionMember, checkRemoveDiscussionMember, MAX_DISCUSSION_MEMBERS, type Discussion, type DiscussionMember } from '@helico/protocol'
import { askConfirm } from '../confirm-dialog'
import { MEMBER_STATUS_LABEL, removeDiscussionMember } from '../discussions'
import { localized, t } from '../i18n'
import { openMember } from './AgentRequests'
import { DiscussionMemberForm } from './DiscussionMemberForm'
import { AgentIcon, CloseIcon, PersonIcon, PlusIcon } from './icons'
import { Popover } from './Popover'
import { Spinner } from './Spinner'

const LEAVE_BLOCKER: Record<'too-few' | 'chair' | 'busy' | 'format', string> = localized(() => ({
  format: t('DiscussionView.aReviewKeepsItsMembers'),
  'too-few': t('DiscussionView.atLeast2MembersMustRemain'),
  chair: t('DiscussionView.theChairMustStayToWriteTheSummary'),
  busy: t('DiscussionView.theyAreStillSpeakingWaitUntilTheyFinish')
}))

// Takes a member out once the user agrees; what it said stays.
async function leave(discussion: Discussion, member: DiscussionMember): Promise<void> {
  if (await askConfirm({ message: t('DiscussionView.removeFromTheDiscussionTheirPostsWillBe', { value1: member.name }), confirm: t('ConfirmDialog.removeMember') })) await removeDiscussionMember(discussion.id, member.id)
}

function MemberRow({ member, chair, seat, onMention, leaveBlocker, onLeave, onOpen }: {
  member: DiscussionMember
  chair: boolean
  // What a review calls it, author or reviewer, where the chair label would be.
  seat: string | null
  // Null where nothing can be said to it: the group is archived.
  onMention: (() => void) | null
  onOpen: () => void
  // Why it cannot leave now; leaving is offered only where the core takes it.
  leaveBlocker: string | null
  onLeave: (() => void) | null
}) {
  const status = member.reconnectingPostId ? t('DiscussionView.reconnectingMember') : MEMBER_STATUS_LABEL[member.status]
  return (
    <li className="discussion-member" data-status={member.status}>
      <button
        type="button"
        className="discussion-member-open"
        data-tooltip={t('DiscussionView.clickToViewToolCallsAndApprovalRequests', { value1: member.role ? t('DiscussionView.position', { value1: member.role }) : '' })}
        onClick={onOpen}
      >
        <span className="discussion-member-mark"><AgentIcon agent={member.agent} /></span>
        <span className="discussion-member-info">
          <span className="discussion-member-name" title={member.name}>{member.name}</span>
          {member.role && <span className="discussion-member-role" title={member.role}>{member.role}</span>}
        </span>
        {seat ? <span className="discussion-member-chair" data-seat={chair ? 'lead' : undefined}>{seat}</span> : chair && <span className="discussion-member-chair">{t('DiscussionView.chair')}</span>}
        {member.status !== 'idle' && <span className="discussion-member-status">
          {member.status === 'working' && <Spinner />}
          {status}
        </span>}
      </button>
      {onMention && <button type="button" className="icon-button discussion-member-mention" aria-label={`@${member.name}`} data-tooltip={t('DiscussionView.askOnlyThem')} onClick={onMention}>@</button>}
      {onLeave && (
        <button
          type="button"
          className="icon-button discussion-member-leave"
          aria-label={t('DiscussionView.remove', { value1: member.name })}
          aria-disabled={leaveBlocker !== null}
          data-tooltip={leaveBlocker ?? t('DiscussionView.removeFromDiscussion')}
          onClick={() => { if (!leaveBlocker) onLeave() }}
        >
          <CloseIcon />
        </button>
      )}
    </li>
  )
}

export function DiscussionMembersMenu({ discussion, editable, archived, mention }: {
  discussion: Discussion
  editable: boolean
  archived: boolean
  mention: (member: DiscussionMember) => void
}) {
  const [open, setOpen] = useState(false)
  const [adding, setAdding] = useState(false)
  const close = useCallback(() => { setOpen(false); setAdding(false) }, [])
  const full = checkAddDiscussionMember(discussion) !== null
  const label = t('DiscussionMeeting.memberCount', { count: discussion.members.length + 1 })
  return <span className="menu-anchor">
    <button className="button group-chat-members-button" type="button" aria-label={label} data-tooltip={label}
      aria-haspopup="dialog" aria-expanded={open} onClick={() => { if (open) close(); else setOpen(true) }}>
      <span className="group-chat-member-icons" aria-hidden="true">
        {discussion.members.slice(0, 3).map((member) => <span key={member.id}><AgentIcon agent={member.agent} /></span>)}
      </span>
      {discussion.members.length + 1}
    </button>
    {open && <Popover label={label} onClose={close} align="end">
      <div className="group-chat-members-menu">
        {adding && editable
          ? <DiscussionMemberForm discussion={discussion} onDone={() => setAdding(false)} />
          : <>
            <div className="group-chat-menu-heading">
              <strong>{label}</strong>
              {editable && <button type="button" className="button ghost group-chat-add-member" disabled={full}
                title={full ? t('DiscussionMemberForm.upToMembers', { MAX_DISCUSSION_MEMBERS }) : undefined}
                onClick={() => setAdding(true)}><PlusIcon />{t('DiscussionDraft.addMember')}</button>}
            </div>
            <ul className="discussion-members" aria-label={t('DiscussionDraft.members')}>
              {discussion.members.map((member) => {
                const chair = member.id === discussion.chairId
                const blocked = checkRemoveDiscussionMember(discussion, member.id)
                const seat = discussion.format === 'review' ? t(chair ? 'DiscussionView.author' : 'DiscussionView.reviewer')
                  : discussion.format === 'research' ? t(chair ? 'DiscussionView.chair' : 'DiscussionView.researcher') : null
                return <MemberRow key={member.id} member={member} chair={chair} seat={seat}
                  onOpen={() => { close(); void openMember(member) }}
                  onMention={archived ? null : () => { close(); mention(member) }}
                  leaveBlocker={blocked === null || blocked === 'full' ? null : LEAVE_BLOCKER[blocked]}
                  onLeave={editable ? () => void leave(discussion, member) : null} />
              })}
              <li className="discussion-member group-chat-member-self">
                <span className="discussion-member-mark"><PersonIcon /></span>{t('DiscussionMeeting.user')}
              </li>
            </ul>
          </>}
      </div>
    </Popover>}
  </span>
}
