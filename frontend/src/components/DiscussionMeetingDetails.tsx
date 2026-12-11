import { createContext, useContext } from 'react'
import { currentTopic, type Discussion, type DiscussionEndReason, type DiscussionPost } from '@helico/protocol'
import { localized, t } from '../i18n'

const endReasons: Record<DiscussionEndReason, string> = localized(() => ({
  manual: t('DiscussionMeeting.endManual'),
  'round-limit': t('DiscussionMeeting.endRound'),
  'positions-held': t('DiscussionMeeting.endHeld'),
  consensus: t('DiscussionMeeting.endConsensus'),
  'review-passed': t('DiscussionMeeting.endReview'),
  'revision-limit': t('DiscussionMeeting.endRevision'),
  'report-complete': t('DiscussionMeeting.endResearch')
}))

const stances: Record<NonNullable<DiscussionPost['stance']>, string> = localized(() => ({
  agree: t('DiscussionMeeting.agree'),
  disagree: t('DiscussionMeeting.disagree'),
  abstain: t('DiscussionMeeting.abstain')
}))

export const DiscussionPostNavigation = createContext<{
  jump: (id: string) => void
  quote?: (id: string) => void
} | null>(null)

export function RelatedDiscussionPost({ id }: { id: string }) {
  const navigation = useContext(DiscussionPostNavigation)
  if (!navigation) return null
  return <button className="link-button discussion-related-post" type="button" onClick={() => navigation.jump(id)}>{t('DiscussionMeeting.gotoSource')}</button>
}

export function QuoteDiscussionPost({ id }: { id: string }) {
  const navigation = useContext(DiscussionPostNavigation)
  if (!navigation?.quote) return null
  return <button className="link-button" type="button" onClick={() => navigation.quote?.(id)}>{t('DiscussionMeeting.quote')}</button>
}

export function discussionSpeakerName(discussion: Discussion, memberId: string | null): string {
  if (!memberId) return t('DiscussionMeeting.user')
  return [...discussion.members, ...discussion.formerMembers].find((member) => member.id === memberId)?.name ?? t('DiscussionDraft.members')
}

export function discussionRoundStatus(discussion: Discussion, posts: readonly DiscussionPost[]) {
  const seats = discussion.roundRoster?.length ? discussion.roundRoster : discussion.members.map((member) => member.id)
  const roster = new Set(seats)
  const sequential = discussion.meeting?.order === 'sequential' && discussion.round > discussion.topicStart + 1
  const answers = new Map<string, DiscussionPost>()
  for (const post of posts) {
    if (post.round === discussion.round && (post.kind === 'opening' || post.kind === 'rebuttal') &&
        post.stage === null && post.memberId && roster.has(post.memberId)) {
      if (sequential && post.memberId === seats[0]) answers.clear()
      answers.set(post.memberId, post)
    }
  }
  const done = [...answers.values()].filter((post) => post.state === 'done').length
  return { roster, answers, done }
}

export function DiscussionMeetingDetails({ discussion, posts, jump }: {
  discussion: Discussion; posts: readonly DiscussionPost[]; jump: (id: string) => void
}) {
  const vote = discussion.topicStart === 0 ? discussion.meeting?.consensus : undefined
  const round = discussionRoundStatus(discussion, posts)
  const agreed = [...round.answers.values()].filter((post) => post.stance === 'agree').length
  const citations = posts.filter((post) => post.state === 'done' && post.replyTo && post.kind === 'user')
  return <aside className="discussion-meeting-data" aria-label={t('DiscussionMeeting.analysis')}>
    <section>
      <h3>{t('DiscussionMeeting.topicStep')}</h3>
      <p className="group-chat-topic-detail">{currentTopic(discussion, posts)}</p>
    </section>
    {discussion.state === 'done' && discussion.endReason && <p>{endReasons[discussion.endReason]}</p>}
    {discussion.meeting?.background && <p>{discussion.meeting.background}</p>}
    {discussion.meeting?.materials?.length ? <p>{t('DiscussionMeeting.materials')} · {discussion.meeting.materials.map((file) => file.name).join(' · ')}</p> : null}
    {vote && <section>
      <h3>{t('DiscussionMeeting.proposal')}</h3>
      <p>{vote.proposal}</p>
      <p>{t('DiscussionMeeting.voteProgress', { count: agreed, total: round.roster.size, threshold: vote.threshold })}</p>
      <ul>{[...round.roster].map((id) => {
        const answer = round.answers.get(id)
        return <li key={id}>
          {discussionSpeakerName(discussion, id)} · {answer?.stance ? stances[answer.stance] : t('DiscussionMeeting.noVote')}
          {answer?.stance && <button className="link-button" type="button" onClick={() => jump(answer.id)}>{t('DiscussionMeeting.gotoSource')}</button>}
        </li>
      })}</ul>
    </section>}
    {citations.length > 0 && <section>
      <h3>{t('DiscussionMeeting.citedPosts')}</h3>
      <ul>{citations.map((post) => post.replyTo && <li key={post.id}>
        <button className="link-button" type="button" onClick={() => jump(post.id)}>{post.text.slice(0, 120)}</button>
        <button className="link-button" type="button" onClick={() => { if (post.replyTo) jump(post.replyTo) }}>{t('DiscussionMeeting.gotoSource')}</button>
      </li>)}</ul>
    </section>}
    {!vote && !citations.length && <p>{t('DiscussionMeeting.recordCount', { count: posts.filter((post) => post.state === 'done' && post.kind !== 'notice').length })}</p>}
  </aside>
}

export function discussionMinutes(discussion: Discussion, posts: readonly DiscussionPost[]): string {
  const lines = [`# ${discussion.title.replace(/[\r\n]+/g, ' ')}`, '', `## ${t('DiscussionMeeting.topicStep')}`, currentTopic(discussion, posts)]
  if (discussion.state === 'done' && discussion.endReason) lines.push('', endReasons[discussion.endReason])
  if (discussion.meeting?.background) lines.push('', `## ${t('DiscussionMeeting.background')}`, discussion.meeting.background)
  if (discussion.meeting?.materials?.length) lines.push('', `## ${t('DiscussionMeeting.materials')}`, ...discussion.meeting.materials.map((file) => `- ${file.name}`))
  const summary = posts.findLast((post) => post.kind === 'summary' && post.state === 'done' && post.round === discussion.round)
  if (summary) lines.push('', `## ${t('DiscussionMeeting.finishSummary')}`, summary.text)
  const vote = discussion.topicStart === 0 ? discussion.meeting?.consensus : undefined
  if (vote) {
    const round = discussionRoundStatus(discussion, posts)
    lines.push('', `## ${t('DiscussionMeeting.proposal')}`, vote.proposal)
    for (const memberId of round.roster) {
      const answer = round.answers.get(memberId)
      lines.push(`- ${discussionSpeakerName(discussion, memberId)} · ${answer?.stance ? `${stances[answer.stance]} (#${answer.sequence})` : t('DiscussionMeeting.noVote')}`)
    }
  }
  lines.push('', `## ${t('DiscussionMeeting.allPost')}`)
  for (const post of posts) {
    if (post.state !== 'done' || post.kind === 'notice') continue
    const quoted = post.replyTo ? posts.find((entry) => entry.id === post.replyTo) : undefined
    lines.push('', `### #${post.sequence} · ${discussionSpeakerName(discussion, post.memberId)}`)
    if (quoted) lines.push(`> ${t('DiscussionMeeting.quoted', { name: discussionSpeakerName(discussion, quoted.memberId) })} (#${quoted.sequence})`, '')
    lines.push(post.text)
  }
  return lines.join('\n') + '\n'
}

export function downloadDiscussionMinutes(discussion: Discussion, posts: readonly DiscussionPost[]) {
  const url = URL.createObjectURL(new Blob([discussionMinutes(discussion, posts)], { type: 'text/markdown;charset=utf-8' }))
  const link = document.createElement('a')
  link.href = url
  link.download = `${discussion.title.replace(/[^\p{L}\p{N}_-]+/gu, '_').slice(0, 70) || 'roundtable'}.md`
  link.click()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}
