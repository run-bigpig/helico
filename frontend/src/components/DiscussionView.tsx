import { sendsMessage, useShortcutHint } from '../keyboard-shortcuts'
import { localized, t, tr } from '../i18n'
import { useChatTypeface } from '../chat-typeface'
import { Fragment, useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { checkDiscussionAction, checkDiscussionMention, checkEditDiscussionProjects, checkNewDiscussionTopic, currentTopic, MAX_DETAILS_LENGTH, memberLetter, researchRound, researchSteps, reviewRound, reviewSteps, stepwise, type ReviewStep, type Discussion, type DiscussionAction, type DiscussionMember, type DiscussionPost } from '@helico/protocol'
import { openDiscussionDraft, openDiscussionDraftWith, openOverview, perform, selectDiscussion, selectTask, useCore, useDiscussionFormatsSupported, useDiscussionMembersSupported, useDiscussionProjectsSupported, useDiscussionTopicsSupported } from '../core-store'
import { archiveDiscussion, controlDiscussion, discussionProgress, EVERYONE, loadDiscussionPosts, newDiscussionTopic, setDiscussionProjects, mentionedMembers, postToDiscussion, renameDiscussion, useDiscussionPosts } from '../discussions'
import { agentLabel, messageTime, reasonText } from '../labels'
import { setPreference, usePreferences } from '../preferences'
import { ChatMarkdown } from './ChatMarkdown'
import { DiscussionDot } from './DiscussionActions'
import { DiscussionRequests } from './AgentRequests'
import { AgentIcon, CloseIcon, EnterIcon, MoreIcon, PlayIcon, SearchIcon, StopIcon } from './icons'
import { ProjectPicker, projectNames } from './ProjectPicker'
import { Spinner } from './Spinner'
import { TitleEditor } from './TitleEditor'
import { useDiscussionMentionMenu } from './DiscussionMentions'
import { DiscussionMembersMenu } from './DiscussionMembersMenu'
import { Popover } from './Popover'
import { ArchivedBar } from './ArchivedBar'
import { CopyButton } from './CopyButton'
import { ChatFind, useChatFindState } from './ChatFind'
import { ChatAddMenu } from './ChatImages'
import { DiscussionAttachments, DiscussionMediaStrip, useDiscussionAttachments } from './DiscussionAttachments'
import { DiscussionMeetingDetails, DiscussionPostNavigation, QuoteDiscussionPost, RelatedDiscussionPost, discussionSpeakerName, downloadDiscussionMinutes } from './DiscussionMeetingDetails'

import './discussion-chat.css'

const ACTIONS: Array<{ action: DiscussionAction; label: string; hint: string }> = localized(() => ([
  { action: 'pause', label: t('DiscussionView.pause'), hint: t('DiscussionView.pauseAfterThisRoundFinishes') },
  { action: 'resume', label: t('DiscussionView.continue'), hint: t('DiscussionView.resumeTheDiscussionFromWhereItStopped') },
  { action: 'nextRound', label: t('DiscussionView.anotherRound'), hint: t('DiscussionView.reviewEachOtherSViewsAgainThenSummarize') },
  { action: 'conclude', label: t('DiscussionView.summarizeNow'), hint: t('DiscussionView.askTheChairToSummarizeAfterThisRound') },
  { action: 'stop', label: t('DiscussionView.stop'), hint: t('DiscussionView.interruptCurrentSpeakersAndPause') }
]))

// A review's own words for the same actions: one more revision, and the latest draft as final.
const REVIEW_ACTIONS: Partial<Record<DiscussionAction, { label: string; hint: string }>> = localized(() => ({
  nextRound: { label: t('DiscussionView.reviseAgain'), hint: t('DiscussionView.reviseAgainHint') },
  conclude: { label: t('DiscussionView.finishWithWhatIsThere'), hint: t('DiscussionView.finishWithWhatIsThereHint') }
}))

// Research's: the report now, with the findings in.
const RESEARCH_ACTIONS: Partial<Record<DiscussionAction, { label: string; hint: string }>> = localized(() => ({
  conclude: { label: t('DiscussionView.reportNow'), hint: t('DiscussionView.reportNowHint') }
}))

const RESEARCH_STAGE: Record<'split' | 'research' | 'report', string> = localized(() => ({
  split: t('DiscussionView.researchSplit'),
  research: t('DiscussionView.researchResearch'),
  report: t('DiscussionView.researchReport')
}))

const STAGE_LABEL: Record<'draft' | 'review' | 'revise' | 'final', (version: number) => string> = localized(() => ({
  draft: (version: number) => t('DiscussionView.stageDraft', { version }),
  review: (version: number) => t('DiscussionView.stageReview', { version }),
  revise: (version: number) => t('DiscussionView.stageRevise', { version }),
  final: (version: number) => t('DiscussionView.stageFinal', { version })
}))

const KIND_LABEL: Partial<Record<DiscussionPost['kind'], string>> = localized(() => ({ reply: t('DiscussionView.answerToYou'), recap: t('DiscussionMeeting.recapPost') }))


// What a summary sums up: the topic it closes, and in how many of that topic's rounds.
type Topic = { text: string; rounds: number }

// The summary as a task's details, for the conclusion to be carried out.
async function taskFromSummary(discussion: Discussion, topic: string, summary: DiscussionPost): Promise<void> {
  const details = [t('DiscussionView.conclusionsFromGroupChat', { value1: discussion.title }), '', t('DiscussionView.discussionTopic'), topic, '', summary.text].join('\n').slice(0, MAX_DETAILS_LENGTH)
  const task = await perform((rpc) => rpc.call('tasks.create', { title: discussion.title, details, repos: discussion.projectPaths }))
  if (task) selectTask(task.id)
}

// A member's answer to the user as a task's details: what was asked, and what it answered. Named
// after the question, as the task is what it asked for.
async function taskFromReply(discussion: Discussion, member: DiscussionMember | undefined, question: DiscussionPost | undefined, reply: DiscussionPost): Promise<void> {
  const asked = question?.text.replace(/@\S+/g, '').trim() ?? ''
  const name = member?.name ?? t('DiscussionDraft.members')
  const title = (asked.split('\n').find((line) => line.trim()) ?? discussion.title).trim().slice(0, 80) || discussion.title
  const details = [t('DiscussionView.sAnswerToYouInGroupChat', { value1: discussion.title, name: name }), ...(asked ? ['', t('DiscussionView.yourQuestion'), asked] : []), '', t('DiscussionView.sAnswer', { name: name }), reply.text]
    .join('\n').slice(0, MAX_DETAILS_LENGTH)
  const task = await perform((rpc) => rpc.call('tasks.create', { title, details, repos: discussion.projectPaths }))
  if (task) selectTask(task.id)
}

// A member's face: its agent's mark, and its letter (A, B…) to tell two on the same agent apart.
function MemberFace({ member, letter }: { member: DiscussionMember | undefined; letter: string | null }) {
  return (
    <span className="discussion-face" aria-hidden="true">
      {member && <AgentIcon agent={member.agent} />}
      {letter && <span className="discussion-face-letter">{letter}</span>}
    </span>
  )
}

// chair: what to call the chair here, author in a review; null for anyone else.
function PostHead({ post, member, chair, left }: { post: DiscussionPost; member: DiscussionMember | undefined; chair: string | null; left: boolean }) {
  return (
    <div className="discussion-msg-head">
      <span className="discussion-msg-name">{member ? member.name : t('DiscussionView.removedMember')}</span>
      {left && <span className="discussion-tag">{t('DiscussionView.left')}</span>}
      {chair && <span className="discussion-tag" data-chair="">{chair}</span>}
      {post.stage === 'split' || post.stage === 'research' ? <span className="discussion-tag">{RESEARCH_STAGE[post.stage]}</span>
        : post.stage && post.stage !== 'final' ? <span className="discussion-tag">{STAGE_LABEL[post.stage](post.version ?? 1)}</span>
        : KIND_LABEL[post.kind] && <span className="discussion-tag">{KIND_LABEL[post.kind]}</span>}
      {member?.model && <span>{member.model}</span>}
      <span className="discussion-msg-time">{messageTime(post.createdAt)}</span>
    </div>
  )
}

// The user's words with the members it names standing out, as a chat app marks an @.
function MentionedText({ text, names }: { text: string; names: readonly string[] }) {
  const tags = [EVERYONE, ...names].map((name) => `@${name}`).sort((a, b) => b.length - a.length)
  const pattern = new RegExp(`(${tags.map((tag) => tag.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|')})`)
  return <>{text.split(pattern).map((part, index) => (tags.includes(part) ? <span key={index} className="discussion-at">{part}</span> : part))}</>
}

function UserPost({ text, names = [], markdown = false, post, openingMedia }: {
  text: string; names?: readonly string[]; markdown?: boolean; post?: DiscussionPost; openingMedia?: DiscussionPost['media']
}) {
  const media = post?.media ?? openingMedia
  const hasMedia = Boolean(media?.materials?.length || media?.images?.length)
  return (
    <div className="discussion-msg" data-mine="" data-discussion-post={post?.id} tabIndex={post ? -1 : undefined}>
      <span className="discussion-face discussion-face-me" aria-hidden="true">{t('DiscussionView.me')}</span>
      <div className="discussion-msg-body">
        {post?.replyTo && <RelatedDiscussionPost id={post.replyTo} />}
        {(text || !hasMedia) && <div className="discussion-bubble">{markdown ? <ChatMarkdown text={text} /> : <MentionedText text={text} names={names} />}</div>}
        {hasMedia && <div className="discussion-message-media" data-opening={openingMedia ? '' : undefined}>
          <DiscussionMediaStrip files={media?.materials} images={media?.images} />
        </div>}
        <PostActions text={text} id={post?.id} />
      </div>
    </div>
  )
}

// A post that failed: the reason as the app words it, and what the agent said, where core kept it.
function FailedPost({ error }: { error: string | null }) {
  const [reason = '', ...said] = (error ?? '').split('\n')
  const detail = said.join('\n').trim()
  return (
    <div className="discussion-post-failed">
      <p>{tr('DiscussionView.couldNotPostThisTime', { value1: reasonText(reason, reason || t('DiscussionView.unknownReason')) })}</p>
      {detail && <p className="discussion-post-failed-detail">{detail}</p>}
    </div>
  )
}

function PendingPost({ member, postId }: { member: DiscussionMember | undefined; postId: string }) {
  if (member?.status === 'awaiting') {
    return <span className="discussion-typing">{t('DiscussionView.awaitingBelow')}</span>
  }
  if (member?.reconnectingPostId === postId) {
    return <span className="discussion-typing" role="status">{t('DiscussionView.reconnecting')}</span>
  }
  return <span className="discussion-typing" role="status">{tr('DiscussionView.thinking', { value1: <i />, value2: <i />, value3: <i /> })}</span>
}

// One post, as a chat app lays a group out: a member's on the left, its face beside a bubble under
// its name; the user's on the right; helico's own notes in the middle; the summary as a card.
function Post({ post, discussion, topic, question }: { post: DiscussionPost; discussion: Discussion; topic: Topic; question?: DiscussionPost }) {
  if (post.kind === 'notice') return <p className="discussion-system">{post.text}</p>
  if (post.kind === 'user') {
    return <UserPost text={post.text} post={post} names={discussion.members.map((member) => member.name)} />
  }
  // A member that has left still answers for what it said, under its name and letter.
  const current = discussion.members.find((each) => each.id === post.memberId)
  const member = current ?? discussion.formerMembers.find((each) => each.id === post.memberId)
  const summary = post.kind === 'summary' && post.state === 'done'
  if (summary && post.stage === 'final' && discussion.format === 'review') return <FinalDraft post={post} discussion={discussion} member={member} topic={topic} />
  return (
    <article className="discussion-msg" data-kind={post.kind} data-state={post.state} data-discussion-post={post.id} tabIndex={-1}>
      <MemberFace member={member} letter={post.memberId ? memberLetter(discussion, post.memberId) : null} />
      <div className="discussion-msg-body">
        <PostHead post={post} member={member} chair={member !== undefined && member.id === discussion.chairId ? (discussion.format === 'review' ? t('DiscussionView.author') : t('DiscussionView.chair')) : null} left={member !== undefined && current === undefined} />
        {post.replyTo && <RelatedDiscussionPost id={post.replyTo} />}
        {summary ? (
          <div className="discussion-bubble discussion-summary">
            <div className="discussion-summary-head">{discussion.format === 'research' ? t('DiscussionView.researchReportTitle') : t('DiscussionView.discussionSummary')}</div>
            <div className="discussion-summary-body"><ChatMarkdown text={post.text} /></div>
            <div className="discussion-summary-foot">
              {discussion.format === 'research'
                ? <button type="button" className="link-button" onClick={() => openDiscussionDraftWith(discussion, t('DiscussionView.discussThisReportTopic', { text: post.text }), 'roundtable')}>{t('DiscussionView.discussThisReport')}</button>
                : <span>{tr('DiscussionView.membersRounds', { value1: discussion.members.length, value2: topic.rounds })}</span>}
              <span className="discussion-summary-actions">
                <DraftFromThis discussion={discussion} text={post.text} />
                <button type="button" className="link-button" onClick={() => void taskFromSummary(discussion, topic.text, post)}>{t('DiscussionView.createTaskFromConclusions')}</button>
              </span>
            </div>
          </div>
        ) : (
          <div className="discussion-bubble" data-failed={post.state === 'failed' || undefined}>
            {post.state === 'pending' ? <PendingPost member={member} postId={post.id} /> : (
              <>
                {post.text && <ChatMarkdown text={post.text} />}
                {post.state === 'failed' && <FailedPost error={post.error} />}
                {post.stage === 'review' && post.verdict && <ReviewVerdict verdict={post.verdict} />}
              </>
            )}
            {post.kind === 'reply' && post.state === 'done' && post.text.trim() && (
              <div className="discussion-reply-foot">
                <button type="button" className="link-button" onClick={() => void taskFromReply(discussion, member, question, post)}>{t('DiscussionView.createTaskFromAnswer')}</button>
              </div>
            )}
          </div>
        )}
        {post.state !== 'pending' && <PostActions text={post.text} id={post.state === 'done' ? post.id : undefined} />}
      </div>
    </article>
  )
}

// From a conclusion or a report to a document: the same members draft it in a review, where core
// runs one.
function DraftFromThis({ discussion, text }: { discussion: Discussion; text: string }) {
  if (!useDiscussionFormatsSupported()) return null
  return <button type="button" className="link-button" onClick={() => openDiscussionDraftWith(discussion, t('DiscussionView.draftFromThisTopic', { text }), 'review')}>{t('DiscussionView.draftFromThis')}</button>
}

function ReviewVerdict({ verdict, label }: { verdict: 'pass' | 'change'; label?: string }) {
  return <span className="discussion-verdict" data-verdict={verdict}>{label ?? (verdict === 'pass' ? t('DiscussionView.verdictPass') : t('DiscussionView.verdictChange'))}</span>
}

// A review's end: the author's latest draft, whether every reviewer passed it, and what to do with it.
function FinalDraft({ post, discussion, member, topic }: { post: DiscussionPost; discussion: Discussion; member: DiscussionMember | undefined; topic: Topic }) {
  const version = post.version ?? 1
  const reviewers = discussion.members.filter((each) => each.id !== discussion.chairId).length
  return (
    <article className="discussion-msg" data-kind="summary" data-state={post.state} data-discussion-post={post.id} tabIndex={-1}>
      <MemberFace member={member} letter={post.memberId ? memberLetter(discussion, post.memberId) : null} />
      <div className="discussion-msg-body">
        <PostHead post={post} member={member} chair={t('DiscussionView.author')} left={false} />
        <div className="discussion-bubble discussion-summary">
          <div className="discussion-summary-head">{STAGE_LABEL.final(version)}</div>
          <div className="discussion-final-status">
            <ReviewVerdict verdict={post.verdict ?? 'change'} label={post.verdict === 'pass' ? t('DiscussionView.allReviewersPassed', { count: reviewers }) : t('DiscussionView.notPassed')} />
            <span>{t('DiscussionView.revisedTimes', { count: version - 1 })}</span>
          </div>
          <div className="discussion-summary-body"><ChatMarkdown text={post.text} /></div>
          <div className="discussion-summary-foot">
            <button type="button" className="link-button" onClick={() => openDiscussionDraftWith(discussion, t('DiscussionView.discussThisDraftTopic', { text: post.text }), 'roundtable')}>{t('DiscussionView.discussThisDraft')}</button>
            <button type="button" className="link-button" onClick={() => void taskFromSummary(discussion, topic.text, post)}>{t('DiscussionView.createTaskFromDraft')}</button>
          </div>
        </div>
        <PostActions text={post.text} id={post.id} />
      </div>
    </article>
  )
}

// A review's steps, from the first draft to the final one, with where it stands now.
function ReviewProgress({ discussion, posts }: { discussion: Discussion; posts: readonly DiscussionPost[] }) {
  const steps = reviewSteps(discussion, posts)
  const label = (step: ReviewStep) => step.stage === 'final' ? (step.version > 0 ? STAGE_LABEL.final(step.version) : t('DiscussionView.stageFinalTodo')) : STAGE_LABEL[step.stage](step.version)
  return (
    <ol className="discussion-steps" aria-label={t('DiscussionView.reviewProgress')}>
      {steps.map((step, index) => (
        <li key={`${step.stage}:${step.version}:${index}`} className="discussion-step" data-state={step.state}>
          {step.state === 'current' && <Spinner />}
          {label(step)}
          {step.stage === 'review' && step.state !== 'todo' && <span className="discussion-step-note">{step.state === 'done' ? (step.verdict === 'pass' ? t('DiscussionView.passedCount', { passed: step.passed, total: step.total }) : t('DiscussionView.changeCount', { count: step.total - step.passed, total: step.total })) : t('DiscussionView.passedSoFar', { passed: step.passed, total: step.total })}</span>}
          {step.stage === 'final' && step.verdict === 'change' && <span className="discussion-step-note">{t('DiscussionView.notPassed')}</span>}
        </li>
      ))}
    </ol>
  )
}

// Research's three steps with how far each got.
function ResearchProgress({ discussion, posts }: { discussion: Discussion; posts: readonly DiscussionPost[] }) {
  return (
    <ol className="discussion-steps" aria-label={t('DiscussionView.researchProgress')}>
      {researchSteps(discussion, posts).map((step) => (
        <li key={step.stage} className="discussion-step" data-state={step.state}>
          {step.state === 'current' && <Spinner />}
          {RESEARCH_STAGE[step.stage]}
          {step.stage === 'research' && step.state !== 'todo' && <span className="discussion-step-note">{step.done}/{step.total}</span>}
        </li>
      ))}
    </ol>
  )
}

// Research's posts by step: the split, the findings side by side as they were written each on
// their own, then the report.
function ResearchRounds({ discussion, posts }: { discussion: Discussion; posts: readonly DiscussionPost[] }) {
  const sideBySide = usePreferences((p) => p.discussionSideBySide)
  const rounds = new Map<number, DiscussionPost[]>()
  for (const post of posts) rounds.set(post.round, [...(rounds.get(post.round) ?? []), post])
  const topic = { text: discussion.topic, rounds: 0 }
  return (
    <>
      {[...rounds].map(([round, list]) => {
        const stage = researchRound(Math.max(round, 1))
        const findings = stage === 'research' ? list.filter((post) => post.stage === 'research') : []
        const rest = list.filter((post) => !findings.includes(post))
        return (
          <section key={round} className="discussion-round" aria-label={RESEARCH_STAGE[stage]}>
            <div className="discussion-system">{RESEARCH_STAGE[stage]}{stage === 'research' && ` · ${t('DiscussionView.reviewedAlone')}`}{findings.length > 1 && (
              <button type="button" className="link-button" aria-pressed={sideBySide} onClick={() => setPreference('discussionSideBySide', !sideBySide)}>
                {sideBySide ? t('DiscussionView.viewSequentially') : t('DiscussionView.compareSideBySide')}
              </button>
            )}</div>
            {findings.length > 0 && (
              <div className="discussion-openings" data-side-by-side={(sideBySide && findings.length > 1) || undefined}>
                {findings.map((post) => <Post key={post.id} post={post} discussion={discussion} topic={topic} />)}
              </div>
            )}
            {rest.map((post) => <Post key={post.id} post={post} discussion={discussion} topic={topic} question={post.kind === 'reply' ? askedOf(posts, post) : undefined} />)}
          </section>
        )
      })}
    </>
  )
}

// A review's posts by round, each opened by what the round is; reviews of one draft side by side,
// as they were written each on their own.
function ReviewRounds({ discussion, posts }: { discussion: Discussion; posts: readonly DiscussionPost[] }) {
  const sideBySide = usePreferences((p) => p.discussionSideBySide)
  const rounds = new Map<number, DiscussionPost[]>()
  for (const post of posts) rounds.set(post.round, [...(rounds.get(post.round) ?? []), post])
  const topic = { text: discussion.topic, rounds: 0 }
  return (
    <>
      {[...rounds].map(([round, list]) => {
        const { stage, version } = reviewRound(Math.max(round, 1))
        const reviews = stage === 'review' ? list.filter((post) => post.stage === 'review') : []
        const rest = list.filter((post) => !reviews.includes(post))
        return (
          <section key={round} className="discussion-round" aria-label={STAGE_LABEL[stage](version)}>
            {round > 0 && (
              <div className="discussion-system">{STAGE_LABEL[stage](version)}{stage === 'review' && ` · ${t('DiscussionView.reviewedAlone')}`}{reviews.length > 1 && (
                <button type="button" className="link-button" aria-pressed={sideBySide} onClick={() => setPreference('discussionSideBySide', !sideBySide)}>
                  {sideBySide ? t('DiscussionView.viewSequentially') : t('DiscussionView.compareSideBySide')}
                </button>
              )}</div>
            )}
            {reviews.length > 0 && (
              <div className="discussion-openings" data-side-by-side={(sideBySide && reviews.length > 1) || undefined}>
                {reviews.map((post) => <Post key={post.id} post={post} discussion={discussion} topic={topic} />)}
              </div>
            )}
            {rest.map((post) => (
              <Fragment key={post.id}>
                {post.stage === 'final' && <p className="discussion-system">{post.verdict === 'pass' ? t('DiscussionView.allPassedFinal', { version: post.version ?? 1 }) : t('DiscussionView.finalWithoutPass', { version: post.version ?? 1 })}</p>}
                <Post post={post} discussion={discussion} topic={topic} question={post.kind === 'reply' ? askedOf(posts, post) : undefined} />
              </Fragment>
            ))}
          </section>
        )
      })}
    </>
  )
}

// Under a post, on hover as under a chat reply: copying what was said, as Markdown for a member's.
function PostActions({ text, id }: { text: string; id?: string }) {
  if (!text.trim() && !id) return null
  return <div className="discussion-msg-actions">{text.trim() && <CopyButton text={text} label={t('DiscussionView.copyPost')} />}{id && <QuoteDiscussionPost id={id} />}</div>
}

// What a member's reply answers: the user's latest post before it that named the member.
function askedOf(posts: readonly DiscussionPost[], reply: DiscussionPost): DiscussionPost | undefined {
  if (reply.replyTo) return posts.find((post) => post.id === reply.replyTo)
  return posts.findLast((post) => post.kind === 'user' && post.sequence < reply.sequence && reply.memberId !== null && post.mentions.includes(reply.memberId))
}

// The round is announced at its first message. Replies and intervening user posts keep their order.
function Rounds({ discussion, posts, speaker }: { discussion: Discussion; posts: readonly DiscussionPost[]; speaker: string }) {
  const rounds = new Map<number, DiscussionPost[]>()
  for (const post of posts) {
    const list = rounds.get(post.round)
    if (list) list.push(post)
    else rounds.set(post.round, [post])
  }
  const moves = posts.filter((post) => post.topic)
  return (
    <>
      {[...rounds].map(([round, list]) => {
        const moved = list.find((post) => post.topic)
        const since = moves.findLast((post) => post.round <= round)
        const shown = round - (since ? since.round - 1 : 0)
        const topic = { text: currentTopic(discussion, since ? [since] : []), rounds: shown }
        const visible = list.filter((post) => !post.topic && (!speaker || post.memberId === speaker))
        if (visible.length === 0 && !moved) return null
        const phase = list.some((post) => post.kind === 'opening') ? t('DiscussionView.independentAnswersHiddenFromEachOther')
          : list.some((post) => post.kind === 'rebuttal') ? t('DiscussionView.mutualResponses') : null
        const roundLabel = round > 0 ? t('DiscussionView.round', { shown }) : t('DiscussionView.opening')
        return (
          <section key={round} className="discussion-round" aria-label={roundLabel}>
            {moved && <>
              <p className="discussion-system">{t('DiscussionView.newTopic')}</p>
              <UserPost text={moved.text} post={moved} markdown />
            </>}
            {round > 0 && visible.length > 0 && <p className="discussion-system">{phase ? `${roundLabel} · ${phase}` : roundLabel}</p>}
            {visible.map((post) => (
              <Post key={post.id} post={post} discussion={discussion} topic={topic} question={post.kind === 'reply' ? askedOf(posts, post) : undefined} />
            ))}
          </section>
        )
      })}
    </>
  )
}

const discussionScrollPositions = new Map<string, number>()

export function DiscussionView({ id }: { id: string }) {
  const sendLabel = useShortcutHint('send-message', t('ChatComposer.send'))
  const discussion = useCore((s) => s.discussions[id])
  const posts = useDiscussionPosts((all) => all[id])
  const width = usePreferences((s) => s.chatWidth)
  const typeface = useChatTypeface()
  const [renaming, setRenaming] = useState(false)
  const [text, setText] = useState('')
  const [speaker, setSpeaker] = useState('')
  const [toolsPanel, setToolsPanel] = useState<'settings' | 'details' | null>(null)
  const closeTools = useCallback(() => setToolsPanel(null), [])
  const [quoted, setQuoted] = useState<DiscussionPost>()
  const [jumpTarget, setJumpTarget] = useState('')
  const meetingSupported = useCore((state) => state.rpc?.features.includes('discussion-meeting') ?? false)
  const [busy, setBusy] = useState(false)
  // The next send moves the group on to a new topic rather than adding to this one.
  const [asTopic, setAsTopic] = useState(false)
  const input = useRef<HTMLTextAreaElement>(null)
  const mentionMenu = useDiscussionMentionMenu({ text, setText, members: asTopic ? [] : discussion?.members ?? [], input })
  const topicsSupported = useDiscussionTopicsSupported()
  // An archived group is read-only until it is taken out again.
  const archived = (discussion?.archivedAt ?? null) !== null
  const mediaSupported = useCore((state) => state.rpc?.features.includes('discussion-media') ?? false)
  const attachments = useDiscussionAttachments(mediaSupported && !archived, mediaSupported, busy)
  // Archived before it loaded is not archived just now.
  const membersEditable = useDiscussionMembersSupported() && !archived && !stepwise(discussion?.format)
  // A group begun without projects has none to change.
  const projectsEditable = useDiscussionProjectsSupported() && (discussion?.projectPaths.length ?? 0) > 0 && !archived
  const projectsBlocked = discussion ? checkEditDiscussionProjects(discussion) !== null : true
  const list = useRef<HTMLDivElement>(null)
  const view = useRef<HTMLDivElement>(null)
  const restoreScroll = useRef(discussionScrollPositions.get(id))
  const pinned = useRef(restoreScroll.current === undefined)
  const find = useChatFindState(id)
  const findOpened = useCallback(() => { pinned.current = false }, [])
  useEffect(() => { if (!posts) void loadDiscussionPosts(id) }, [id, posts])
  // Follows new posts while the user is at the bottom; leaves them be once they scroll up.
  useLayoutEffect(() => {
    const element = list.current
    if (!element || !posts) return
    if (restoreScroll.current !== undefined) {
      element.scrollTop = restoreScroll.current
      restoreScroll.current = undefined
    } else if (!find.open && pinned.current) {
      element.scrollTop = element.scrollHeight
    }
  }, [posts, find.open])
  useLayoutEffect(() => {
    if (!jumpTarget) return
    const source = list.current?.querySelector<HTMLElement>(`[data-discussion-post="${CSS.escape(jumpTarget)}"]`)
    if (source) {
      source.scrollIntoView({ block: 'center' })
      source.focus({ preventScroll: true })
    }
    setJumpTarget('')
  }, [jumpTarget])
  const jump = (postId: string) => {
    pinned.current = false
    setSpeaker('')
    setJumpTarget(postId)
  }

  if (!discussion) return null
  const mentions = asTopic ? [] : mentionedMembers(text, discussion.members)
  const busyNamed = discussion.members.filter((member) => mentions.includes(member.id) && member.status !== 'idle')
  const topicBlocked = checkNewDiscussionTopic(discussion) !== null
  const review = discussion.format === 'review'
  const research = discussion.format === 'research'
  const steps = stepwise(discussion.format)
  // In a review names wait until nothing is out, so no reviewer sees another's review.
  const mentionBlocked = mentions.length > 0 && checkDiscussionMention(discussion) !== null
  const canSend = !busy && !attachments.pending && Boolean(text.trim() || !asTopic && attachments.media) && busyNamed.length === 0 && !mentionBlocked && !(asTopic && topicBlocked)
  const visiblePosts = speaker && posts ? posts.filter((post) => post.memberId === speaker || post.topic) : posts
  const activeFilter = [...discussion.members, ...discussion.formerMembers].find((member) => member.id === speaker)
  const controls = ACTIONS.filter(({ action }) => !archived && checkDiscussionAction(discussion, action) === null)
    .map((each) => ({ ...each, ...(review ? REVIEW_ACTIONS[each.action] : research ? RESEARCH_ACTIONS[each.action] : {}) }))
  const quickAction = controls.find(({ action }) => action === 'pause' || action === 'resume')
  const quotePost = (postId: string) => {
    setQuoted(posts?.find((post) => post.id === postId))
    setAsTopic(false)
    input.current?.focus()
  }

  const act = async (action: DiscussionAction) => {
    setBusy(true)
    await controlDiscussion(id, action)
    setBusy(false)
  }
  // The input empties as the words go, as a chat app's does; refused, they come back, unless
  // something new was typed meanwhile.
  const send = async () => {
    if (!canSend) return
    const said = text.trim()
    setBusy(true)
    setText('')
    pinned.current = true
    const sent = asTopic ? await newDiscussionTopic(id, said, attachments.media) : await postToDiscussion(id, said, mentions, quoted?.id, attachments.media)
    setBusy(false)
    if (sent) { attachments.clear(); setAsTopic(false); setQuoted(undefined); setSpeaker('') }
    else setText((current) => current || said)
  }
  const mention = (member: DiscussionMember) => {
    const tag = `@${member.name} `
    setText((current) => (current.includes(`@${member.name}`) ? current : `${tag}${current}`))
    input.current?.focus()
  }

  return (
    <section className="detail terminal-view discussion-view" aria-label={t('DiscussionView.groupChat', { value1: discussion.title })}>
      <header className="detail-header conversation-header">
        <DiscussionDot discussion={discussion} />
        <div className="header-meta">
          {renaming
            ? <TitleEditor title={discussion.title} label={t('DiscussionView.groupChatTitle')} onSave={(title) => void renameDiscussion(id, title)} onDone={() => setRenaming(false)} />
            : <button type="button" className="terminal-view-title conversation-title" title={t('ConversationView.clickToRename', { value1: discussion.title })} onClick={() => setRenaming(true)}>{discussion.title}</button>}
          {steps && <span className="discussion-format">{research ? t('discussionFormats.research') : t('discussionFormats.review')}</span>}
          <span className="discussion-progress">{discussionProgress(discussion)}</span>
          {!projectsEditable && discussion.projectPaths.length > 0 && <span className="muted header-project" title={discussion.projectPaths.join('\n')}>{projectNames(discussion.projectPaths)}</span>}
          {discussion.anonymous && <span className="muted">{t('DiscussionView.anonymousPeerReview')}</span>}
          {archived && <span className="archived-tag">{t('ConversationList.archived')}</span>}
        </div>
        <div className="toolbar group-chat-toolbar">
          <button type="button" className="tool-button group-chat-search" aria-label={t('ChatFind.searchThisChat')} data-tooltip={t('ChatFind.searchThisChat')}
            onClick={() => {
              findOpened()
              find.setOpen(true)
              requestAnimationFrame(() => view.current?.querySelector<HTMLInputElement>('.chat-find-input')?.focus())
            }}><SearchIcon /></button>
          <DiscussionMembersMenu discussion={discussion} editable={membersEditable} archived={archived} mention={mention} />
          {quickAction && <button type="button" className="tool-button group-chat-quick-action" aria-label={quickAction.label} data-tooltip={quickAction.label}
            disabled={busy} onClick={() => void act(quickAction.action)}>
            {quickAction.action === 'resume' ? <PlayIcon /> : <span className="group-chat-pause" aria-hidden="true" />}
          </button>}
          <span className="menu-anchor">
            <button type="button" className="tool-button" aria-label={t('DiscussionMeeting.settings')} data-tooltip={t('DiscussionMeeting.settings')}
              aria-haspopup="dialog" aria-expanded={toolsPanel !== null} onClick={() => toolsPanel ? closeTools() : setToolsPanel('settings')}><MoreIcon /></button>
            {toolsPanel && <Popover key={toolsPanel} label={t(toolsPanel === 'details' ? 'DiscussionMeeting.analysis' : 'DiscussionMeeting.settings')} onClose={closeTools} align="end">
              {toolsPanel === 'details'
                ? <div className="group-chat-options">
                  <button type="button" className="menu-item" onClick={() => setToolsPanel('settings')}>{t('DiscussionMeeting.settings')}</button>
                  <DiscussionMeetingDetails discussion={discussion} posts={posts ?? []} jump={(postId) => { closeTools(); jump(postId) }} />
                </div>
                : <div className="group-chat-options">
                  <button type="button" className="menu-item" onClick={() => setToolsPanel('details')}>{t('DiscussionMeeting.topicAndData')}</button>
                  <label className="group-chat-speaker-filter">{t('DiscussionMeeting.speakerFilter')}
                    <select className="input" value={speaker} onChange={(event) => { pinned.current = false; setSpeaker(event.target.value); closeTools() }}>
                      <option value="">{t('DiscussionMeeting.everyone')}</option>
                      {[...discussion.members, ...discussion.formerMembers].map((member) => <option key={member.id} value={member.id}>{member.name}</option>)}
                    </select>
                  </label>
                  {controls.map(({ action, label, hint }) => (
                    <button key={action} type="button" className="menu-item" title={hint} disabled={busy}
                      onClick={() => { closeTools(); void act(action) }}>{action === 'stop' && <StopIcon />}{label}</button>
                  ))}
                  {!archived && topicsSupported && !steps && <button type="button" className="menu-item" disabled={busy || topicBlocked}
                    title={topicBlocked ? t('DiscussionView.membersAreStillSpeakingPauseOrWaitUntil') : undefined}
                    onClick={() => { setAsTopic(true); setQuoted(undefined); closeTools(); input.current?.focus() }}>
                    {t('DiscussionView.newTopic')}
                  </button>}
                  <button type="button" className="menu-item" disabled={!posts}
                    onClick={() => { if (posts) downloadDiscussionMinutes(discussion, posts); closeTools() }}>{t('DiscussionMeeting.export')}</button>
                  <button type="button" className="menu-item" onClick={() => { closeTools(); openDiscussionDraft(discussion) }}>{t('DiscussionView.newGroupWithSameMembers')}</button>
                  {projectsEditable && <div className="group-chat-projects">
                    <ProjectPicker projects={discussion.projectPaths.map((path) => ({ path, worktreePath: null }))}
                      primaryLocked locked={projectsBlocked} onChange={(paths) => void setDiscussionProjects(id, paths)} />
                  </div>}
                </div>}
            </Popover>}
          </span>
          <button type="button" className="tool-button" aria-label={t('BackdropPicker.close')} data-tooltip={t('BackdropPicker.close')} onClick={openOverview}><CloseIcon /></button>
        </div>
      </header>
      <div className="terminal-body">
        <div ref={view} className="chat-view discussion-body" data-width={width} {...typeface}>
          <ChatFind key={id} state={find} scope={view} container={list} onOpen={findOpened} />
          {activeFilter && <div className="group-chat-active-filter">
            <span>{t('DiscussionMeeting.filteringSpeaker', { name: activeFilter.name })}</span>
            <button className="button ghost" type="button" onClick={() => setSpeaker('')}>{t('DiscussionMeeting.everyone')}</button>
            <button className="button ghost" type="button" onClick={() => {
              const last = posts?.findLast((post) => post.memberId === activeFilter.id && post.state === 'done')
              if (last) jump(last.id)
            }} disabled={!posts?.some((post) => post.memberId === activeFilter.id && post.state === 'done')}>{t('DiscussionMeeting.lastPost')}</button>
          </div>}
          <div
            ref={list}
            className="chat-list discussion-list"
            aria-label={t('DiscussionMeeting.feed')}
            onScroll={(event) => {
              const element = event.currentTarget
              pinned.current = !find.open && element.scrollHeight - element.scrollTop - element.clientHeight < 48
              discussionScrollPositions.delete(id)
              if (!pinned.current) {
                discussionScrollPositions.set(id, element.scrollTop)
                if (discussionScrollPositions.size > 50) {
                  const oldest = discussionScrollPositions.keys().next().value
                  if (oldest) discussionScrollPositions.delete(oldest)
                }
              }
            }}
          >
            <DiscussionPostNavigation.Provider value={{ jump, quote: !archived && meetingSupported ? quotePost : undefined }}>
              <UserPost text={discussion.topic} openingMedia={discussion.meeting} markdown />
              {review && posts && <ReviewProgress discussion={discussion} posts={posts} />}
              {research && posts && <ResearchProgress discussion={discussion} posts={posts} />}
              {visiblePosts ? review ? <ReviewRounds discussion={discussion} posts={visiblePosts} /> : research ? <ResearchRounds discussion={discussion} posts={visiblePosts} /> : <Rounds discussion={discussion} posts={posts ?? []} speaker={speaker} /> : <p className="muted">{tr('DiscussionView.loadingPosts', { value1: <Spinner /> })}</p>}
            </DiscussionPostNavigation.Provider>
          </div>
          <div className="chat-dock">
            {!archived && <DiscussionRequests discussion={discussion} />}
            {archived && <ArchivedBar what={t('DiscussionView.groupChat_910')} onRestore={() => archiveDiscussion(id, false)} />}
            <div className="chat-input-card" data-working={busy || undefined} hidden={archived} {...attachments.dropProps}
              onDragOver={attachments.onDragOver} onDrop={attachments.onDrop}>
              {mentionMenu.menu}
              {mediaSupported && !archived && <DiscussionAttachments attachments={attachments} disabled={busy} />}
              {quoted && !asTopic && <div className="discussion-quote-draft">
                <button type="button" className="link-button" onClick={() => jump(quoted.id)}>{t('DiscussionMeeting.quoted', { name: discussionSpeakerName(discussion, quoted.memberId) })}</button>
                <button type="button" className="icon-button" aria-label={t('ChatQuoteCards.remove')} onClick={() => setQuoted(undefined)}><CloseIcon /></button>
              </div>}
              <textarea
                ref={input}
                className="chat-input"
                rows={2}
                value={text}
                aria-label={t('DiscussionView.posts')}
                placeholder={review
                  ? discussion.state === 'done' || discussion.state === 'paused' ? t('DiscussionView.reviewComposerStopped') : t('DiscussionView.reviewComposerRunning')
                  : research
                  ? discussion.state === 'done' || discussion.state === 'paused' ? t('DiscussionView.researchComposerStopped') : t('DiscussionView.researchComposerRunning')
                  : asTopic
                  ? t('DiscussionView.writeANewTopicIndependentAnswersUpTo', { value1: discussion.maxRounds })
                  : discussion.state === 'done' || discussion.state === 'paused'
                  ? t('DiscussionView.addThoughtsOrQuestionsForAnotherRoundMember')
                  : t('DiscussionView.addANoteForEveryoneToSeeNext')}
                {...mentionMenu.inputProps}
                onChange={(event) => {
                  setText(event.target.value)
                  mentionMenu.track(event.target)
                }}
                onPaste={attachments.paste}
                onKeyDown={(event) => {
                  if (mentionMenu.onKeyDown(event)) return
                  if (!sendsMessage(event)) return
                  event.preventDefault()
                  void send()
                }}
              />
              <div className="chat-options">
                {mediaSupported && <ChatAddMenu disabled={busy || attachments.pending} onAdd={attachments.attached.add} onPickFiles={attachments.choose} />}
                {!asTopic && <button type="button" className="chat-add-button group-chat-mention" aria-label={t('DiscussionMentions.mentionMember')}
                  data-tooltip={t('DiscussionMentions.mentionMember')} data-tooltip-side="top"
                  disabled={busy} onClick={mentionMenu.insert}>@</button>}
                {asTopic && <button type="button" className="button ghost group-chat-new-topic" onClick={() => { setAsTopic(false); input.current?.focus() }}>
                  {t('DiscussionView.newTopic')}<CloseIcon />
                </button>}
                {!asTopic && mentions.length > 0 && <span className="chat-options-note muted">{t('DiscussionMeeting.recipient', {
                  names: mentions.map((member) => discussionSpeakerName(discussion, member)).join(' · ')
                })}</span>}
                {asTopic && topicBlocked && <span className="chat-options-note muted">{t('DiscussionView.membersAreStillSpeakingPauseOrWaitUntil_917')}</span>}
                {mentionBlocked && <span className="chat-options-note muted">{t('DiscussionView.namesWaitForTheReview')}</span>}
                {busyNamed.length > 0 && <span className="chat-options-note muted">{tr('DiscussionView.isStillSpeakingWaitBeforeAskingAgain', { value1: busyNamed.map((member) => member.name).join('、') })}</span>}
                <span className="chat-dock-spacer" />
                <button type="button" className="chat-input-button" aria-label={sendLabel} data-tooltip={sendLabel} data-tooltip-side="top-end" disabled={!canSend} onClick={() => void send()}>
                  <EnterIcon />
                </button>
              </div>
            </div>
          </div>
        </div>
      </div>
    </section>
  )
}
