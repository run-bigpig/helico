package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"helico/internal/agenthistory"
	"helico/internal/protocol"
)

var codeBuddyImageNote = regexp.MustCompile(`(?s)^\s*<image_local_path>.*</image_local_path>\s*$`)

var codeBuddyImageExtensions = map[string]string{
	"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp",
	"image/svg+xml": "svg", "image/bmp": "bmp", "image/tiff": "tiff",
}

func codeBuddyHistoryPrompt(parts []agenthistory.Object) string {
	var text strings.Builder
	for _, part := range parts {
		if body := part.Text("text"); part.Text("type") == "input_text" && !codeBuddyImageNote.MatchString(body) {
			text.WriteString(body)
		}
	}
	body := text.String()
	head := strings.TrimSpace(body)
	if strings.HasPrefix(head, "<command-message>") || strings.HasPrefix(head, "<command-name>") {
		if name := claudeHistoryCommand.FindStringSubmatch(body); len(name) > 1 {
			invocation := "/" + strings.TrimSpace(name[1])
			if args := claudeHistoryCommandArgs.FindStringSubmatch(body); len(args) > 1 {
				invocation += " " + strings.TrimSpace(args[1])
			}
			return strings.TrimSpace(invocation)
		}
	}
	return body
}

func (s *Server) codeBuddyHistoryImages(ctx context.Context, builder *transcriptBuilder, content []agenthistory.Object, at int64) []chatImage {
	var images []chatImage
	for _, part := range content {
		if part.Text("type") != "image_blob_ref" {
			continue
		}
		id, extension := part.Text("blob_id"), codeBuddyImageExtensions[part.Text("mime")]
		digest, err := hex.DecodeString(id)
		if err == nil && len(digest) == sha256.Size && id == strings.ToLower(id) && extension != "" {
			path := filepath.Join(s.cliHistoryHome("codebuddy"), "blobs", id[:2], id+"."+extension)
			data, err := readTranscriptImageFile(path)
			if checksum := sha256.Sum256(data); err == nil && slices.Equal(checksum[:], digest) {
				if image, err := s.attachments.Put(ctx, data, false); err == nil {
					images = append(images, chatImage{ID: image.ID, Width: image.Width, Height: image.Height})
					continue
				}
			}
		}
		fault := sha256.Sum256(encodeJSON(part))
		builder.notice("image:"+hex.EncodeToString(fault[:]), "导入的图片无法读取，原消息的文字已保留。", at)
	}
	return images
}

func (s *Server) projectCodeBuddyHistory(ctx context.Context, builder *transcriptBuilder, file string, modified int64, records []agenthistory.Object, summary bool) nativeSession {
	titleKeys := map[string]string{"custom-title": "customTitle", "ai-title": "aiTitle", "topic": "topic"}
	titles := map[string]string{}
	var cwd string
	var started int64
	for i, row := range records {
		kind := row.Text("type")
		if key := titleKeys[kind]; key != "" {
			title := strings.TrimSpace(row.Text(key))
			if title != "" && (kind == "custom-title" || title != "(No content)" && title != "/compact") {
				titles[kind] = title
			}
			continue
		}
		if !slices.Contains([]string{"message", "reasoning", "function_call", "function_call_result"}, kind) {
			continue
		}
		at := agenthistory.ParseTime(row["timestamp"], modified)
		if cwd == "" {
			cwd = row.Text("cwd")
		}
		if started == 0 {
			started = at
		}
		if summary && (kind != "message" || row.Text("role") != "user") {
			continue
		}
		id := row.Text("id")
		if id == "" {
			id = kind + ":" + strconv.Itoa(i)
		}
		switch kind {
		case "message":
			parts := row.List("content")
			switch row.Text("role") {
			case "user":
				if string(row.Fields("providerData")["isMeta"]) == "true" {
					continue
				}
				prompt := codeBuddyHistoryPrompt(parts)
				var images []chatImage
				if !summary {
					images = s.codeBuddyHistoryImages(ctx, builder, parts, at)
				}
				if prompt == "" && len(images) == 0 && slices.ContainsFunc(parts, func(part agenthistory.Object) bool { return part.Text("type") == "image_blob_ref" }) {
					prompt = "[图片]"
				}
				builder.user(id, prompt, at, images)
			case "assistant":
				builder.assistant(id, codeBuddyPartText(parts, "output_text"), at, false)
			}
		case "reasoning":
			parts := row.List("rawContent")
			if len(parts) == 0 {
				parts = row.List("content")
			}
			builder.assistant(id, codeBuddyPartText(parts, ""), at, true)
		case "function_call":
			name, input := row.Text("name"), agenthistory.EmbeddedJSON(row["arguments"])
			for name == "DeferExecuteTool" {
				var args agenthistory.Object
				_ = json.Unmarshal(input, &args)
				if args.Text("toolName") == "" {
					break
				}
				name, input = args.Text("toolName"), args["params"]
			}
			if server, method, found := strings.Cut(strings.TrimPrefix(name, "mcp__"), "__"); strings.HasPrefix(name, "mcp__") && found && server != "" && method != "" {
				name = server + "." + method
			}
			if name == "Agent" {
				name = "Task"
			}
			if slices.Contains([]string{"AskUserQuestion", "ToolSearch", "TaskCreate", "TaskUpdate", "TaskList", "TaskGet", "TodoWrite"}, name) {
				continue
			}
			if row.Text("callId") != "" {
				id = row.Text("callId")
			}
			item := claudeHistoryTool(name, input)
			item["title"] = protocol.ClipText(item["title"].(string), 200)
			builder.put("t:"+id, at, item)
			builder.lastAt = at
		case "function_call_result":
			output := row.Fields("output").Text("text")
			if output == "" {
				output = row.Text("output")
			}
			failure := row.Fields("providerData").Fields("toolResult")["error"]
			builder.result(row.Text("callId"), protocol.ClipText(output, 20_000), at,
				historyToolStatus(row.Text("status"), nil) == "failed" || historyTruthy(failure) || strings.HasPrefix(output, "Error:"), nil)
		}
	}
	id := strings.TrimSuffix(filepath.Base(file), ".jsonl")
	return nativeSession{path: file, resumeID: id, named: titles["custom-title"] != "", externalSession: externalSession{
		Agent: "codebuddy", SessionID: id, CWD: cwd, Title: agenthistory.FirstText(titles["custom-title"], titles["ai-title"], titles["topic"]),
		StartedAt: started, UpdatedAt: modified, Continuation: "native",
	}}
}

func codeBuddyPartText(parts []agenthistory.Object, kind string) string {
	var result strings.Builder
	for _, part := range parts {
		if kind == "" || part.Text("type") == kind {
			result.WriteString(part.Text("text"))
		}
	}
	return result.String()
}
