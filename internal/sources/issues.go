package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
	"helico/internal/plugins"
	"helico/internal/protocol"
	"helico/internal/store"
)

type IssuePreview struct {
	Issue             protocol.SourceIssue    `json:"issue"`
	Snapshot          protocol.SourceSnapshot `json:"snapshot"`
	ImagesDeferred    int                     `json:"imagesDeferred"`
	CommentsSupported bool                    `json:"commentsSupported"`
}

type sourceConnection struct {
	provider    plugins.Source
	settings    map[string]string
	credential  *store.Credential
	account     *string
	state       *inboxState
	toolScopes  []string
	fingerprint string
}

func (s *Service) requireSource(ctx context.Context, ref Ref) (sourceConnection, error) {
	provider, config, credential, status, state, err := s.ready(ctx, ref, false)
	if err != nil {
		return sourceConnection{}, err
	}
	if credential == nil || state.ctx.Err() != nil {
		return sourceConnection{}, &plugin.Problem{Code: "not-configured", Message: ref.Provider + " is not set up and signed in"}
	}
	return sourceConnection{provider: provider, settings: config.Settings, credential: credential, account: status.Account, state: state,
		toolScopes: config.ToolGrant.allowed(provider, config.Settings, credential), fingerprint: connectionFingerprint(provider, config.Settings, credential)}, nil
}

func (s *Service) runIssueCall(ctx context.Context, connection sourceConnection, operation pluginv1.Operation, params map[string]any) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	if err := connection.state.ctx.Err(); err != nil {
		return nil, &plugin.Problem{Code: "changing", Message: "source changed"}
	}
	stop := context.AfterFunc(connection.state.ctx, cancel)
	defer stop()
	params["source"] = connection.provider.ID
	if operation != pluginv1.Operation_OPERATION_NORMALIZE_KEY {
		params["settings"], params["credential"] = connection.settings, connection.credential
	}
	raw, err := s.registry.SourceCall(ctx, connection.provider, operation, params, nil)
	if connection.state.ctx.Err() != nil {
		return nil, &plugin.Problem{Code: "changing", Message: "source changed"}
	}
	return raw, err
}

func (s *Service) normalizeKey(ctx context.Context, connection sourceConnection, key string) (string, error) {
	raw, err := s.runIssueCall(ctx, connection, pluginv1.Operation_OPERATION_NORMALIZE_KEY, map[string]any{"key": key})
	if err != nil {
		return "", err
	}
	var result string
	if json.Unmarshal(raw, &result) != nil || !protocol.IssueKey.MatchString(result) {
		return "", &plugin.Problem{Code: "invalid-key", Message: "not an issue key: " + key}
	}
	return result, nil
}

func (s *Service) Issue(ctx context.Context, ref Ref, key string, images bool) (IssuePreview, error) {
	connection, err := s.requireSource(ctx, ref)
	if err != nil {
		return IssuePreview{}, err
	}
	key, err = s.normalizeKey(ctx, connection, key)
	if err != nil {
		return IssuePreview{}, err
	}
	return s.fetch(ctx, connection, key, images, true)
}

var sourceImageReference = regexp.MustCompile(`\(helico-source-image:([A-Za-z0-9][A-Za-z0-9_-]{0,159})\)`)

func bindSourceImages(markdown string, references map[string]string) string {
	if len(references) == 0 {
		return markdown
	}
	return sourceImageReference.ReplaceAllStringFunc(markdown, func(link string) string {
		reference := strings.TrimSuffix(strings.TrimPrefix(link, "(helico-source-image:"), ")")
		if id := references[reference]; id != "" {
			return "(helico-attachment:" + id + ")"
		}
		return link
	})
}

func (s *Service) fetch(ctx context.Context, connection sourceConnection, key string, images, preview bool) (IssuePreview, error) {
	params := map[string]any{"key": key}
	if !images {
		params["images"] = false
	}
	raw, err := s.runIssueCall(ctx, connection, pluginv1.Operation_OPERATION_FETCH, params)
	if err != nil {
		return IssuePreview{}, err
	}
	var response struct {
		protocol.SourceIssue
		InlineMarkdown string
		Markdown       string
		ImagesDeferred int
		CommentState   json.RawMessage
		Images         []struct {
			Name      string
			Base64    []byte
			Reference string
		}
	}
	if json.Unmarshal(raw, &response) != nil {
		return IssuePreview{}, errors.New("invalid issue detail")
	}
	response.Title = protocol.ClipText(response.Title, 200)
	if !response.SourceIssue.Valid() || response.ImagesDeferred < 0 || response.ImagesDeferred > 1000 {
		return IssuePreview{}, errors.New("source returned invalid issue metadata")
	}
	now := time.Now().UnixMilli()
	snapshot := protocol.SourceSnapshot{FetchedAt: now, Images: []protocol.TaskImage{}}
	if images {
		snapshot.ImagesFetchedAt = &now
		response.ImagesDeferred = 0
	}
	if hasCommentState(response.CommentState) {
		snapshot.CommentState = response.CommentState
	}
	seen := map[string]bool{}
	references := map[string]string{}
	total, lost := 0, 0
	for i, image := range response.Images {
		total += len(image.Base64)
		if i >= 20 || total > 50*1024*1024 {
			lost++
			continue
		}
		info, err := s.attachments.Put(ctx, image.Base64, preview)
		if err != nil {
			lost++
			continue
		}
		if image.Reference != "" {
			references[image.Reference] = info.ID
		}
		if !seen[info.ID] {
			name := strings.Map(func(character rune) rune {
				if character < 32 || character == 127 || character >= 0x202a && character <= 0x202e ||
					character >= 0x2066 && character <= 0x2069 {
					return ' '
				}
				return character
			}, image.Name)
			snapshot.Images = append(snapshot.Images, protocol.TaskImage{
				ID: info.ID, Name: protocol.ClipText(strings.TrimSpace(name), 120), Width: info.Width, Height: info.Height,
			})
			seen[info.ID] = true
		}
	}
	note := ""
	if lost > 0 {
		note = fmt.Sprintf("\n\n（还有 %d 张图片没能保存）", lost)
	}
	snapshot.Markdown = protocol.ClipText(response.Markdown, 50_000-len([]rune(note))) + note
	if len(references) > 0 {
		snapshot.ImageReferences = references
	}
	if response.InlineMarkdown != "" {
		body := bindSourceImages(response.InlineMarkdown, references)
		snapshot.InlineMarkdown = protocol.ClipText(body, 50_000-len([]rune(note))) + note
	}
	return IssuePreview{Issue: response.SourceIssue, Snapshot: snapshot, ImagesDeferred: response.ImagesDeferred,
		CommentsSupported: connection.provider.CommentSync == 1}, nil
}
