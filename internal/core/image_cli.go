package core

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/backend"
	"helico/internal/imagegen"
	"helico/internal/privatejson"
	"helico/internal/protocol"
	"helico/internal/store"
)

const imageCredential = "image-provider"

type imageSettings struct {
	Enabled    bool   `json:"enabled"`
	ProviderID string `json:"providerId"`
	BaseURL    string `json:"baseUrl"`
	Model      string `json:"model"`
}

type savedImageSettings struct {
	imageSettings
	KeyRef string `json:"keyRef,omitempty"`
}

type imageSettingsView struct {
	imageSettings
	HasKey           bool   `json:"hasKey"`
	IntegrationError string `json:"integrationError,omitempty"`
}

func (s *Server) StartImageCLI(port int) error {
	endpoint, err := imagegen.PublishEndpoint(s.dataHome, port)
	if err != nil {
		return err
	}
	s.imageEndpoint = endpoint
	if err := backend.RegisterImageCLI(s.home, s.dataHome); err != nil {
		log.Printf("Register image CLI: %v", err)
	}
	if config, err := s.readImageSettings(); err == nil && config.Enabled {
		if err := s.installImageSkills(); err != nil {
			log.Printf("Install image CLI skills: %v", err)
		}
	}
	return nil
}

func (s *Server) imageSettingsFile() string {
	return filepath.Join(s.dataHome, "image-settings.json")
}

func (s *Server) readImageSettings() (savedImageSettings, error) {
	var settings savedImageSettings
	raw, err := os.ReadFile(s.imageSettingsFile())
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	err = json.Unmarshal(raw, &settings)
	return settings, err
}

func imageProviderBase(base string) string {
	return strings.TrimRight(strings.TrimSpace(base), "/")
}

func imageProviderAddress(provider modelProviderView, selected string) string {
	if provider.OpenAI == nil {
		return ""
	}
	responsesBase := imageProviderBase(derefText(provider.OpenAI.ResponsesURL))
	chatBase := imageProviderBase(derefText(provider.OpenAI.ChatURL))
	if selected != "" && selected != responsesBase && selected != chatBase {
		return ""
	}
	if responsesBase != "" {
		return responsesBase
	}
	return chatBase
}

func (s *Server) imageProvider(config savedImageSettings) (imagegen.Provider, error) {
	if config.ProviderID != "" {
		provider, key, err := s.resolveModelProvider(config.ProviderID)
		if err != nil || key == "" {
			return imagegen.Provider{}, protocol.Reject("image-credential-missing", "图像服务商已不可用或缺少 API Key")
		}
		address := imageProviderAddress(provider, config.BaseURL)
		if address == "" || providerAddressProblem(address) != "" {
			return imagegen.Provider{}, protocol.Reject("image-address-changed", "图像服务商地址已变更，请在图像生成设置中重新选择")
		}
		return imagegen.Provider{Base: address, Model: config.Model, Key: key, Headers: provider.Headers}, nil
	}
	if config.KeyRef != "" && config.BaseURL != "" && providerAddressProblem(config.BaseURL) == "" {
		record, err := s.credentials.Get(imageCredential, config.KeyRef)
		if err == nil && record != nil && record.Payload["apiKey"] != "" {
			return imagegen.Provider{Base: config.BaseURL, Model: config.Model, Key: record.Payload["apiKey"]}, nil
		}
	}
	return imagegen.Provider{}, protocol.Reject("image-credential-missing", "请配置图像 API 地址和 API Key")
}

func (s *Server) imageSettingsCall(method string, raw json.RawMessage) (any, error) {
	s.imageSettingsMu.Lock()
	defer s.imageSettingsMu.Unlock()
	current, err := s.readImageSettings()
	if err != nil {
		return nil, err
	}
	view := func(value savedImageSettings) imageSettingsView {
		provider, err := s.imageProvider(value)
		if err == nil {
			value.BaseURL = provider.Base
		}
		return imageSettingsView{imageSettings: value.imageSettings, HasKey: err == nil}
	}
	if method == "imageSettings.get" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		return view(current), nil
	}
	var input struct {
		imageSettings
		APIKey *string `json:"apiKey"`
	}
	fields, err := object(raw)
	if err != nil || json.Unmarshal(raw, &input) != nil || string(fields["enabled"]) != "true" && string(fields["enabled"]) != "false" {
		return nil, invalid("expected image settings")
	}
	input.Model = strings.TrimSpace(input.Model)
	input.BaseURL = imageProviderBase(input.BaseURL)
	if textLength(input.Model) > 200 || strings.ContainsAny(input.Model, "\r\n\x00") ||
		len(input.BaseURL) > 2048 ||
		input.ProviderID != "" && !catalogProviderID.MatchString(input.ProviderID) {
		return nil, invalid("invalid image provider settings")
	}
	if input.APIKey != nil {
		*input.APIKey = strings.TrimSpace(*input.APIKey)
		if len(*input.APIKey) == 0 || len(*input.APIKey) > 4096 || strings.ContainsAny(*input.APIKey, "\r\n\x00") {
			return nil, invalid("invalid image API key")
		}
	}
	replacement := savedImageSettings{imageSettings: input.imageSettings}
	if input.ProviderID != "" && (input.Enabled || input.ProviderID != current.ProviderID || input.BaseURL != current.BaseURL) {
		if input.APIKey != nil {
			return nil, invalid("a linked image provider uses its saved key")
		}
		provider, _, err := s.resolveModelProvider(input.ProviderID)
		if err != nil {
			return nil, err
		}
		replacement.BaseURL = imageProviderAddress(provider, input.BaseURL)
		if replacement.BaseURL == "" {
			return nil, protocol.Reject("image-address-changed", "请选择该服务商已保存的 OpenAI API 基址")
		}
	}
	if input.ProviderID == "" {
		if input.BaseURL != "" {
			if problem := providerAddressProblem(input.BaseURL); problem != "" {
				return nil, protocol.Reject("invalid-image-address", problem)
			}
		}
		if current.ProviderID == "" && current.BaseURL == input.BaseURL {
			replacement.KeyRef = current.KeyRef
		}
	}
	if input.Enabled && input.Model == "" {
		return nil, protocol.Reject("image-model-missing", "请先选择或填写图像模型")
	}
	if input.APIKey != nil {
		if input.ProviderID != "" || replacement.BaseURL == "" {
			return nil, invalid("an image API key requires a dedicated API address")
		}
		replacement.KeyRef = uuid.NewString()
		record := &store.CredentialRecord{
			Credential: store.Credential{Kind: imageCredential, Payload: map[string]string{"apiKey": *input.APIKey}},
			UpdatedAt:  time.Now().UnixMilli(),
		}
		if err := s.credentials.Set(imageCredential, replacement.KeyRef, record); err != nil {
			return nil, err
		}
	}
	removeNewKey := func() {
		if input.APIKey != nil {
			_ = s.credentials.Set(imageCredential, replacement.KeyRef, nil)
		}
	}
	if input.Enabled {
		if _, err := s.imageProvider(replacement); err != nil {
			removeNewKey()
			return nil, err
		}
	}
	if err := privatejson.Write(s.imageSettingsFile(), replacement); err != nil {
		removeNewKey()
		return nil, err
	}
	if current.KeyRef != "" && current.KeyRef != replacement.KeyRef {
		_ = s.credentials.Set(imageCredential, current.KeyRef, nil)
	}
	result := view(replacement)
	if replacement.Enabled {
		if err := s.installImageSkills(); err != nil {
			result.IntegrationError = err.Error()
		}
	} else {
		s.removeImageSkills()
	}
	return result, nil
}

func (s *Server) imageSkillRoots() []string {
	return []string{filepath.Join(s.home, ".agents", "skills"), filepath.Join(s.accountHomes().Config("claude"), "skills")}
}

func (s *Server) installImageSkills() error {
	var result error
	for _, folder := range s.imageSkillRoots() {
		if err := imagegen.InstallSkill(folder); err != nil {
			result = errors.Join(result, err)
		}
	}
	return result
}

func (s *Server) removeImageSkills() {
	folders := s.imageSkillRoots()
	s.accounts.mu.Lock()
	for _, account := range s.loadAccountsLocked().Accounts {
		if account.Agent == "claude" && account.ID != "default" {
			folders = append(folders, filepath.Join(s.accountHomes().Path("claude", account.ID), "skills"))
		}
	}
	s.accounts.mu.Unlock()
	for _, folder := range folders {
		if err := imagegen.RemoveSkill(folder); err != nil {
			log.Printf("Remove image CLI skill: %v", err)
		}
	}
}

func (s *Server) prepareImageCLI(launch store.ChatLaunch, env map[string]string) {
	if s.imageEndpoint.Token == "" || launch.ChannelInstructions != "" ||
		len(launch.Channel) != 0 && string(launch.Channel) != "null" {
		return
	}
	config, err := s.readImageSettings()
	if err != nil || !config.Enabled {
		return
	}
	binary, err := backend.CompanionPath("helico-image")
	if err != nil {
		return
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() {
		return
	}
	home, err := filepath.Abs(s.dataHome)
	if err != nil {
		return
	}
	env[imagegen.HomeEnv] = home
	env[imagegen.SessionEnv] = s.imageEndpoint.Session(launch.ConversationID, launch.StageID)
	env[imagegen.BinaryEnv] = binary
	path := env["PATH"]
	if path == "" {
		path = os.Getenv("PATH")
	}
	directory := filepath.Dir(binary)
	entries := filepath.SplitList(path)
	if !slices.Contains(entries, directory) {
		env["PATH"] = strings.Join(append(entries, directory), string(os.PathListSeparator))
	}
	if launch.Agent == "claude" && env["CLAUDE_CONFIG_DIR"] != "" {
		if err := imagegen.InstallSkill(filepath.Join(env["CLAUDE_CONFIG_DIR"], "skills")); err != nil {
			log.Printf("Install image CLI skill for managed Claude account: %v", err)
		}
	}
}

func (s *Server) imageSessionAllowed(ctx context.Context, id, stageID string) bool {
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil || conversation.SessionID == nil || conversation.PlanOnly || conversation.WorkspaceReadOnly ||
		discussionModeRestrictsTools(conversation) || conversation.ArchivedAt != nil || len(conversation.Channel) != 0 && string(conversation.Channel) != "null" {
		return false
	}
	value, found := s.chatSessions.Load(*conversation.SessionID)
	if !found {
		return false
	}
	stage := value.(*chatSession)
	stage.mu.Lock()
	defer stage.mu.Unlock()
	return stage.chat.stageID == stageID && !stage.exited && !stage.stopping && !stage.interrupting &&
		!stage.chat.locked && !stage.chat.planning && stage.chat.permission != "plan" && stage.chat.permission != "readOnly"
}

func (s *Server) serveImageCLI(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, code, message string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(imagegen.Problem{Code: code, Message: message})
	}
	operation := strings.TrimPrefix(r.URL.Path, imagegen.Route)
	switch {
	case operation == "status" && r.Method == http.MethodGet:
	case (operation == "generate" || operation == "edit") && r.Method == http.MethodPost:
	default:
		fail(http.StatusNotFound, "unknown-operation", "unknown image CLI operation")
		return
	}
	conversation, stageID, allowed := s.imageEndpoint.Authorize(r)
	if !allowed || conversation != "" && !s.imageSessionAllowed(r.Context(), conversation, stageID) {
		fail(http.StatusForbidden, "permission-denied", "image CLI access is unavailable in this session")
		return
	}
	s.imageSettingsMu.Lock()
	config, configErr := s.readImageSettings()
	var provider imagegen.Provider
	if configErr == nil && config.Enabled {
		provider, configErr = s.imageProvider(config)
	}
	s.imageSettingsMu.Unlock()
	state := "ready"
	switch {
	case !config.Enabled && configErr == nil:
		state = "disabled"
	case configErr != nil || config.Model == "":
		state = "unconfigured"
	}
	if operation == "status" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(imagegen.Status{State: state, Model: config.Model})
		return
	}
	if state != "ready" {
		fail(http.StatusConflict, state, "configure and enable an image model in Helico settings")
		return
	}
	format := r.Header.Get(imagegen.FormatHeader)
	if format != "" && format != "jpeg" && format != "webp" {
		fail(http.StatusBadRequest, "invalid-output", "invalid output file format")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), imagegen.RequestTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	// Limit simultaneous decoding and allocations independently from chat RPC.
	if !s.imageBusy.CompareAndSwap(false, true) {
		fail(http.StatusTooManyRequests, "image-busy", "another image request is running")
		return
	}
	defer s.imageBusy.Store(false)
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(30 * time.Second))
	r.Body = http.MaxBytesReader(w, r.Body, imagegen.MaxBytes+imagegen.MaxPrompt+(16<<10))
	var prompt string
	var inputs [][]byte
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if operation == "edit" || mediaType == "multipart/form-data" {
		var err error
		prompt, inputs, err = imagegen.ReadEdit(r)
		if err != nil {
			if problem, ok := errors.AsType[*imagegen.Problem](err); ok {
				fail(http.StatusBadRequest, problem.Code, problem.Message)
			} else {
				fail(http.StatusBadRequest, "invalid-input", "expected one or more valid images and an editing prompt")
			}
			return
		}
	} else {
		var body struct {
			Prompt string `json:"prompt"`
		}
		raw, err := imagegen.ReadLimit(r.Body, 6*imagegen.MaxPrompt+32)
		if err != nil || json.Unmarshal(raw, &body) != nil {
			fail(http.StatusBadRequest, "invalid-input", "expected a generation prompt")
			return
		}
		prompt = body.Prompt
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" || len(prompt) > imagegen.MaxPrompt {
		fail(http.StatusBadRequest, "invalid-prompt", "provide a nonempty prompt within the image prompt limit")
		return
	}
	switch {
	case operation == "generate" && len(inputs) > 0:
		prompt = "Generate a new image using the supplied images as references.\n\n" + prompt
	case operation == "generate":
		prompt = "Generate a new image.\n\n" + prompt
	case operation == "edit" && len(inputs) > 1:
		prompt = "Edit image 1 as the base image. Use the remaining images as references.\n\n" + prompt
	case operation == "edit":
		prompt = "Edit the supplied base image.\n\n" + prompt
	}
	_ = controller.SetReadDeadline(time.Time{})
	if conversation != "" && !s.imageSessionAllowed(ctx, conversation, stageID) {
		fail(http.StatusForbidden, "permission-denied", "image CLI access is unavailable in this session")
		return
	}
	data, info, err := provider.Run(ctx, prompt, inputs, format)
	if err != nil {
		if problem, ok := errors.AsType[*imagegen.Problem](err); ok {
			fail(http.StatusBadGateway, problem.Code, problem.Message)
		} else {
			fail(http.StatusBadGateway, "image-request-failed", "the image request failed")
		}
		return
	}
	w.Header().Set("Content-Type", info.MIME)
	_, _ = w.Write(data)
}
