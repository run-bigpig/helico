package imagegen

import (
	_ "embed"

	"helico/internal/managedskill"
)

//go:embed skills/helico-image/SKILL.md
var skill []byte

const SkillName = "helico-image"

func IsManagedSkill(path string, data []byte) bool { return managedskill.IsManagedSkill(path, data) }
func InstallSkill(root string) error               { return managedskill.Install(root, SkillName, skill) }
func RemoveSkill(root string) error                { return managedskill.Remove(root, SkillName) }
