package feishubot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	maxAttempts       = 12
	maxBackoff        = 5 * time.Minute
	providerDedupSpan = time.Hour
)

type delivery struct {
	message    privateMessage
	computerID string
	bindingID  string
	webURL     string
	next       int64
	firstPost  int64
	attempts   int
}

type outcome struct {
	state      string
	reason     string
	messageID  string
	retryAfter time.Duration
	rateLimit  bool
}

func (bot *Bot) Run(ctx context.Context) error {
	if !bot.running.CompareAndSwap(false, true) {
		return errors.New("Feishu bot worker is already running")
	}
	defer bot.running.Store(false)
	for ctx.Err() == nil {
		job, err := bot.nextDelivery(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read Feishu delivery queue: %w", err)
		}
		delay := 30 * time.Second
		if err == nil {
			delay = time.Until(time.UnixMilli(job.next))
			if delay <= 0 {
				if err := bot.process(ctx, &job); err != nil {
					return err
				}
				continue
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-bot.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
	return nil
}

func (bot *Bot) nextDelivery(ctx context.Context) (delivery, error) {
	job := delivery{message: privateMessage{Type: "interactive"}}
	err := bot.db.QueryRowContext(ctx, `SELECT deliveries.uuid, deliveries.computer_id,
		deliveries.open_id, deliveries.binding_id, deliveries.content,
		MAX(deliveries.next_attempt, COALESCE(rate_limit.not_before, 0)),
		deliveries.first_post, deliveries.attempts, events.web_url
		FROM bot_deliveries AS deliveries
		JOIN bot_events AS events USING (app_id, tenant_key, computer_id, event_id)
		LEFT JOIN bot_rate_limit AS rate_limit USING (app_id, tenant_key)
		WHERE deliveries.app_id = ? AND deliveries.tenant_key = ? AND deliveries.state = 'pending'
		ORDER BY deliveries.next_attempt, deliveries.uuid LIMIT 1`, bot.appID, bot.tenantKey).Scan(
		&job.message.UUID, &job.computerID, &job.message.ReceiveID, &job.bindingID, &job.message.Content,
		&job.next, &job.firstPost, &job.attempts, &job.webURL)
	return job, err
}

func (bot *Bot) process(ctx context.Context, job *delivery) error {
	result, err := bot.deliver(ctx, job)
	if ctx.Err() != nil && (result.state == "" || result.state == "pending" && !result.rateLimit) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("prepare Feishu delivery: %w", err)
	}
	const pending = "pending"
	next := time.Now()
	if result.state == pending {
		delay := max(result.retryAfter, min(maxBackoff, time.Second<<job.attempts))
		next = next.Add(delay)
		if job.dedupExpired(next) {
			result.state, result.reason = "uncertain", "Feishu deduplication window expired: "+result.reason
		} else if job.attempts+1 >= maxAttempts {
			result.state, result.reason = "failed", "retry limit reached: "+result.reason
			if job.firstPost != 0 {
				result.state = "uncertain"
			}
		}
	}
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiTimeout)
	defer cancel()
	tx, err := bot.db.BeginTx(commitCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if result.rateLimit {
		if _, err := tx.ExecContext(commitCtx, `INSERT INTO bot_rate_limit (app_id, tenant_key, not_before)
			VALUES (?, ?, ?) ON CONFLICT (app_id, tenant_key) DO UPDATE SET not_before = excluded.not_before`,
			bot.appID, bot.tenantKey, next.UnixMilli()); err != nil {
			return fmt.Errorf("record Feishu rate limit: %w", err)
		}
	}
	_, err = tx.ExecContext(commitCtx, `UPDATE bot_deliveries
		SET state = ?, last_error = ?, message_id = ?, next_attempt = ?, attempts = attempts + 1,
		first_post = ? WHERE uuid = ?`, result.state, result.reason, result.messageID, next.UnixMilli(),
		job.firstPost, job.message.UUID)
	if err != nil {
		return fmt.Errorf("record Feishu delivery outcome: %w", err)
	}
	return tx.Commit()
}

func (job *delivery) dedupExpired(at time.Time) bool {
	return job.firstPost != 0 && !at.Add(apiTimeout).Before(time.UnixMilli(job.firstPost).Add(providerDedupSpan))
}

func (bot *Bot) deliver(ctx context.Context, job *delivery) (outcome, error) {
	if job.webURL != bot.webURL.String() {
		return outcome{state: "failed", reason: "configured web URL changed"}, nil
	}
	if job.dedupExpired(time.Now()) {
		return outcome{state: "uncertain", reason: "Feishu deduplication window expired"}, nil
	}
	if denied := bot.authorization(ctx, job); denied.state != "" {
		return denied, nil
	}
	for try := 0; try < 2; try++ {
		token, reply := bot.api.tenantToken(ctx)
		if token == "" {
			return retryOutcome("get tenant token", reply), nil
		}
		now := time.Now()
		if job.dedupExpired(now) {
			return outcome{state: "uncertain", reason: "Feishu deduplication window expired"}, nil
		}
		previousPost := job.firstPost
		if previousPost == 0 {
			job.firstPost = now.UnixMilli()
			if _, err := bot.db.ExecContext(ctx, `UPDATE bot_deliveries SET first_post = ? WHERE uuid = ?`,
				job.firstPost, job.message.UUID); err != nil {
				return outcome{}, err
			}
		}
		sendCtx, cancel := context.WithDeadline(ctx, time.UnixMilli(job.firstPost).Add(providerDedupSpan))
		if denied := bot.authorization(sendCtx, job); denied.state != "" {
			cancel()
			job.firstPost = previousPost
			return denied, nil
		}
		reply = bot.api.send(sendCtx, token, job.message)
		cancel()
		if reply.ok() && validID(reply.messageID) {
			return outcome{state: "sent", messageID: reply.messageID}, nil
		}
		if !reply.uncertain() {
			job.firstPost = previousPost
		}
		if reply.invalidToken() && !reply.rateLimited() {
			bot.api.token = ""
			if try == 0 {
				continue
			}
			return outcome{state: "failed", reason: reply.reason("tenant token rejected after refresh")}, nil
		}
		return retryOutcome("send private card", reply), nil
	}
	return outcome{}, errors.New("Feishu delivery ended without a result")
}

func (bot *Bot) authorization(ctx context.Context, job *delivery) outcome {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	recipients, err := bot.recipients(ctx, job.computerID)
	if err != nil {
		return outcome{state: "pending", reason: "could not recheck Feishu recipient authorization"}
	}
	for _, recipient := range recipients {
		if bot.eligible(recipient) && recipient.OpenID == job.message.ReceiveID && recipient.BindingID == job.bindingID {
			return outcome{}
		}
	}
	return outcome{state: "revoked", reason: "Feishu recipient binding is no longer active or opted in"}
}

func retryOutcome(operation string, result apiResult) outcome {
	state := "failed"
	if result.rateLimited() || result.uncertain() {
		state = "pending"
	}
	return outcome{state: state, reason: result.reason(operation), retryAfter: result.retryAfter, rateLimit: result.rateLimited()}
}
