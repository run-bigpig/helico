package protocol

import (
	"os"
	"regexp"
)

const (
	DesktopID               = "dev.helico.desktop"
	DesktopName             = "袖蝶 Helico"
	DefaultRepository       = "run-bigpig/helico"
	PluginReleaseRepository = "run-bigpig/helico-plugins"
)

// These may be supplied with Go linker flags for published builds.
var (
	ProjectRepository = DefaultRepository
	PluginRepository  = PluginReleaseRepository
)

var githubRepository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)

func ValidGitHubRepository(value string) bool { return githubRepository.MatchString(value) }

func ConfiguredGitHubRepository(environment, fallback string) string {
	value := os.Getenv(environment)
	if value == "" {
		value = fallback
	}
	if ValidGitHubRepository(value) {
		return value
	}
	return ""
}

func DesktopRepository() string {
	return ConfiguredGitHubRepository("HELICO_PROJECT_REPOSITORY", ProjectRepository)
}
