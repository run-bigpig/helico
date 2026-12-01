package channels

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"helico/internal/protocol"
)

type slackEnvelope struct {
	Type       string `json:"type"`
	EnvelopeID string `json:"envelope_id"`
	Payload    struct {
		EventID string `json:"event_id"`
		TeamID  string `json:"team_id"`
		Event   struct {
			Type        string `json:"type"`
			Subtype     string `json:"subtype"`
			ChannelType string `json:"channel_type"`
			User        string `json:"user"`
			BotID       string `json:"bot_id"`
			Text        string `json:"text"`
			TS          string `json:"ts"`
			ThreadTS    string `json:"thread_ts"`
			Channel     string `json:"channel"`
			Team        string `json:"team"`
			UserTeam    string `json:"user_team"`
			Files       []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				MIME string `json:"mimetype"`
				Size int64  `json:"size"`
				URL  string `json:"url_private"`
			} `json:"files"`
		} `json:"event"`
	} `json:"payload"`
}

type slackReply struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error"`
	TeamID string `json:"team_id"`
	Team   string `json:"team"`
	UserID string `json:"user_id"`
	URL    string `json:"url"`
	TS     string `json:"ts"`
}

var (
	slackMention = regexp.MustCompile(`<@([A-Z0-9]+)(\|[^>]*)?>`)
	slackChannel = regexp.MustCompile(`<#[A-Z0-9]+\|([^>]*)>`)
	slackGroup   = regexp.MustCompile(`<!(here|channel|everyone)(\|[^>]*)?>`)
	slackLink    = regexp.MustCompile(`<((https?|mailto):[^|>]+)\|([^>]*)>`)
	slackURL     = regexp.MustCompile(`<((https?|mailto):[^>]+)>`)
	slackSpaces  = regexp.MustCompile(`[ \t]+`)
	slackEscapes = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
)

func slackText(text, bot string) string {
	text = slackMention.ReplaceAllStringFunc(text, func(match string) string {
		id := slackMention.FindStringSubmatch(match)[1]
		if id == bot {
			return ""
		}
		return "@" + id
	})
	text = slackChannel.ReplaceAllString(text, "#$1")
	text = slackGroup.ReplaceAllString(text, "@$1")
	text = slackLink.ReplaceAllString(text, "$3 ($1)")
	text = slackURL.ReplaceAllString(text, "$1")
	return strings.TrimSpace(slackSpaces.ReplaceAllString(slackEscapes.Replace(text), " "))
}

func newSlack(ctx context.Context, channel Channel, emit Emit, options platformOptions) Connector {
	c := newConnector(ctx, channel, emit)
	if options.api == "" {
		options.api = "https://slack.com/api"
	}
	if len(options.fileHosts) == 0 {
		options.fileHosts = []string{"files.slack.com"}
	}
	appToken, botToken := channel.Credentials["appToken"], channel.Credentials["botToken"]
	call := func(ctx context.Context, method, token string, body any) (slackReply, *int64) {
		var reply slackReply
		status, headers, _ := callJSON(ctx, http.MethodPost, options.api+"/"+method, body, bearer(token), &reply)
		if status == http.StatusTooManyRequests {
			return reply, retryAfter(headers, "Retry-After")
		}
		return reply, nil
	}
	c.deliver = func(ctx context.Context, job Delivery) DeliverResult {
		method := "chat.postMessage"
		body := map[string]any{"channel": job.Place}
		if job.Op == "react" {
			method = "reactions.add"
			body["timestamp"], body["name"] = job.Target, job.Emoji
		} else {
			body["text"], body["mrkdwn"] = value(job.Text), true
			body["unfurl_links"], body["unfurl_media"] = false, false
			if job.Thread != nil {
				body["thread_ts"] = *job.Thread
			}
		}
		reply, retry := call(ctx, method, botToken, body)
		if retry != nil {
			return DeliverResult{RetryAfterMS: retry, Error: stringValue("ratelimited")}
		}
		if reply.OK || reply.Error == "already_reacted" {
			return DeliverResult{OK: true, PlatformID: stringValue(reply.TS)}
		}
		return DeliverResult{Error: stringValue(first(reply.Error, "bad reply"))}
	}
	c.picture = func(ctx context.Context, ref string) ([]byte, error) {
		address := c.file(ref)
		parsed, err := url.Parse(address)
		if err != nil || parsed.User != nil || !slices.Contains(options.fileHosts, parsed.Host) ||
			(parsed.Scheme != "https" && !(strings.HasPrefix(options.api, "http://") && parsed.Scheme == "http")) {
			return nil, errors.New("file is not on the platform")
		}
		return download(ctx, address, bearer(botToken), true)
	}
	c.run(options.retry, func(connected func()) string {
		who, _ := call(c.ctx, "auth.test", botToken, struct{}{})
		if !who.OK || who.TeamID == "" || who.UserID == "" {
			if slackFatal(who.Error) {
				return "bot token: " + who.Error
			}
			return ""
		}
		opened, _ := call(c.ctx, "apps.connections.open", appToken, struct{}{})
		if !opened.OK || opened.URL == "" {
			if slackFatal(opened.Error) {
				return "app token: " + opened.Error
			}
			return ""
		}
		ws, err := dialPlatform(c.ctx, opened.URL)
		if err != nil {
			return ""
		}
		defer ws.CloseNow()
		connCtx, done := context.WithCancel(c.ctx)
		defer done()
		go pingSocket(connCtx, ws)
		for {
			_, body, err := ws.Read(connCtx)
			if err != nil {
				return ""
			}
			var envelope slackEnvelope
			if json.Unmarshal(body, &envelope) != nil {
				continue
			}
			switch envelope.Type {
			case "hello":
				connected()
				c.state("connected", "", who.TeamID, who.Team, who.UserID)
			case "disconnect":
				return ""
			default:
				if envelope.EnvelopeID != "" {
					c.receive(c.slackEvent(envelope, who.UserID), func() {
						_ = sendJSON(connCtx, ws, map[string]string{"envelope_id": envelope.EnvelopeID})
					})
				}
			}
		}
	})
	return c
}

func slackFatal(code string) bool {
	switch code {
	case "invalid_auth", "not_authed", "account_inactive", "token_revoked", "token_expired", "missing_scope", "not_allowed_token_type", "invalid_token":
		return true
	}
	return false
}

func (c *socketConnector) slackEvent(envelope slackEnvelope, bot string) *Incoming {
	origin := envelope.Payload.Event
	kind := ""
	switch {
	case origin.Type == "app_mention":
		kind = "mention"
	case origin.Type == "message" && origin.ChannelType == "im":
		kind = "direct"
	}
	if envelope.Type != "events_api" || kind == "" || (origin.Subtype != "" && origin.Subtype != "file_share") {
		return nil
	}
	event := &Incoming{
		EventKey: envelope.Payload.EventID, Kind: kind, Tenant: first(origin.UserTeam, origin.Team, envelope.Payload.TeamID),
		Place: origin.Channel, MessageID: origin.TS, User: origin.User, Ignorable: origin.BotID != "" || origin.User == bot,
		Text: protocol.ClipText(slackText(origin.Text, bot), 40_000), Images: []ImageRef{},
	}
	if origin.ThreadTS != origin.TS {
		event.Thread = stringValue(origin.ThreadTS)
	}
	for _, file := range origin.Files {
		if !strings.HasPrefix(file.MIME, "image/") || file.URL == "" || !validRef(file.ID) || file.Size < 0 || len(event.Images) == 32 {
			event.OtherFiles++
			continue
		}
		c.rememberFile(file.ID, file.URL)
		event.Images = append(event.Images, ImageRef{file.ID, protocol.ClipText(first(file.Name, file.ID), 300), file.MIME, file.Size})
	}
	return event
}

func first(values ...string) string {
	for _, candidate := range values {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}
