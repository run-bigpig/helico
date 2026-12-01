package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"helico/internal/attachments"
	"helico/internal/protocol"
	"helico/internal/store"
)

type importTranscript struct {
	items    []chatItem
	messages []store.ChatMessage
}

type historyImageData struct {
	MIMEType      string `json:"mimeType"`
	MIMETypeSnake string `json:"mime_type"`
	Data          string `json:"data"`
}

func (data *historyImageData) isImage() bool {
	return data != nil && (strings.HasPrefix(data.MIMEType, "image/") || strings.HasPrefix(data.MIMETypeSnake, "image/"))
}

type transcriptBuilder struct {
	transcript importTranscript
	positions  map[string]int
	ref        string
	lastAt     int64
	replies    []string
	replyIndex map[string]int
}

func (b *transcriptBuilder) put(id string, at int64, item chatItem) {
	item["id"], item["at"] = id, at
	if index, found := b.positions[id]; found {
		b.transcript.items[index] = item
		return
	}
	b.positions[id] = len(b.transcript.items)
	b.transcript.items = append(b.transcript.items, item)
}

func (b *transcriptBuilder) user(ref, body string, at int64, images []chatImage) {
	if strings.TrimSpace(body) == "" && len(images) == 0 {
		return
	}
	if b.ref != ref {
		b.finish("completed")
		b.ref, b.lastAt = ref, at
	}
	if images == nil {
		images = []chatImage{}
	}
	b.put("u:"+ref, at, chatItem{"kind": "user", "text": body, "images": images})
	b.message("user", body, at)
}

func (b *transcriptBuilder) assistant(id, body string, at int64, reasoning bool) {
	if strings.TrimSpace(body) == "" {
		return
	}
	prefix, kind := "m:", "assistant"
	if reasoning {
		prefix, kind = "r:", "reasoning"
	} else if b.ref != "" {
		if index, exists := b.replyIndex[id]; exists {
			b.replies[index] = body
		} else {
			if b.replyIndex == nil {
				b.replyIndex = make(map[string]int)
			}
			b.replyIndex[id] = len(b.replies)
			b.replies = append(b.replies, body)
		}
	}
	b.put(prefix+id, at, chatItem{"kind": kind, "text": body, "streaming": false})
	b.lastAt = at
}

func (b *transcriptBuilder) tool(id, name string, input json.RawMessage, output *string, status string, at int64) {
	if id == "" {
		return
	}
	var params struct {
		Command, Path, TargetFile string
		FilePath                  string `json:"file_path"`
	}
	_ = json.Unmarshal(input, &params)
	title := name
	for _, option := range []string{params.Command, params.FilePath, params.Path, params.TargetFile} {
		if option != "" {
			title = option
			break
		}
	}
	b.put("t:"+id, at, chatItem{"kind": "tool", "name": name, "title": protocol.ClipText(title, 200),
		"input": printableTranscriptValue(input), "output": output, "status": status, "diffs": []chatDiff{}})
	b.lastAt = at
}

func (b *transcriptBuilder) result(id, body string, at int64, failed bool, images []chatImage) {
	if index, found := b.positions["t:"+id]; found {
		item := b.transcript.items[index]
		status := "done"
		if failed {
			status = "failed"
		}
		item["status"], item["output"] = status, body
		if len(images) > 0 {
			item["images"] = images
		}
	}
	b.lastAt = at
}

func (b *transcriptBuilder) notice(id, body string, at int64) {
	b.put("import:"+id, at, chatItem{"kind": "notice", "level": "warning", "text": body})
}

func (b *transcriptBuilder) finish(status string) {
	if b.ref != "" {
		if len(b.replies) != 0 {
			b.message("assistant", strings.Join(b.replies, "\n\n"), b.lastAt)
		}
		b.put("turn:"+b.ref, b.lastAt, chatItem{"kind": "turn", "state": status, "error": nil, "durationMs": nil, "usage": nil})
	}
	b.ref, b.replies, b.replyIndex = "", nil, nil
}

func (b *transcriptBuilder) message(role, body string, at int64) {
	key := "chat:" + b.ref + ":" + role
	if role == "user" && len(b.transcript.messages) > 0 {
		last := &b.transcript.messages[len(b.transcript.messages)-1]
		if last.EventKey == key {
			last.Text = body
			return
		}
	}
	b.transcript.messages = append(b.transcript.messages, store.ChatMessage{
		Role: role, Text: body, EventKey: key, CreatedAt: at, Complete: true,
	})
}

func printableTranscriptValue(raw json.RawMessage) *string {
	if raw == nil || string(raw) == "null" {
		return nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		value = string(raw)
	}
	return new(protocol.ClipText(value, 20_000))
}

func (s *Server) importImages(ctx context.Context, b *transcriptBuilder, raw json.RawMessage, cwd string, at int64) []chatImage {
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		var content struct{ Parts []json.RawMessage }
		if json.Unmarshal(raw, &content) != nil {
			return nil
		}
		blocks = content.Parts
	}
	var images []chatImage
	for _, raw := range blocks {
		var block piHistoryBlock
		if json.Unmarshal(raw, &block) != nil {
			continue
		}
		if !strings.Contains(block.Type, "image") && !block.InlineData.isImage() && !block.InlineDataSnake.isImage() {
			continue
		}
		image, err := importedImageBytes(block, cwd)
		if err == nil {
			var info attachments.Info
			info, err = s.attachments.Put(ctx, image, false)
			if err == nil {
				images = append(images, chatImage{ID: info.ID, Width: info.Width, Height: info.Height})
			}
		}
		if err != nil {
			id := fmt.Sprintf("image:%x", sha256.Sum256(encodeJSON(block)))
			b.notice(id, "导入的图片无法读取，原消息的文字已保留。", at)
		}
	}
	return images
}

func importedImageBytes(block piHistoryBlock, cwd string) ([]byte, error) {
	data, path := block.Data, block.URL
	if data == "" {
		data = block.Source.Data
	}
	for _, inline := range []*historyImageData{block.InlineData, block.InlineDataSnake} {
		if data == "" && inline.isImage() {
			data = inline.Data
		}
	}
	for _, raw := range []json.RawMessage{block.ImageURL, block.ImageURLCamel} {
		if path == "" && len(raw) != 0 && json.Unmarshal(raw, &path) != nil {
			var source struct{ URL string }
			_ = json.Unmarshal(raw, &source)
			path = source.URL
		}
	}
	if path == "" {
		path = block.Path
	}
	if path == "" {
		path = block.Source.Path
	}
	if data == "" && strings.HasPrefix(path, "data:image/") {
		_, data, _ = strings.Cut(path, ",")
	}
	if data != "" {
		if len(data) > base64.StdEncoding.EncodedLen(attachments.MaxBytes) {
			return nil, fmt.Errorf("image exceeds import limit")
		}
		return base64.StdEncoding.DecodeString(data)
	}
	if path == "" {
		return nil, fmt.Errorf("image has no local source")
	}
	parsed, err := url.Parse(path)
	if !filepath.IsAbs(path) && err == nil && parsed.Scheme != "" {
		if parsed.Scheme != "file" || parsed.User != nil || parsed.Host != "" && parsed.Host != "localhost" {
			return nil, fmt.Errorf("image is not stored locally")
		}
		path = filepath.FromSlash(parsed.Path)
		if runtime.GOOS == "windows" && len(path) > 2 && path[2] == ':' {
			path = path[1:]
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	return readTranscriptImageFile(path)
}

func readTranscriptImageFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > attachments.MaxBytes {
		return nil, fmt.Errorf("unsupported image file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > attachments.MaxBytes {
		return nil, fmt.Errorf("unsupported image file")
	}
	data, err := io.ReadAll(io.LimitReader(file, attachments.MaxBytes+1))
	if len(data) > attachments.MaxBytes {
		return nil, fmt.Errorf("image exceeds import limit")
	}
	return data, err
}
