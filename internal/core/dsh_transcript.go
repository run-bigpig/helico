package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"helico/internal/agenthistory"
)

var (
	dshHistoryName       = regexp.MustCompile(`^session(?:\.v([1-9]\d*))?\.jsonl(?:\.zstd)?$`)
	dshHistoryAttachment = regexp.MustCompile(`(?i)^sha256:([a-f0-9]{64})$`)
)

func preferredDSHHistory(path string) bool {
	generation := func(name string) int {
		parts := dshHistoryName.FindStringSubmatch(name)
		if len(parts) == 0 {
			return -1
		}
		number, _ := strconv.Atoi(parts[1])
		return number
	}
	name := filepath.Base(path)
	current := generation(name)
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return true
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		next := generation(entry.Name())
		if next > current || next == current && strings.HasSuffix(name, ".zstd") && strings.HasSuffix(entry.Name(), ".jsonl") {
			return false
		}
	}
	return true
}

func dshHistoryImageParts(raw json.RawMessage, file string) json.RawMessage {
	var parts []agenthistory.Object
	if json.Unmarshal(raw, &parts) != nil {
		return raw
	}
	for _, part := range parts {
		if part.Text("type") != "image" {
			continue
		}
		attachment := part.Fields("attachment").Text("attachmentId")
		if match := dshHistoryAttachment.FindStringSubmatch(attachment); len(match) == 2 {
			hex := match[1]
			root := filepath.Join(file, "..", "..", "..", "..")
			part["path"] = encodeJSON(filepath.Join(root, "attachments", "v1", "objects", hex[:2], hex))
		}
	}
	return encodeJSON(parts)
}

func (s *Server) projectDSHHistory(ctx context.Context, b *transcriptBuilder, file string, modified int64, records []agenthistory.Object, summary bool) (nativeSession, error) {
	if len(records) == 0 {
		return nativeSession{}, nil
	}
	header := records[0]
	id, cwd := header.Text("id"), header.Text("cwd")
	var depth int
	_ = json.Unmarshal(header["delegationDepth"], &depth)
	if header.Text("type") != "session" || id == "" || cwd == "" || header.Text("origin") == "subagent" || depth > 0 {
		return nativeSession{}, nil
	}
	var version int
	if json.Unmarshal(header["version"], &version) != nil || string(header["version"]) == "null" || version < 0 || version > 4 {
		return nativeSession{}, fmt.Errorf("unsupported DSH transcript version %s", header["version"])
	}
	started := agenthistory.ParseTime(header["createdAt"], modified)
	for _, row := range records[1:] {
		kind := row.Text("type")
		var position int64
		switch kind {
		case "user/message", "assistant/message", "tool/call", "tool/result":
			if json.Unmarshal(row["seq"], &position) != nil || string(row["seq"]) == "null" ||
				position > 9_007_199_254_740_991 || position < -9_007_199_254_740_991 {
				return nativeSession{}, fmt.Errorf("DSH transcript record %s has no valid sequence", kind)
			}
		}
		if summary && kind != "user/message" {
			continue
		}
		ref := strconv.FormatInt(position, 10)
		at := agenthistory.ParseTime(row["time"], started)
		data := row.Fields("data")
		message := data.Fields("message")
		content := message["content"]
		if content == nil {
			content = data["content"]
		}
		switch kind {
		case "user/message":
			if data.Fields("source").Text("kind") != "user" {
				continue
			}
			var images []chatImage
			if !summary {
				images = s.importImages(ctx, b, dshHistoryImageParts(data["content"], file), cwd, at)
			}
			b.user(ref, fileHistoryText(data["content"]), at, images)
		case "assistant/message":
			var parts []agenthistory.Object
			_ = json.Unmarshal(content, &parts)
			for index, part := range parts {
				partID := fmt.Sprintf("%s:%d", ref, index)
				switch part.Text("type") {
				case "text":
					b.assistant(partID, part.Text("text"), at, false)
				case "reasoning", "thinking":
					text := part.Text("text")
					if text == "" {
						text = part.Text("thinking")
					}
					b.assistant(partID, text, at, true)
				case "tool-call":
					call := part.Text("id")
					if call == "" {
						call = part.Text("callId")
					}
					b.tool(call, part.Text("name"), agenthistory.EmbeddedJSON(part["arguments"]), nil, "interrupted", at)
				}
			}
		case "tool/call":
			b.tool(data.Text("callId"), data.Text("name"), agenthistory.EmbeddedJSON(data["arguments"]), nil, "interrupted", at)
		case "tool/result":
			call := message.Text("toolCallId")
			if call == "" {
				call = message.Text("callId")
			}
			if call == "" {
				call = data.Text("callId")
			}
			output := fileHistoryText(content)
			if output == "" {
				output = derefText(printableTranscriptValue(content))
			}
			images := s.importImages(ctx, b, dshHistoryImageParts(content, file), cwd, at)
			b.result(call, output, at, string(message["isError"]) == "true" || string(data["isError"]) == "true", images)
		case "turn/end":
			status := "completed"
			if data.Text("reason") == "interrupted" || string(data["interrupted"]) == "true" {
				status = "interrupted"
			} else if data.Text("reason") == "error" {
				status = "failed"
			}
			b.finish(status)
		}
	}
	return nativeSession{path: file, resumeID: id, externalSession: externalSession{
		Agent: "dsh", SessionID: id, CWD: cwd, StartedAt: started, UpdatedAt: modified, Continuation: "native",
	}}, nil
}
