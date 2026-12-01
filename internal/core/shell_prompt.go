package core

import (
	"errors"
	"os"
	"path/filepath"
)

// These files wrap zsh's startup files and install a prompt only for the defaults.
var zshPromptFiles = []struct {
	name, contents string
}{
	{".zshenv", `# Read the user's .zshenv from its usual directory.
_helico_zdotdir=$ZDOTDIR
ZDOTDIR=${HELICO_USER_ZDOTDIR:-$HOME}
[[ -f $ZDOTDIR/.zshenv ]] && source $ZDOTDIR/.zshenv
[[ $ZDOTDIR == "${HELICO_USER_ZDOTDIR:-$HOME}" ]] && ZDOTDIR=$_helico_zdotdir
unset _helico_zdotdir
`},
	{".zprofile", `# Read the user's .zprofile from its usual directory.
_helico_zdotdir=$ZDOTDIR
ZDOTDIR=${HELICO_USER_ZDOTDIR:-$HOME}
[[ -f $ZDOTDIR/.zprofile ]] && source $ZDOTDIR/.zprofile
ZDOTDIR=$_helico_zdotdir
unset _helico_zdotdir
`},
	{".zshrc", `# Keep the user's prompt unless zsh is still using its default.
ZDOTDIR=${HELICO_USER_ZDOTDIR:-$HOME}
[[ -f $ZDOTDIR/.zshrc ]] && source $ZDOTDIR/.zshrc
if [[ -n $HELICO_USER_ZDOTDIR ]]; then ZDOTDIR=$HELICO_USER_ZDOTDIR; else unset ZDOTDIR; fi
unset HELICO_USER_ZDOTDIR
if [[ $PROMPT == '%n@%m %1~ %# ' || $PROMPT == '%m%# ' ]]; then
  autoload -Uz vcs_info add-zsh-hook
  zstyle ':vcs_info:*' enable git
  zstyle ':vcs_info:git:*' formats ' %b'
  zstyle ':vcs_info:git:*' actionformats ' %b|%a'
  _helico_vcs_info() { vcs_info }
  add-zsh-hook precmd _helico_vcs_info
  setopt prompt_subst
  PROMPT='%F{cyan}%1~%f%F{magenta}${vcs_info_msg_0_}%f %(?.%F{green}.%F{red})%#%f '
fi
`},
}

func (s *Server) terminalPromptEnv(shell string) (map[string]string, error) {
	if filepath.Base(shell) != "zsh" {
		return nil, nil
	}
	dir := filepath.Join(s.dataHome, "shell", "zsh")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	for _, file := range zshPromptFiles {
		name := filepath.Join(dir, file.name)
		if existing, err := os.ReadFile(name); err == nil && string(existing) == file.contents {
			continue
		}
		temp, err := os.CreateTemp(dir, ".zsh-")
		if err != nil {
			return nil, err
		}
		_, err = temp.WriteString(file.contents)
		if err = errors.Join(err, temp.Close()); err == nil {
			err = os.Rename(temp.Name(), name)
		}
		if err != nil {
			_ = os.Remove(temp.Name())
			return nil, err
		}
	}
	env := map[string]string{"ZDOTDIR": dir}
	if previous := os.Getenv("ZDOTDIR"); previous != "" {
		env["HELICO_USER_ZDOTDIR"] = previous
	}
	return env, nil
}
