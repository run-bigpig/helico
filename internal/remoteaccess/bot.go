package remoteaccess

import (
	"context"
	"path/filepath"

	"helico/internal/feishubot"
	"helico/internal/gateway"
)

func (cfg Config) botConfigured() bool {
	return cfg.AppID != "" || cfg.AppSecret != "" || cfg.TenantKey != ""
}

// OpenBot connects the private notification queue to the bindings served by this
// instance. Call it before serving HTTP, then run the worker until shutdown.
func (service *Service) OpenBot() (*feishubot.Bot, error) {
	cfg := service.config
	if !cfg.botConfigured() {
		return nil, nil
	}
	bot, err := feishubot.Open(feishubot.Config{
		Path: filepath.Join(cfg.DataDir, "feishu-bot.sqlite"), WebURL: cfg.Origin,
		AppID: cfg.AppID, AppSecret: cfg.AppSecret, TenantKey: cfg.TenantKey,
		APIBaseURL: cfg.APIBaseURL, HTTPClient: cfg.HTTPClient, Recipients: service.Recipients,
	})
	if err != nil {
		return nil, err
	}
	service.notify = func(ctx context.Context, computerID string, event gateway.FeishuNotification) error {
		return bot.Enqueue(ctx, feishubot.Event{ID: event.ID, ComputerID: computerID, Kind: feishubot.Kind(event.Kind),
			ConversationID: event.ConversationID, RequestID: event.RequestID, TaskID: event.TaskID, OccurredAt: event.OccurredAt})
	}
	return bot, nil
}

func (service *Service) Recipients(_ context.Context, computerID string) ([]feishubot.Recipient, error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	var recipients []feishubot.Recipient
	for _, bound := range service.bindings[computerID] {
		if service.validBinding(bound) && !bound.NotificationsMuted {
			recipients = append(recipients, feishubot.Recipient{AppID: bound.Account.AppID, TenantKey: bound.Account.TenantKey,
				OpenID: bound.Account.OpenID, BindingID: bound.ID, ComputerName: bound.Name})
		}
	}
	return recipients, nil
}
