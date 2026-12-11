import { MAX_DISCUSSION_BACKGROUND } from '@helico/protocol'
import { localized, t } from '../i18n'
import { ChatPicker } from './ChatPicker'
import { DiscussionAttachments, type useDiscussionAttachments } from './DiscussionAttachments'
import { DocumentIcon } from './icons'

const topicTemplates = localized(() => [
  { value: 'technical', label: t('DiscussionMeeting.technical'), topic: t('DiscussionMeeting.technicalTopic'), background: t('DiscussionMeeting.technicalBackground') },
  { value: 'product', label: t('DiscussionMeeting.product'), topic: t('DiscussionMeeting.productTopic'), background: t('DiscussionMeeting.productBackground') },
  { value: 'investigate', label: t('DiscussionMeeting.investigate'), topic: t('DiscussionMeeting.investigateTopic'), background: t('DiscussionMeeting.investigateBackground') }
])

export function DiscussionTopicFields({ topic, title, background, attachments, supported, busy, onTopic, onTitle, onBackground }: {
  topic: string; title: string; background: string; attachments: ReturnType<typeof useDiscussionAttachments>
  supported: boolean; busy: boolean
  onTopic: (value: string) => void; onTitle: (value: string) => void; onBackground: (value: string) => void
}) {
  return <div className="discussion-meeting-fields" {...attachments.dropProps} onDragOver={attachments.onDragOver} onDrop={attachments.onDrop}>
    <label>{t('DiscussionDraft.topic')}<textarea className="input" rows={3} maxLength={20000} value={topic}
      placeholder={t('DiscussionDraft.whatShouldBeDiscussedDescribeTheQuestionAnd')} disabled={busy}
      onPaste={attachments.paste} onChange={(event) => onTopic(event.target.value)} /></label>
    <div className="group-chat-topic-tools">
      {supported && <button className="button" type="button" disabled={busy || attachments.pending} onClick={attachments.choose}>
        <DocumentIcon />{t('ChatImages.addFiles')}
      </button>}
      <ChatPicker label={t('DiscussionMeeting.contextTemplate')} value={null} placeholder={t('DiscussionMeeting.contextTemplate')}
        disabled={busy || Boolean(topic.trim() && (!supported || background.trim()))} placement="below"
        options={topicTemplates}
        onChange={(value) => {
          const template = topicTemplates.find((each) => each.value === value)
          if (!template) return
          if (!topic.trim()) onTopic(template.topic)
          if (supported && !background.trim()) onBackground(template.background)
        }} />
    </div>
    {supported && <DiscussionAttachments attachments={attachments} disabled={busy} />}
    <details className="group-chat-topic-details">
      <summary>{t(supported ? 'DiscussionDraft.topicDetails' : 'DiscussionMeeting.title')}</summary>
      <div className="discussion-meeting-fields">
        <label>{t('DiscussionMeeting.title')}<input className="input" maxLength={200} value={title} disabled={busy} onChange={(event) => onTitle(event.target.value)} /></label>
        {supported && <label>{t('DiscussionMeeting.background')}<textarea className="input" rows={3}
          maxLength={MAX_DISCUSSION_BACKGROUND} value={background} disabled={busy}
          onPaste={attachments.paste} onChange={(event) => onBackground(event.target.value)} /></label>}
      </div>
    </details>
  </div>
}

export function DiscussionRoundRules({ order, recap, voting, proposal, threshold, topic, busy, onOrder, onRecap, onVoting, onProposal, onThreshold }: {
  order: boolean; recap: boolean; voting: boolean; proposal: string; threshold: string; topic: string; busy: boolean
  onOrder: (value: boolean) => void; onRecap: (value: boolean) => void; onVoting: (value: boolean) => void
  onProposal: (value: string) => void; onThreshold: (value: string) => void
}) {
  return <div className="discussion-round-rules">
    <label><input type="checkbox" checked={order} disabled={busy} onChange={(event) => onOrder(event.target.checked)} />{t('DiscussionMeeting.sequential')}</label>
    <label><input type="checkbox" checked={recap} disabled={busy} onChange={(event) => onRecap(event.target.checked)} />{t('DiscussionMeeting.recap')}</label>
    <label><input type="checkbox" checked={voting} disabled={busy} onChange={(event) => onVoting(event.target.checked)} />{t('DiscussionMeeting.vote')}</label>
    {voting && <div className="discussion-meeting-fields">
      <label>{t('DiscussionMeeting.proposal')}<textarea className="input" rows={2} value={proposal} maxLength={2000} disabled={busy} onChange={(event) => onProposal(event.target.value)} /></label>
      <button className="button ghost" type="button" disabled={busy || !topic.trim() || topic.trim().length > 2000} onClick={() => onProposal(topic.trim())}>{t('DiscussionMeeting.useCurrentTopic')}</button>
      <label>{t('DiscussionMeeting.threshold')}<input className="input" type="number" value={threshold} min={51} max={100} step={1} disabled={busy} onChange={(event) => onThreshold(event.target.value)} /></label>
      <p className="muted">{t('DiscussionMeeting.voteHint')}</p>
    </div>}
  </div>
}
