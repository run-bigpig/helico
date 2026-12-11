package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"

	"helico/internal/attachments"
)

var base64Chunk = regexp.MustCompile(`^[A-Za-z0-9+/]*={0,2}$`)

func (s *Server) attachmentStorage(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if err := validateEmptyObjectParams(raw); err != nil {
		return nil, err
	}
	if method == "attachments.usage" {
		return s.attachments.Usage(ctx, s.db)
	}
	return s.attachments.Sweep(ctx, s.db, nil)
}

func (s *Server) readAttachment(method string, raw json.RawMessage) (any, error) {
	var issues taskParamIssues
	fields := issues.params(raw)
	if err := issues.err(); err != nil {
		return nil, err
	}
	id := issues.format(fields["id"], []any{"id"}, attachments.ID, "regex")
	if method == "attachments.stat" {
		if err := issues.err(); err != nil {
			return nil, err
		}
		return s.attachments.Stat(id)
	}
	offset := issues.integer(fields["offset"], []any{"offset"}, 0, 0)
	length := issues.integer(fields["length"], []any{"length"}, 1, attachments.MaxChunk)
	if err := issues.err(); err != nil {
		return nil, err
	}
	data, err := s.attachments.Read(id, offset, int(length))
	if err != nil {
		return nil, err
	}
	return map[string][]byte{"data": data}, nil
}

func (s *Server) uploadAttachment(ctx context.Context, c *client, method string, raw json.RawMessage) (any, error) {
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	if method == "attachments.begin" {
		size := issues.integer(fields["size"], []any{"size"}, 1, attachments.MaxBytes)
		if err := issues.err(); err != nil {
			return nil, err
		}
		id, err := c.uploads.Begin(int(size))
		if err != nil {
			return nil, err
		}
		if c.gateway {
			c.mobileUploads.Store(id, struct{}{})
		}
		return map[string]string{"uploadId": id}, nil
	}
	uploadID := issues.text(fields["uploadId"], []any{"uploadId"}, 1, 64, false)
	if method == "attachments.append" {
		offset := issues.integer(fields["offset"], []any{"offset"}, 0, 0)
		dataPath := []any{"data"}
		var chunk string
		if value := issues.text(fields["data"], dataPath, 0, base64.StdEncoding.EncodedLen(attachments.MaxChunk), false); value != nil {
			chunk = issues.matchFormat(*value, dataPath, base64Chunk, "regex")
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		encoded := strings.TrimRight(chunk, "=")
		// The existing wire decoder accepts unpadded data and ignores trailing partial bytes.
		if len(encoded)%4 == 1 {
			encoded = encoded[:len(encoded)-1]
		}
		data, err := base64.RawStdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, invalid("invalid attachment chunk")
		}
		if err := c.uploads.Append(*uploadID, offset, data); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	}
	if method == "attachments.commitText" {
		conversationID := issues.format(fields["conversationId"], []any{"conversationId"}, taskParamUUID, "uuid")
		if err := issues.err(); err != nil {
			return nil, err
		}
		if _, err := s.db.Conversation(ctx, conversationID); err != nil {
			return nil, err
		}
		data, err := c.uploads.Take(*uploadID)
		if err != nil {
			return nil, err
		}
		path, err := s.attachments.PutText(ctx, conversationID, data)
		if err != nil {
			return nil, err
		}
		return map[string]string{"path": path}, nil
	}
	if err := issues.err(); err != nil {
		return nil, err
	}
	if c.gateway {
		c.mobileUploads.Delete(*uploadID)
	}
	data, err := c.uploads.Take(*uploadID)
	if err != nil {
		return nil, err
	}
	return s.attachments.Put(ctx, data, false)
}
