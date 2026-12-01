package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"helico/internal/attachments"
	"helico/internal/protocol"
)

const maxTaskImages = 20
const maxTaskImageName = 120

func (s *Server) resolveTaskImages(raw json.RawMessage, required bool) ([]protocol.TaskImage, error) {
	images := []protocol.TaskImage{}
	if len(raw) == 0 && !required {
		return images, nil
	}
	var refs []struct {
		ID   string
		Name *string
	}
	if json.Unmarshal(raw, &refs) != nil || refs == nil || len(refs) > maxTaskImages || required && len(refs) == 0 {
		return nil, invalid("invalid task images")
	}
	for _, ref := range refs {
		if !attachments.ID.MatchString(ref.ID) || ref.Name == nil {
			return nil, invalid("image requires an attachment id and name")
		}
		name := strings.Trim(*ref.Name, taskTextWhitespace)
		if utf8.RuneCountInString(name) > maxTaskImageName {
			return nil, invalid("image name is too long")
		}
		if slices.ContainsFunc(images, func(image protocol.TaskImage) bool { return image.ID == ref.ID }) {
			continue
		}
		info, err := s.attachments.Stat(ref.ID)
		if err != nil {
			return nil, err
		}
		images = append(images, protocol.TaskImage{ID: ref.ID, Name: name, Width: info.Width, Height: info.Height})
	}
	return images, nil
}

func (s *Server) taskImagesCall(ctx context.Context, id, method string, raw map[string]json.RawMessage) (protocol.Task, error) {
	var supplied []protocol.TaskImage
	var attachmentID, name string
	if method == "tasks.addImages" {
		if _, err := s.db.Task(ctx, id); err != nil {
			return protocol.Task{}, err
		}
		var err error
		supplied, err = s.resolveTaskImages(raw["images"], true)
		if err != nil {
			return protocol.Task{}, err
		}
	} else {
		if json.Unmarshal(raw["attachmentId"], &attachmentID) != nil || !attachments.ID.MatchString(attachmentID) {
			return protocol.Task{}, invalid("invalid attachment ID")
		}
		if method == "tasks.updateImage" {
			var input *string
			if json.Unmarshal(raw["name"], &input) != nil || input == nil {
				return protocol.Task{}, invalid("image name must be a string")
			}
			name = strings.Trim(*input, taskTextWhitespace)
			if utf8.RuneCountInString(name) > maxTaskImageName {
				return protocol.Task{}, invalid("image name is too long")
			}
		}
	}
	s.taskWrites.Lock()
	defer s.taskWrites.Unlock()
	task, err := s.db.SaveTask(ctx, id, false, func(task *protocol.Task, _ func(string) (protocol.Task, error)) error {
		var images []protocol.TaskImage
		if err := json.Unmarshal(task.Images, &images); err != nil {
			return err
		}
		switch method {
		case "tasks.addImages":
			for _, image := range supplied {
				if !slices.ContainsFunc(images, func(current protocol.TaskImage) bool { return current.ID == image.ID }) {
					images = append(images, image)
				}
			}
			if len(images) > maxTaskImages {
				return protocol.Reject("too-many-images", fmt.Sprintf("a task holds at most %d images", maxTaskImages))
			}
		case "tasks.updateImage":
			for index := range images {
				if images[index].ID == attachmentID {
					images[index].Name = name
				}
			}
		case "tasks.removeImage":
			images = slices.DeleteFunc(images, func(current protocol.TaskImage) bool { return current.ID == attachmentID })
		}
		var err error
		task.Images, err = json.Marshal(images)
		return err
	})
	if err == nil {
		s.taskChanged(task)
	}
	return task, err
}

func (s *Server) taskImageContext(task protocol.Task) (prompt string, imageIDs, readable []string) {
	var images []protocol.TaskImage
	if json.Unmarshal(task.Images, &images) != nil || len(images) == 0 {
		return "", nil, nil
	}
	lines := []string{"用户为任务附上的图片（可用读取文件的工具查看）："}
	for index, image := range images {
		label := fmt.Sprintf("图 %d", index+1)
		if name := strings.Join(strings.Fields(image.Name), " "); name != "" {
			label += " " + name
		}
		path, err := s.attachments.StoredPath(image.ID)
		if err != nil {
			path = "（图片已丢失）"
		} else {
			readable = append(readable, path)
			if len(imageIDs) < 10 {
				imageIDs = append(imageIDs, image.ID)
			}
		}
		lines = append(lines, "- "+label+"："+path)
	}
	return strings.Join(lines, "\n"), imageIDs, readable
}
