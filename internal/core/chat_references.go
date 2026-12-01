package core

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

type chatReference struct {
	Start  int             `json:"start"`
	End    int             `json:"end"`
	Target json.RawMessage `json:"target"`
}

func (s *Server) handoffAttachments(input handoffInput) ([]chatImage, []chatReference, error) {
	images, err := s.chatImagesForAgent(input.Agent, input.Images)
	if err != nil {
		return nil, nil, err
	}
	references, err := normalizeChatReferences(*input.Note, input.References)
	return images, references, err
}

func normalizeChatReferences(text string, rawReferences []json.RawMessage) ([]chatReference, error) {
	if len(rawReferences) > 1000 {
		return nil, invalid("too many chat references")
	}
	references := make([]chatReference, 0, len(rawReferences))
	for _, raw := range rawReferences {
		var reference struct {
			Start, End *int
			Target     json.RawMessage
		}
		if json.Unmarshal(raw, &reference) != nil || reference.Start == nil || reference.End == nil ||
			*reference.Start < 0 || *reference.End <= *reference.Start || !validChatReferenceTarget(reference.Target) {
			return nil, invalid("invalid chat reference")
		}
		references = append(references, chatReference{*reference.Start, *reference.End, reference.Target})
	}
	// The offsets are for the original note, including any spaces removed before sending it.
	left := textLength(text[:len(text)-len(strings.TrimLeftFunc(text, unicode.IsSpace))])
	right := left + textLength(strings.TrimSpace(text))
	limit := textLength(text)
	slices.SortStableFunc(references, func(a, b chatReference) int { return cmp.Compare(a.Start, b.Start) })
	visible := references[:0]
	end := 0
	for _, reference := range references {
		if reference.Start < end || reference.End > limit {
			continue
		}
		end = reference.End
		if reference.Start >= left && reference.End <= right {
			reference.Start -= left
			reference.End -= left
			visible = append(visible, reference)
		}
	}
	return visible, nil
}

func validChatReferenceTarget(raw json.RawMessage) bool {
	fields, err := object(raw)
	var kind string
	if err != nil || json.Unmarshal(fields["kind"], &kind) != nil {
		return false
	}
	isString := func(name string) bool {
		var value *string
		return json.Unmarshal(fields[name], &value) == nil && value != nil
	}
	switch kind {
	case "file", "directory", "project":
		if !isString("path") || string(fields["relative"]) != "null" && !isString("relative") {
			return false
		}
		if kind == "file" && fields["pasted"] != nil {
			var info struct{ Lines int }
			return json.Unmarshal(fields["pasted"], &info) == nil && info.Lines > 0
		}
		return true
	case "conversation", "agent", "squad":
		var id string
		if json.Unmarshal(fields["id"], &id) != nil || len(id) != 36 || uuid.Validate(id) != nil {
			return false
		}
		if kind == "conversation" {
			return isString("title")
		}
		return isString("name")
	default:
		return false
	}
}

func encodeChatReferences(references []chatReference, offset int) []json.RawMessage {
	if len(references) == 0 {
		return nil
	}
	out := make([]json.RawMessage, 0, len(references))
	for _, reference := range references {
		reference.Start += offset
		reference.End += offset
		out = append(out, encodeJSON(reference))
	}
	return out
}
