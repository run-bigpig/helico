package windows

import (
	"encoding/json"
	"regexp"
	"slices"
	"unicode/utf16"
)

func panelTextWithin(text string, max int) bool {
	return len(text) <= max || len(utf16.Encode([]rune(text))) <= max
}

func decodePanelQuote(raw json.RawMessage) map[string]any {
	var quote struct {
		ConversationID string          `json:"conversationId"`
		Text           string          `json:"text"`
		Note           json.RawMessage `json:"note"`
	}
	if json.Unmarshal(raw, &quote) != nil || quote.ConversationID == "" || quote.Text == "" || !panelTextWithin(quote.Text, 100_000) {
		return nil
	}
	value := map[string]any{"conversationId": quote.ConversationID, "text": quote.Text}
	if quote.Note != nil {
		var note *string
		if json.Unmarshal(quote.Note, &note) != nil || note == nil || !panelTextWithin(*note, 100_000) {
			return nil
		}
		value["note"] = *note
	}
	return value
}

var (
	panelUUID       = regexp.MustCompile(`^(?:(?i:[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12})|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)
	panelAttachment = regexp.MustCompile(`^[0-9a-f]{64}\.(png|jpg|gif|webp)$`)
)

type panelBrowserTab struct {
	ID             string          `json:"id"`
	ConversationID json.RawMessage `json:"conversationId"`
	UserOwned      json.RawMessage `json:"userOwned,omitempty"`
	Debugging      json.RawMessage `json:"debugging,omitempty"`
	URL            *string         `json:"url"`
	Title          *string         `json:"title"`
	Loading        *bool           `json:"loading"`
	Active         *bool           `json:"active"`
	UserDriving    json.RawMessage `json:"userDriving,omitempty"`
	AgentActing    json.RawMessage `json:"agentActing,omitempty"`
	CreatedAt      *float64        `json:"createdAt"`
	Viewport       *struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"viewport"`
}

func (tab *panelBrowserTab) valid() bool {
	if tab == nil || !panelUUID.MatchString(tab.ID) || tab.ConversationID == nil ||
		tab.URL == nil || !panelTextWithin(*tab.URL, 4096) ||
		tab.Title == nil || !panelTextWithin(*tab.Title, 500) ||
		tab.Loading == nil || tab.Active == nil || tab.CreatedAt == nil {
		return false
	}
	var conversation *string
	if json.Unmarshal(tab.ConversationID, &conversation) != nil || conversation != nil && !panelUUID.MatchString(*conversation) {
		return false
	}
	for _, flag := range []json.RawMessage{tab.UserOwned, tab.Debugging, tab.UserDriving, tab.AgentActing} {
		if flag != nil && string(flag) != "true" && string(flag) != "false" {
			return false
		}
	}
	size := tab.Viewport
	return size == nil || size.Width >= 320 && size.Width <= 3840 && size.Height >= 240 && size.Height <= 2160
}

func decodePanelBrowserContext(raw json.RawMessage) map[string]any {
	var input struct {
		Tab    *panelBrowserTab `json:"tab"`
		Text   *string          `json:"text"`
		Images []struct {
			ID     string  `json:"id"`
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
		} `json:"images"`
	}
	if json.Unmarshal(raw, &input) != nil || !input.Tab.valid() || input.Text == nil || input.Images == nil {
		return nil
	}
	for _, image := range input.Images {
		if !panelAttachment.MatchString(image.ID) ||
			image.Width <= 0 || image.Width > 1<<53-1 || float64(int64(image.Width)) != image.Width ||
			image.Height <= 0 || image.Height > 1<<53-1 || float64(int64(image.Height)) != image.Height {
			return nil
		}
	}
	return map[string]any{"tab": input.Tab, "text": *input.Text, "images": input.Images}
}

type panelShortcut struct {
	Action         string `json:"action"`
	AddressFocused *bool  `json:"addressFocused"`
}

func decodePanelShortcut(raw json.RawMessage) *panelShortcut {
	var shortcut panelShortcut
	if json.Unmarshal(raw, &shortcut) != nil || shortcut.AddressFocused == nil {
		return nil
	}
	if !slices.Contains([]string{
		"new-task", "quick-add-task", "quick-add-submit", "quick-add-expand",
		"toggle-sidebar", "open-settings", "search", "toggle-split", "focus-left", "focus-right",
		"send-message", "steer-message", "send-new-conversation", "accept-suggestion", "interrupt-turn",
		"find-content", "find-next", "find-previous", "save-file",
		"toggle-files", "toggle-terminal", "toggle-browser", "toggle-git", "submit-form",
	}, shortcut.Action) {
		return nil
	}
	return &shortcut
}
