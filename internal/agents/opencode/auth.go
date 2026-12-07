package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"helico/internal/agenthistory"
	"helico/internal/agents/cli"
	"helico/internal/process"
)

func ProbeAuth(ctx context.Context, program, home string) cli.AuthStatus {
	dbPath := credentialDatabase(ctx, program, home)
	hasKey, hasAccount, hasExternal := false, false, false
	if dbPath != "" {
		hasKey, hasAccount, hasExternal = databaseAuth(ctx, dbPath)
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "DEEPSEEK_API_KEY",
		"OPENROUTER_API_KEY", "OPENCODE_API_KEY", "GROQ_API_KEY", "MISTRAL_API_KEY", "XAI_API_KEY",
		"MOONSHOT_API_KEY", "ZHIPU_API_KEY", "ZAI_API_KEY", "MINIMAX_API_KEY"} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			hasKey = true
			break
		}
	}
	switch {
	case hasExternal || hasKey && hasAccount:
		return cli.AuthStatus{Mode: cli.ExternalProvider}
	case hasKey:
		return cli.AuthStatus{Mode: cli.APIKey}
	case hasAccount:
		return cli.AuthStatus{SignedIn: new(true)}
	default:
		return cli.AuthStatus{}
	}
}

func credentialDatabase(parent context.Context, program, home string) string {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, program, "debug", "paths", "db")
	command.Dir, command.WaitDelay = home, time.Second
	command.Env = append(command.Environ(), "OPENCODE_DISABLE_AUTOUPDATE=1")
	process.HideConsole(command)
	var output cli.ProbeBuffer
	command.Stdout = &output
	if command.Run() == nil {
		path := strings.TrimSpace(string(output.Bytes()))
		if path == ":memory:" {
			return ""
		}
		if filepath.IsAbs(path) && !strings.ContainsAny(path, "\r\n") {
			return path
		}
	}
	// Early v2 releases may not expose the path command.
	if os.Getenv("OPENCODE_DB") != "" {
		return ""
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "opencode", "opencode.db")
}

func databaseAuth(parent context.Context, path string) (key, oauth, external bool) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		// v2 imports this file when it first creates the database.
		var legacy map[string]struct{ Type, Key, Access, Refresh string }
		if json.Unmarshal(cli.ReadAuthFile(filepath.Join(filepath.Dir(path), "auth.json")), &legacy) == nil {
			for _, entry := range legacy {
				key = key || entry.Type == "api" && strings.TrimSpace(entry.Key) != ""
				oauth = oauth || entry.Type == "oauth" && (entry.Access != "" || entry.Refresh != "")
			}
		}
		return key, oauth, false
	}
	if err != nil || !info.Mode().IsRegular() {
		return false, false, false
	}
	db, err := agenthistory.OpenDatabase(path)
	if err != nil {
		return false, false, false
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	// Read credential types and presence directly from the v2 schema. The
	// query never returns the credential values or starts the OpenCode service.
	err = db.QueryRowContext(ctx, `
		WITH ranked AS (
			SELECT value, row_number() OVER (
				PARTITION BY integration_id ORDER BY active DESC, time_created DESC, id DESC
			) AS position
			FROM credential WHERE integration_id <> ''
		)
		SELECT
			COALESCE(MAX(kind = 'key' AND COALESCE(length(trim(json_extract(value, '$.key'))), 0) > 0), 0),
			COALESCE(MAX(kind = 'oauth' AND (COALESCE(length(json_extract(value, '$.access')), 0) > 0
				OR COALESCE(length(json_extract(value, '$.refresh')), 0) > 0)), 0),
			COALESCE(MAX(kind = 'external'), 0)
		FROM (
			SELECT CASE WHEN json_valid(value) THEN value ELSE '{}' END AS value,
				CASE WHEN json_valid(value) THEN json_extract(value, '$.type') END AS kind
			FROM ranked WHERE position = 1
		)`).Scan(&key, &oauth, &external)
	if err != nil {
		return false, false, false
	}
	return key, oauth, external
}
