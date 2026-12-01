package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
	"unicode/utf16"

	"golang.org/x/sync/singleflight"

	"helico/internal/sources"
)

const projectStarTimeout = 15 * time.Second

type projectStarIdentity struct {
	Source   string  `json:"source"`
	Instance *string `json:"instance"`
	Account  string  `json:"account"`
}

type projectStarStatus struct {
	State    string               `json:"state"`
	Identity *projectStarIdentity `json:"identity,omitempty"`
	Starred  *bool                `json:"starred,omitempty"`
}

type projectStarResult struct {
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"`
}

type projectStarCredential struct {
	source   string
	instance *string
	token    string
}

type projectStarService struct {
	ctx     context.Context
	http    *http.Client
	sources *sources.Service
	path    string
	checks  singleflight.Group
}

func validProjectStarAccount(account string) bool {
	return account != "" && len(utf16.Encode([]rune(account))) <= 100
}

func (s *Server) projectStarCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if len(params) == 0 || bytes.Equal(params, []byte("null")) {
		params = json.RawMessage("{}")
	}
	fields, err := object(params)
	if err != nil {
		return nil, invalid("expected an object")
	}
	service := s.projectStar
	if method == "support.starStatus" {
		if service == nil {
			return projectStarStatus{State: "unavailable"}, nil
		}
		return service.status(ctx), nil
	}
	identity := projectStarIdentity{}
	identityFields, err := object(fields["identity"])
	if err != nil || len(identityFields["instance"]) == 0 || json.Unmarshal(fields["identity"], &identity) != nil ||
		!validProjectStarAccount(identity.Account) {
		return nil, invalid("a valid GitHub identity is required")
	}
	switch identity.Source {
	case "gh":
		if identity.Instance != nil {
			return nil, invalid("the GitHub CLI identity has no source instance")
		}
	case "github-plugin":
		if identity.Instance == nil || !(sources.Ref{Provider: "github", Instance: *identity.Instance}).Valid() {
			return nil, invalid("a GitHub source instance is required")
		}
	default:
		return nil, invalid("a valid GitHub identity is required")
	}
	if service == nil {
		return projectStarResult{Problem: "unavailable"}, nil
	}
	return service.star(ctx, identity), nil
}

func (s *projectStarService) status(ctx context.Context) projectStarStatus {
	result := s.checks.DoChan("status", func() (any, error) {
		check, cancel := context.WithTimeout(s.ctx, projectStarTimeout)
		defer cancel()
		return s.check(check), nil
	})
	select {
	case <-ctx.Done():
		return projectStarStatus{State: "unavailable"}
	case reply := <-result:
		return reply.Val.(projectStarStatus)
	}
}

func (s *projectStarService) check(ctx context.Context) projectStarStatus {
	if credential := projectStarCLICredential(ctx); credential.token != "" {
		if status := s.inspect(ctx, credential); status != nil {
			return *status
		}
	}
	for _, credential := range s.pluginCredentials(ctx) {
		if ctx.Err() != nil {
			break
		}
		if status := s.inspect(ctx, credential); status != nil {
			return *status
		}
	}
	return projectStarStatus{State: "unavailable"}
}

func projectStarCLICredential(ctx context.Context) projectStarCredential {
	token := runGitHubCLI(ctx, 16<<10, "auth", "token", "--hostname", "github.com")
	if !validGitHubToken(token) {
		return projectStarCredential{}
	}
	return projectStarCredential{source: "gh", token: token}
}

func (s *projectStarService) pluginCredentials(ctx context.Context) []projectStarCredential {
	var results []projectStarCredential
	for _, credential := range s.sources.CredentialsFor(ctx, "github") {
		if token := credential.Payload["token"]; credential.Kind == "token" && validGitHubToken(token) {
			results = append(results, projectStarCredential{source: "github-plugin", instance: new(credential.Instance), token: token})
		}
	}
	return results
}

func (s *projectStarService) inspect(ctx context.Context, credential projectStarCredential) *projectStarStatus {
	account, err := s.viewer(ctx, credential.token)
	if err != nil || account == "" {
		return nil
	}
	response, err := s.request(ctx, http.MethodGet, s.path, credential.token)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent && response.StatusCode != http.StatusNotFound {
		return nil
	}
	identity := projectStarIdentity{Source: credential.source, Instance: credential.instance, Account: account}
	return &projectStarStatus{State: "ready", Identity: &identity, Starred: new(response.StatusCode == http.StatusNoContent)}
}

func (s *projectStarService) star(parent context.Context, identity projectStarIdentity) projectStarResult {
	ctx, cancel := context.WithTimeout(parent, projectStarTimeout)
	defer cancel()
	var token string
	if identity.Source == "gh" {
		token = projectStarCLICredential(ctx).token
	} else {
		for _, credential := range s.pluginCredentials(ctx) {
			if *credential.instance == *identity.Instance {
				token = credential.token
				break
			}
		}
	}
	if token == "" {
		return projectStarResult{Problem: "unavailable"}
	}
	account, err := s.viewer(ctx, token)
	if err != nil {
		return projectStarResult{Problem: "request-failed"}
	}
	if account == "" {
		return projectStarResult{Problem: "unavailable"}
	}
	if account != identity.Account {
		return projectStarResult{Problem: "account-changed"}
	}
	response, err := s.request(ctx, http.MethodPut, s.path, token)
	if err != nil {
		return projectStarResult{Problem: "request-failed"}
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusNoContent:
		return projectStarResult{OK: true}
	case http.StatusForbidden:
		return projectStarResult{Problem: "permission-denied"}
	case http.StatusUnauthorized:
		return projectStarResult{Problem: "unavailable"}
	default:
		return projectStarResult{Problem: "request-failed"}
	}
}

func (s *projectStarService) viewer(ctx context.Context, token string) (string, error) {
	response, err := s.request(ctx, http.MethodGet, "/user", token)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", nil
	}
	const size = 64 << 10
	data, err := io.ReadAll(io.LimitReader(response.Body, size+1))
	if err != nil {
		return "", err
	}
	if len(data) > size || !json.Valid(data) {
		return "", errors.New("invalid GitHub account response")
	}
	var account struct{ Login string }
	if json.Unmarshal(data, &account) != nil || !validProjectStarAccount(account.Login) {
		return "", nil
	}
	return account.Login, nil
}

func (s *projectStarService) request(ctx context.Context, method, path, token string) (*http.Response, error) {
	request, err := gitHubAPIRequest(ctx, method, path, token, nil)
	if err != nil {
		return nil, err
	}
	return s.http.Do(request)
}
