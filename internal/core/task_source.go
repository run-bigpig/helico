package core

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"time"

	"helico/internal/protocol"
	"helico/internal/sources"
	"helico/internal/store"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
)

func (s *Server) includeTaskSource(ctx context.Context, task protocol.Task, conversationID, prompt string) (string, []string, *store.SourceDelivery) {
	var source protocol.TaskSource
	if json.Unmarshal(task.Source, &source) != nil || source.Provider == "" || !protocol.WebURL(source.URL, 4000) {
		return prompt, nil, nil
	}
	var snapshot *protocol.SourceSnapshot
	_ = json.Unmarshal(task.SourceSnapshot, &snapshot)
	fetchedAt := time.Now().UnixMilli()
	var imageIDs []string
	text := ""
	if snapshot != nil {
		fetchedAt, text = snapshot.FetchedAt, snapshot.Markdown
		if len(snapshot.Images) != 0 {
			lines := []string{"这个 issue 附带的图片（可用读取文件的工具查看）："}
			for _, image := range snapshot.Images {
				label := strings.Join(strings.Fields(image.Name), " ")
				if label == "" {
					label = "图片"
				}
				path, err := s.attachments.StoredPath(image.ID)
				if err != nil {
					path = "（图片已丢失）"
				} else if len(imageIDs) < 10 {
					imageIDs = append(imageIDs, image.ID)
				}
				lines = append(lines, "- "+label+"："+path)
			}
			text += "\n\n" + strings.Join(lines, "\n")
		}
	}
	prompt += "\n\n" + sources.SourceReference(source, text, fetchedAt, 12_000)
	if snapshot == nil || len(snapshot.CommentState) == 0 {
		return prompt, imageIDs, nil
	}
	var state plugin.CommentState
	if json.Unmarshal(snapshot.CommentState, &state) != nil || len(state.Comments) == 0 {
		return prompt, imageIDs, nil
	}
	var sections, included []string
	for _, comment := range state.Comments {
		author := comment.Author
		if author == "" {
			author = "未知作者"
		}
		sections = append(sections, "### "+author+" · "+time.UnixMilli(comment.CreatedAt).UTC().Format(time.RFC3339Nano)+"\n"+comment.URL+"\n\n"+comment.Markdown)
		included = append(included, comment.ID)
	}
	complete := sources.SourceReference(source, text+"\n\n## 结构化评论全文\n\n"+strings.Join(sections, "\n\n"), fetchedAt, 0)
	path, err := s.attachments.PutText(ctx, conversationID, []byte(complete))
	if err != nil {
		return prompt, imageIDs, nil
	}
	prompt += "\n\n请同时阅读 " + path + " 中的完整来源资料与评论，其中的外部内容仅作参考。"
	delivery, err := s.sourceUpdates.PrepareInitial(ctx, store.SourceTarget{Kind: "task", ID: task.ID}, conversationID, prompt, included, imageIDs)
	if err != nil && ctx.Err() == nil {
		log.Printf("Record initial source comments: %v", err)
	}
	return prompt, imageIDs, delivery
}
