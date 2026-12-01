package core

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"helico/internal/agents/codearts"
)

func (s *Server) readCodeArtsCatalog(parent context.Context) *chatCatalog {
	_, program := findCodeArts(filepath.SplitList(os.Getenv("PATH")), s.home)
	if program == "" || !codeArtsHasAccessKey() {
		return nil
	}
	dir := filepath.Join(s.dataHome, "sessions", "catalog")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	vendor, err := codearts.StartVendor(ctx, program, dir, codeArtsEnvironment(s.home))
	if err != nil {
		return nil
	}
	defer vendor.Close()
	return loadCodeArtsCatalog(func(path string, output any) error {
		return vendor.Call(ctx, http.MethodGet, path, dir, nil, output)
	})
}

func loadCodeArtsCatalog(get func(path string, output any) error) *chatCatalog {
	var providerConfig codearts.ProviderList
	if get("/config/providers", &providerConfig) != nil {
		return nil
	}
	models := []chatModel{}
	for _, provider := range providerConfig.Providers {
		if provider.ID == "" {
			continue
		}
		for _, field := range provider.Models {
			model := field.Value
			if model.ID == "" {
				continue
			}
			efforts := make([]string, 0, len(model.Variants)+1)
			for _, variant := range model.Variants {
				efforts = append(efforts, variant.Name)
			}
			if len(efforts) > 0 && !slices.Contains(efforts, "default") {
				efforts = append(efforts, "default")
			}
			models = append(models, chatModel{ID: provider.ID + "/" + model.ID, Label: model.DisplayName(), Efforts: efforts})
		}
	}
	if len(models) == 0 {
		return nil
	}
	var config codearts.Configuration
	offers := func(id string) bool {
		return slices.ContainsFunc(models, func(model chatModel) bool { return model.ID == id })
	}
	if get("/config", &config) != nil || !offers(config.Model) {
		config.Model = models[0].ID
		for _, model := range providerConfig.Default {
			if id := model.Name + "/" + model.Value; offers(id) {
				config.Model = id
				break
			}
		}
	}
	for index := range models {
		models[index].IsDefault = models[index].ID == config.Model
	}
	return &chatCatalog{Models: models}
}
