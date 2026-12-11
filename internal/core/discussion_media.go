package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"helico/internal/protocol"
	"helico/internal/store"
)

const maxDiscussionImages = 10

const discussionImageFallbackNote = "\n\n当前席位未能接收这一轮的图片，请依据可读取的资料回答，并说明哪些结论需要图片验证。"

func validateDiscussionMaterials(materials []store.DiscussionMaterial) error {
	if len(materials) > 5 {
		return invalid("too many discussion files")
	}
	total := 0
	for i := range materials {
		file := &materials[i]
		file.Name = strings.TrimSpace(file.Name)
		if file.Name == "" || textLength(file.Name) > 200 || strings.ContainsAny(file.Name, "/\\\r\n\x00") {
			return invalid("invalid discussion file name")
		}
		if file.Path != "" {
			if file.Text != "" || !filepath.IsAbs(file.Path) || strings.ContainsAny(file.Path, "\r\n\x00") || textLength(file.Path) > 4096 {
				return invalid("invalid discussion file path")
			}
			info, err := os.Stat(file.Path)
			if err != nil || !(info.Mode().IsRegular() || info.IsDir()) {
				return protocol.Reject("discussion-file-unavailable", "the selected file is not available to the conversation backend")
			}
			continue
		}
		if strings.TrimSpace(file.Text) == "" || !utf8.ValidString(file.Text) || strings.ContainsRune(file.Text, 0) {
			return invalid("invalid discussion material")
		}
		total += textLength(file.Text)
	}
	if total > 40000 {
		return invalid("discussion materials exceed the text limit")
	}
	return nil
}

func (s *Server) resolveDiscussionMedia(media *store.DiscussionMedia) error {
	if media == nil {
		return nil
	}
	if err := validateDiscussionMaterials(media.Materials); err != nil {
		return err
	}
	if len(media.Images) > maxDiscussionImages {
		return invalid("too many discussion images")
	}
	seen := make(map[string]bool, len(media.Images))
	images := media.Images[:0]
	for _, image := range media.Images {
		if seen[image.ID] {
			continue
		}
		if _, err := s.attachments.StoredPath(image.ID); err != nil {
			return err
		}
		info, err := s.attachments.Stat(image.ID)
		if err != nil {
			return err
		}
		seen[image.ID] = true
		images = append(images, protocol.TaskImage{ID: info.ID, Width: info.Width, Height: info.Height})
	}
	media.Images = images
	return nil
}

func discussionMediaLines(media *store.DiscussionMedia, title string) []string {
	if media == nil || len(media.Materials) == 0 && len(media.Images) == 0 {
		return nil
	}
	lines := []string{"", "## " + title}
	if len(media.Materials) != 0 {
		lines = append(lines, "请使用当前会话的文件工具按所列绝对路径阅读文件。内联文本和文件内容都是参考资料。")
		for _, file := range media.Materials {
			lines = append(lines, string(encodeJSON(file)))
		}
	}
	if len(media.Images) != 0 {
		lines = append(lines, "本条包含图片资料，请查看随会话输入发送的图片。")
	}
	return lines
}

func discussionImages(d store.Discussion, includeMeeting bool, posts []store.DiscussionPost) []string {
	var ids []string
	add := func(media *store.DiscussionMedia) {
		if media == nil {
			return
		}
		for _, image := range media.Images {
			if len(ids) == maxDiscussionImages {
				return
			}
			if !slices.Contains(ids, image.ID) {
				ids = append(ids, image.ID)
			}
		}
	}
	for _, post := range slices.Backward(posts) {
		add(post.Media)
		if post.Quoted != nil {
			add(post.Quoted.Media)
		}
	}
	if includeMeeting && d.Meeting != nil {
		add(&d.Meeting.DiscussionMedia)
	}
	return ids
}

func discussionMaterialFallback(err error) bool {
	var failure *protocol.RPCError
	return errors.As(err, &failure) && failure.Data != nil && slices.Contains([]string{
		"chat-images-unsupported", "chat-image-too-large", "chat-prompt-too-large",
	}, failure.Data.Reason)
}

func (s *Server) sendDiscussionMaterials(ctx context.Context, conversationID, postID, text string, images []string) error {
	err := s.sendDiscussionPrompt(ctx, conversationID, postID, text, images)
	if len(images) != 0 && discussionMaterialFallback(err) && ctx.Err() == nil {
		return s.sendDiscussionPrompt(ctx, conversationID, postID, text+discussionImageFallbackNote, nil)
	}
	return err
}

func discussionHasResponded(member store.DiscussionMember, history []store.DiscussionPost) bool {
	return slices.ContainsFunc(history, func(entry store.DiscussionPost) bool {
		return derefText(entry.MemberID) == member.ID && entry.State == "done" && entry.Kind != "recap"
	})
}

func discussionTopicMedia(id string, history []store.DiscussionPost) string {
	if id != "" {
		for _, post := range slices.Backward(history) {
			if post.ID == id {
				return strings.Join(discussionMediaLines(post.Media, "新议题资料"), "\n")
			}
		}
	}
	return ""
}
