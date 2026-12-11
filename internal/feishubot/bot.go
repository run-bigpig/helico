package feishubot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

type Config struct {
	Path, AppID, AppSecret, TenantKey, WebURL string
	APIBaseURL                                string
	HTTPClient                                *http.Client
	Recipients                                func(context.Context, string) ([]Recipient, error)
}

type Recipient struct {
	AppID, TenantKey, OpenID, BindingID, ComputerName string
}

type Kind string

const (
	ApprovalRequired Kind = "approval_required"
	AnswerRequired   Kind = "answer_required"
	TaskCompleted    Kind = "task_completed"
	ExecutionFailed  Kind = "execution_failed"
)

type Event struct {
	ID             string    `json:"id"`
	ComputerID     string    `json:"computerId"`
	Kind           Kind      `json:"kind"`
	ConversationID string    `json:"conversationId,omitempty"`
	RequestID      string    `json:"requestId,omitempty"`
	TaskID         string    `json:"taskId,omitempty"`
	OccurredAt     time.Time `json:"occurredAt"`
}

type Bot struct {
	db         *sql.DB
	webURL     url.URL
	appID      string
	tenantKey  string
	recipients func(context.Context, string) ([]Recipient, error)
	api        feishuAPI
	wake       chan struct{}
	running    atomic.Bool
}

const schema = `
CREATE TABLE IF NOT EXISTS bot_events (
	app_id TEXT NOT NULL,
	tenant_key TEXT NOT NULL,
	computer_id TEXT NOT NULL,
	event_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	occurred_at INTEGER NOT NULL,
	web_url TEXT NOT NULL,
	PRIMARY KEY (app_id, tenant_key, computer_id, event_id)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS bot_deliveries (
	uuid TEXT PRIMARY KEY NOT NULL,
	app_id TEXT NOT NULL,
	tenant_key TEXT NOT NULL,
	computer_id TEXT NOT NULL,
	event_id TEXT NOT NULL,
	open_id TEXT NOT NULL,
	binding_id TEXT NOT NULL,
	content TEXT NOT NULL,
	next_attempt INTEGER NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	first_post INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'pending',
	last_error TEXT NOT NULL DEFAULT '',
	message_id TEXT NOT NULL DEFAULT '',
	UNIQUE (app_id, tenant_key, computer_id, event_id, open_id),
	FOREIGN KEY (app_id, tenant_key, computer_id, event_id) REFERENCES bot_events
);
CREATE INDEX IF NOT EXISTS bot_deliveries_pending ON bot_deliveries
	(app_id, tenant_key, next_attempt) WHERE state = 'pending';
CREATE TABLE IF NOT EXISTS bot_rate_limit (
	app_id TEXT NOT NULL,
	tenant_key TEXT NOT NULL,
	not_before INTEGER NOT NULL,
	PRIMARY KEY (app_id, tenant_key)
) WITHOUT ROWID;`

func Open(config Config) (*Bot, error) {
	if config.Path == "" || !validID(config.AppID) || !validID(config.TenantKey) ||
		strings.TrimSpace(config.AppSecret) == "" || config.Recipients == nil {
		return nil, errors.New("Feishu bot requires queue path, app ID, app secret, tenant key and recipient resolver")
	}
	webURL, err := parseURL(config.WebURL)
	if err != nil || webURL.Scheme != "https" {
		return nil, errors.New("Feishu bot requires an HTTPS web URL without credentials, query or fragment")
	}
	if webURL.Path == "" {
		webURL.Path = "/"
	}
	api, err := newFeishuAPI(config)
	if err != nil {
		return nil, err
	}
	path, err := filepath.Abs(config.Path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	location := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	if filepath.VolumeName(path) != "" {
		location.Path = "/" + location.Path
	}
	location.RawQuery = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA journal_mode = WAL; " + schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize Feishu bot queue: %w", err)
	}
	return &Bot{
		db: db, webURL: webURL, appID: config.AppID, tenantKey: config.TenantKey,
		recipients: config.Recipients, api: api, wake: make(chan struct{}, 1),
	}, nil
}

func (bot *Bot) Close() error { return bot.db.Close() }

func parseURL(value string) (url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || strings.ContainsAny(value, "?#\\") ||
		strings.HasPrefix(parsed.Path, "//") {
		return url.URL{}, errors.New("invalid endpoint URL")
	}
	return *parsed, nil
}

func validID(value string) bool {
	return value != "" && len(value) <= 256 && utf8.ValidString(value) &&
		strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) == -1
}

func (event Event) validate() error {
	if !validID(event.ID) || !validID(event.ComputerID) || event.OccurredAt.IsZero() {
		return errors.New("Feishu notification requires valid event ID, computer ID and occurrence time")
	}
	for _, value := range []string{event.ConversationID, event.TaskID} {
		if value != "" && !validID(value) {
			return errors.New("invalid Feishu notification resource reference")
		}
	}
	if event.RequestID != "" && (!utf8.ValidString(event.RequestID) || utf8.RuneCountInString(event.RequestID) > 200 ||
		strings.IndexFunc(event.RequestID, unicode.IsControl) != -1) {
		return errors.New("invalid Feishu notification request ID")
	}
	switch event.Kind {
	case ApprovalRequired, AnswerRequired:
		if event.ConversationID != "" && event.RequestID != "" {
			return nil
		}
	case TaskCompleted:
		if event.TaskID != "" {
			return nil
		}
	case ExecutionFailed:
		if event.TaskID != "" || event.ConversationID != "" {
			return nil
		}
	default:
		return errors.New("unsupported Feishu notification kind")
	}
	return errors.New("Feishu notification is missing its target resource")
}

func (bot *Bot) eligible(recipient Recipient) bool {
	return recipient.AppID == bot.appID && recipient.TenantKey == bot.tenantKey &&
		validID(recipient.OpenID) && validID(recipient.BindingID)
}

func (bot *Bot) Enqueue(ctx context.Context, event Event) error {
	if err := event.validate(); err != nil {
		return err
	}
	var exists bool
	err := bot.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bot_events
		WHERE app_id = ? AND tenant_key = ? AND computer_id = ? AND event_id = ?)`,
		bot.appID, bot.tenantKey, event.ComputerID, event.ID).Scan(&exists)
	if err != nil || exists {
		return err
	}
	recipients, err := bot.recipients(ctx, event.ComputerID)
	if err != nil {
		return fmt.Errorf("resolve Feishu notification recipients: %w", err)
	}
	tx, err := bot.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	insert, err := tx.ExecContext(ctx, `INSERT INTO bot_events
		(app_id, tenant_key, computer_id, event_id, kind, occurred_at, web_url) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`, bot.appID, bot.tenantKey, event.ComputerID, event.ID, event.Kind,
		event.OccurredAt.UnixMilli(), bot.webURL.String())
	if err != nil {
		return err
	}
	inserted, err := insert.RowsAffected()
	if err != nil || inserted == 0 {
		return err
	}
	now := time.Now().UnixMilli()
	for _, recipient := range recipients {
		if !bot.eligible(recipient) {
			continue
		}
		messageUUID, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		content, err := bot.card(event, recipient.ComputerName)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO bot_deliveries
			(uuid, app_id, tenant_key, computer_id, event_id, open_id, binding_id, content, next_attempt)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (app_id, tenant_key, computer_id, event_id, open_id) DO NOTHING`,
			messageUUID.String(), bot.appID, bot.tenantKey, event.ComputerID, event.ID, recipient.OpenID, recipient.BindingID, content, now)
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	select {
	case bot.wake <- struct{}{}:
	default:
	}
	return nil
}
