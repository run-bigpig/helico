package core

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type projectConfigSuggestion struct {
	Config projectConfig `json:"config"`
	From   []string      `json:"from"`
}

// Suggest the same commands as the existing project form. They run only when a saved config is used.
func suggestProjectConfig(top string) projectConfigSuggestion {
	suggestion := projectConfigSuggestion{From: []string{}}
	if top == "" {
		return suggestion
	}
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(top, name))
		return err == nil
	}
	for _, name := range []string{".env", ".env.local", ".env.development.local", ".env.test.local"} {
		if has(name) {
			suggestion.Config.Copy = append(suggestion.Config.Copy, name)
		}
	}
	var setup, check []string
	add := func(from, prep, test string) {
		suggestion.From = append(suggestion.From, from)
		if prep != "" {
			setup = append(setup, prep)
		}
		if test != "" {
			check = append(check, test)
		}
	}
	if has("package.json") {
		manager, install, scriptPrefix := "npm", "npm install", "npm run "
		switch {
		case has("pnpm-lock.yaml"):
			manager, install, scriptPrefix = "pnpm", "pnpm install", "pnpm "
		case has("yarn.lock"):
			manager, install, scriptPrefix = "yarn", "yarn install", "yarn "
		case has("bun.lock") || has("bun.lockb"):
			manager, install, scriptPrefix = "bun", "bun install", "bun run "
		case has("package-lock.json"):
			install = "npm ci"
		}
		var config struct{ Scripts map[string]any }
		readProjectSuggestionJSON(top, "package.json", &config)
		var scripts []string
		for _, name := range []string{"typecheck", "test"} {
			if script, found := config.Scripts[name].(string); found && !strings.Contains(script, "no test specified") {
				command := scriptPrefix + name
				if manager == "npm" && name == "test" {
					command = "npm test"
				}
				scripts = append(scripts, command)
			}
		}
		add(manager, install, strings.Join(scripts, " && "))
	}
	if has("go.mod") {
		add("Go", "go mod download", "go vet ./... && go test ./...")
	}
	if has("Cargo.toml") {
		add("Cargo", "cargo fetch", "cargo test")
	}
	switch {
	case has("uv.lock"):
		add("uv", "uv sync", "uv run pytest")
	case has("poetry.lock"):
		add("Poetry", "poetry install", "poetry run pytest")
	case has("requirements.txt"):
		add("pip", "python3 -m venv .venv && .venv/bin/pip install -r requirements.txt", ".venv/bin/python -m pytest")
	}
	switch {
	case has("pom.xml"):
		command := "mvn"
		if has("mvnw") {
			command = "./mvnw"
		}
		add("Maven", command+" -q -DskipTests dependency:go-offline", command+" -q test")
	case has("build.gradle") || has("build.gradle.kts"):
		command := "gradle"
		if has("gradlew") {
			command = "./gradlew"
		}
		add("Gradle", "", command+" test")
	}
	if has("Gemfile") {
		test := "bundle exec rake test"
		if has("spec") {
			test = "bundle exec rspec"
		}
		add("Bundler", "bundle install", test)
	}
	if has("composer.json") {
		var test string
		if has("phpunit.xml") || has("phpunit.xml.dist") {
			test = "vendor/bin/phpunit"
		}
		add("Composer", "composer install", test)
	}
	suggestion.Config.Setup = optionalText(strings.Join(setup, " && "))
	suggestion.Config.Check = optionalText(strings.Join(check, " && "))
	if command, from := importedProjectSetup(top); command != "" {
		suggestion.Config.Setup = &command
		suggestion.From = append([]string{from}, suggestion.From...)
	}
	return suggestion
}

func importedProjectSetup(top string) (command, from string) {
	var superset struct{ Setup json.RawMessage }
	if readProjectSuggestionJSON(top, ".superset/config.json", &superset) {
		var lines []string
		var line string
		if json.Unmarshal(superset.Setup, &line) == nil {
			lines = []string{line}
		} else if json.Unmarshal(superset.Setup, &lines) != nil {
			lines = nil
		}
		var setup []string
		for _, line := range lines {
			if line = strings.TrimSpace(line); line != "" {
				setup = append(setup, line)
			}
		}
		if len(setup) != 0 {
			return strings.Join(setup, "\n"), "Superset"
		}
	}
	var conductor struct{ Scripts struct{ Setup string } }
	if readProjectSuggestionJSON(top, "conductor.json", &conductor) {
		return strings.TrimSpace(conductor.Scripts.Setup), "Conductor"
	}
	return "", ""
}

func readProjectSuggestionJSON(top, name string, result any) bool {
	const limit = 256 * 1024
	path := filepath.Join(top, name)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	return err == nil && len(data) <= limit && json.Unmarshal(data, result) == nil
}
