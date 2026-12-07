package core

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	"helico/internal/protocol"
	"helico/internal/sources"
)

func (s *Server) sourceToolScopes(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var request struct {
		sources.Ref
		Scopes []string
	}
	if _, err := object(raw); err != nil || json.Unmarshal(raw, &request) != nil || !request.Ref.Valid() {
		return nil, invalid("invalid source instance")
	}
	var result any
	var err error
	if method == "sources.setToolScopes" {
		if request.Scopes == nil || len(request.Scopes) > 1000 {
			return nil, invalid("invalid source tool scopes")
		}
		for _, scope := range request.Scopes {
			if !protocol.IssueKey.MatchString(scope) {
				return nil, invalid("invalid source tool scope")
			}
		}
		result, err = s.sources.SetToolScopes(ctx, request.Ref, request.Scopes)
	} else {
		result, err = s.sources.ToolScopes(ctx, request.Ref)
	}
	var problem *plugin.Problem
	if errors.As(err, &problem) {
		return nil, protocol.Reject("source-"+problem.Code, problem.Message)
	}
	if err != nil {
		return nil, protocol.Reject("source-request-failed", err.Error())
	}
	return result, nil
}
