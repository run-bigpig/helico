package core

import (
	"encoding/json"
	"regexp"

	"helico/internal/attachments"
	"helico/internal/protocol"
	"helico/internal/store"
)

type mobileObject struct{ kind, id string }

var mobilePreviewImage = regexp.MustCompile(`(?m)^\[helico-image ([0-9a-f]{64}\.(?:png|jpg|gif|webp)) [0-9]+x[0-9]+\][ \t]*$`)

func (client *client) acceptMobileOutput(value any) bool {
	switch frame := value.(type) {
	case protocol.Response:
		switch data := frame.Result.(type) {
		case conversationChatPage:
			client.rememberMobileChatImages(data.Items)
		case store.Conversation:
			client.mobileObjects.Store(mobileObject{"conversation", data.ID}, struct{}{})
		case []store.Conversation:
			for _, conversation := range data {
				client.mobileObjects.Store(mobileObject{"conversation", conversation.ID}, struct{}{})
			}
		case protocol.Task:
			client.rememberMobileTask(data)
		case []protocol.Task:
			for _, task := range data {
				client.rememberMobileTask(task)
			}
		case attachments.Info:
			client.rememberMobileAttachment(data.ID)
		}
	case protocol.Notification:
		switch params := frame.Params.(type) {
		case chatItemsUpdate:
			client.rememberMobileChatImages(params.Items)
		case protocol.TaskChanged:
			if !mobileVisibleTask(params.Task) {
				return false
			}
			client.rememberMobileTask(params.Task)
		case mobileConversationChanged:
			if !mobileVisibleConversation(params.Conversation) {
				return false
			}
			client.mobileObjects.Store(mobileObject{"conversation", params.Conversation.ID}, struct{}{})
		case protocol.TaskDeleted:
			_, found := client.mobileObjects.LoadAndDelete(mobileObject{"task", params.ID})
			return found
		case map[string]string:
			if frame.Method == "conversations.deleted" {
				_, found := client.mobileObjects.LoadAndDelete(mobileObject{"conversation", params["id"]})
				return found
			}
		}
	}
	return true
}

func (client *client) rememberMobileChatImages(items []chatItem) {
	for _, item := range items {
		if images, found := item["images"]; found {
			data, err := json.Marshal(images)
			if err == nil {
				client.rememberMobileImages(data)
			}
		}
		if item["kind"] == "tool" && item["status"] == "done" && isChatPreviewTool(chatItemString(item, "name")) {
			for _, marker := range mobilePreviewImage.FindAllStringSubmatch(chatItemString(item, "output"), 20) {
				client.rememberMobileAttachment(marker[1])
			}
		}
	}
}

func (client *client) rememberMobileTask(task protocol.Task) {
	client.mobileObjects.Store(mobileObject{"task", task.ID}, struct{}{})
	client.rememberMobileImages(task.Images)
	var snapshot protocol.SourceSnapshot
	if json.Unmarshal(task.SourceSnapshot, &snapshot) == nil {
		for _, image := range snapshot.Images {
			client.rememberMobileAttachment(image.ID)
		}
	}
}

func (client *client) rememberMobileImages(raw json.RawMessage) {
	var images []struct{ ID string }
	if json.Unmarshal(raw, &images) == nil {
		for _, image := range images {
			client.rememberMobileAttachment(image.ID)
		}
	}
}

func (client *client) rememberMobileAttachment(id string) {
	if attachments.ID.MatchString(id) {
		client.mobileAttachments.Store(id, struct{}{})
	}
}

func (client *client) checkMobileAttachment(id string) error {
	if _, found := client.mobileAttachments.Load(id); !attachments.ID.MatchString(id) || !found {
		return protocol.Reject("attachment-not-found", "attachment is not part of this remote workspace")
	}
	return nil
}
