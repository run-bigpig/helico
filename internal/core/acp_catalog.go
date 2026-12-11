package core

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"

	"helico/internal/agents/acp"
	"helico/internal/agents/antigravity"
)

func (s *Server) readGeminiCatalog(ctx context.Context) *chatCatalog {
	program, args, err := requireGemini(ctx)
	if err != nil {
		return nil
	}
	return s.readACPModelCatalog(ctx, "gemini", program, append(args, "--acp", "--skip-trust"), nil)
}

func (s *Server) readKimiCatalog(ctx context.Context) *chatCatalog {
	program, args, err := requireKimi(ctx)
	if err != nil {
		return nil
	}
	return s.readACPModelCatalog(ctx, "kimi", program, append(args, "acp"), nil)
}

func (s *Server) readCodeBuddyCatalog(ctx context.Context, account *string) *chatCatalog {
	program, args, err := requireCodeBuddy()
	if err != nil {
		return nil
	}
	id, env, err := s.prepareAgentAccount("codebuddy", account)
	if err != nil || account != nil && id != *account {
		return nil
	}
	return s.readACPModelCatalog(ctx, "codebuddy", program, append(args, "--acp"), env)
}

func (s *Server) readAntigravityCatalog(ctx context.Context) *chatCatalog {
	program := antigravity.Executable(s.dataHome)
	if program == "" || !isTrue(antigravitySignedIn(s.home)) {
		return nil
	}
	args, env := antigravityOptions()
	return s.readACPModelCatalog(ctx, "antigravity", program, args, env)
}

func (s *Server) readACPModelCatalog(ctx context.Context, agent, program string, args []string, env map[string]string) *chatCatalog {
	dir := filepath.Join(s.dataHome, "sessions", agent+"-catalog")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil
	}
	return withCatalogProbe(ctx, dir, program, args, env, 20*time.Second,
		func(writer *json.Encoder, reader *bufio.Scanner) *chatCatalog {
			call := acpCatalogCaller(writer, reader)
			capabilities, err := acp.ReadCapabilities(call(agent+"-catalog-init", "initialize", acp.Initialize("1")))
			if err != nil {
				return nil
			}
			if agent == "antigravity" && slices.Contains(capabilities.AuthMethods, "oauth-personal") {
				if call(agent+"-catalog-auth", "authenticate", map[string]string{"methodId": "oauth-personal"}) == nil {
					return nil
				}
			}
			response := call(agent+"-catalog-session", "session/new", acp.SessionParams{CWD: dir, MCPServers: []acp.MCPServer{}})
			session, err := acp.ReadSession(response)
			if err != nil || session.ID == "" {
				return nil
			}
			efforts := []string{}
			for _, option := range session.Config {
				if option.Category == "thought_level" {
					for _, level := range option.Values {
						efforts = append(efforts, level.Value)
					}
				}
			}
			for _, option := range session.Config {
				if option.Category != "model" || len(option.Values) == 0 {
					continue
				}
				models := make([]chatModel, 0, len(option.Values))
				for _, value := range option.Values {
					model := chatModel{ID: value.Value, Label: value.Name, Description: value.Description,
						Efforts: []string{}, IsDefault: value.Value == option.CurrentValue}
					if model.IsDefault {
						model.Efforts = efforts
					}
					if model.Label == "" {
						model.Label = model.ID
					}
					models = append(models, model)
				}
				return &chatCatalog{Models: models}
			}
			return nil
		})
}
