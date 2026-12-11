package core

import (
	_ "embed"
	"log"
	"path/filepath"

	"helico/internal/agents/cli"
	"helico/internal/backend"
	"helico/internal/managedskill"
)

const browserSkillName = "helico-browser"

//go:embed skills/helico-browser/SKILL.md
var browserSkill []byte

func browserSkillAvailable() bool {
	program, err := backend.CompanionPath("helico-mcp")
	return err == nil && cli.Executable(program)
}

// Agents without a launch-time skill bundle discover skills in their own config directory.
func (s *Server) installLocalBrowserSkill(agent string, env map[string]string) {
	dirs := s.localSkillDirs(agent)
	if len(dirs) == 0 {
		return
	}
	root := dirs[0]
	switch {
	case agent == "codex" && env["CODEX_HOME"] != "":
		root = filepath.Join(env["CODEX_HOME"], "skills")
	case agent == "codebuddy" && env["CODEBUDDY_CONFIG_DIR"] != "":
		root = filepath.Join(env["CODEBUDDY_CONFIG_DIR"], "skills")
	}
	if err := managedskill.Install(root, browserSkillName, browserSkill); err != nil {
		log.Printf("Install %s for %s: %v", browserSkillName, agent, err)
	}
}
