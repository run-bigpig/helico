package core

import (
	"encoding/json"
	"regexp"

	"helico/internal/pets"
	"helico/internal/protocol"
)

var petRPCIDPattern = regexp.MustCompile(pets.IDPattern)

func (s *Server) petCall(method string, params json.RawMessage) (any, error) {
	var issues taskParamIssues
	request := issues.params(params)
	if err := issues.err(); err != nil {
		return nil, err
	}
	if s.pets == nil {
		return nil, protocol.Reject("pets-unavailable", "pets-unavailable")
	}
	if method == "pets.list" {
		raw, exists := request["refresh"]
		if !exists {
			return s.pets.List(false), nil
		}
		refresh := issues.boolean(raw, []any{"refresh"})
		if err := issues.err(); err != nil {
			return nil, err
		}
		return s.pets.List(*refresh), nil
	}
	rawID := request["id"]
	idPath := []any{"id"}
	if taskParamType(rawID) == "string" {
		var value string
		_ = json.Unmarshal(rawID, &value)
		issues.checkLength(textLength(value), 0, pets.IDMaxLength, "string", idPath)
	}
	id := issues.format(rawID, idPath, petRPCIDPattern, "regex")
	if err := issues.err(); err != nil {
		return nil, err
	}
	switch method {
	case "pets.install":
		return s.pets.Install(id)
	case "pets.cancel":
		s.pets.Cancel(id)
		return terminalOK, nil
	case "pets.remove":
		return s.pets.Remove(id)
	case "pets.read":
		return s.pets.Read(id)
	default:
		return nil, invalid("unknown pet method")
	}
}
