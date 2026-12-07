// Package accounts manages persisted Agent accounts and their isolated configuration directories.
package accounts

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"helico/internal/privatejson"
)

// CredentialProvider identifies account keys in the credential store.
const CredentialProvider = "agent-account"

// IDPattern matches account IDs accepted by the account registry.
const IDPattern = `^[a-z0-9][a-z0-9-]{0,39}$`

var agentAccountID = regexp.MustCompile(IDPattern)
var accountAgents = []string{"claude", "codex", "codebuddy"}
var codeBuddyEditions = map[string]string{"international": "", "china": "internal", "ioa": "ioa"}

// Account identifies an Agent account and its saved metadata.
type Account struct {
	ID        string  `json:"id"`
	Agent     string  `json:"agent"`
	Label     *string `json:"label"`
	Email     *string `json:"email"`
	Plan      *string `json:"plan"`
	CreatedAt int64   `json:"createdAt"`
	Edition   *string `json:"edition,omitempty"`
}

// AccountView adds the observed sign-in state to an account.
type AccountView struct {
	Account
	SignedIn bool `json:"signedIn"`
}

// View lists accounts and current selections for the account RPC.
type View struct {
	Accounts      []AccountView           `json:"accounts"`
	Active        map[string]string       `json:"active"`
	AutoSwitch    bool                    `json:"autoSwitch"`
	DefaultModels map[string]ModelBinding `json:"defaultModels,omitempty"`
}

type ModelBinding struct {
	Model         string  `json:"model"`
	ModelProvider *string `json:"modelProvider"`
	Effort        *string `json:"effort"`
}

// File holds the persisted account metadata and selection state.
type File struct {
	Version       int                     `json:"version"`
	Accounts      []Account               `json:"accounts"`
	Active        map[string]string       `json:"active"`
	AutoSwitch    bool                    `json:"autoSwitch"`
	DefaultModels map[string]ModelBinding `json:"defaultModels,omitempty"`
}

// Ref identifies an account within an Agent.
type Ref struct{ Agent, ID string }

// Load reads the persisted accounts. On an unreadable file it returns the defaults and the error.
func Load(dataHome string) (File, error) {
	defaults := File{Version: 1, Accounts: []Account{}, Active: map[string]string{}, AutoSwitch: true}
	path := filepath.Join(dataHome, "agent-accounts.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return defaults, nil
	}
	if err != nil {
		return defaults, err
	}
	var saved File
	if err := json.Unmarshal(raw, &saved); err != nil {
		return defaults, fmt.Errorf("invalid account file %s: %w", path, err)
	}
	if saved.Version != 1 || saved.Active == nil || saved.Accounts == nil {
		return defaults, fmt.Errorf("invalid account file %s", path)
	}
	return saved, nil
}

// Save writes account metadata atomically with private permissions.
func Save(dataHome string, file File) error {
	return privatejson.Write(filepath.Join(dataHome, "agent-accounts.json"), file)
}

// Supports reports whether an Agent has account management.
func Supports(agent string) bool {
	return slices.Contains(accountAgents, agent)
}

// CodeBuddyEnvironment maps a supported edition to its CLI environment value.
func CodeBuddyEnvironment(edition string) (string, bool) {
	value, ok := codeBuddyEditions[edition]
	return value, ok
}

// Effective honors a known selection and otherwise returns the active ID.
func (file *File) Effective(agent string, selected *string) string {
	if selected != nil {
		if _, found := file.Find(Ref{agent, *selected}); found {
			return *selected
		}
	}
	return file.ActiveOf(agent)
}

// Find looks up an account, including the built-in default.
func (file *File) Find(ref Ref) (Account, bool) {
	if !Supports(ref.Agent) || !agentAccountID.MatchString(ref.ID) {
		return Account{}, false
	}
	for _, account := range file.Accounts {
		if account.Agent == ref.Agent && account.ID == ref.ID {
			return account, true
		}
	}
	return Account{Agent: ref.Agent, ID: ref.ID}, ref.ID == "default"
}

// ActiveOf returns the selected account ID, falling back to the default.
func (file *File) ActiveOf(agent string) string {
	if id := file.Active[agent]; id != "" {
		if _, found := file.Find(Ref{agent, id}); found {
			return id
		}
	}
	return "default"
}

// Upsert replaces or appends the account metadata.
func (file *File) Upsert(account Account) {
	for index, current := range file.Accounts {
		if current.Agent == account.Agent && current.ID == account.ID {
			file.Accounts[index] = account
			return
		}
	}
	file.Accounts = append(file.Accounts, account)
}

// View combines persisted accounts with their observed sign-in state.
func (file *File) View(signedIn map[Ref]bool) View {
	view := View{Accounts: []AccountView{}, Active: make(map[string]string), AutoSwitch: file.AutoSwitch, DefaultModels: file.DefaultModels}
	for _, agent := range accountAgents {
		ref := Ref{agent, "default"}
		account, _ := file.Find(ref)
		view.Accounts = append(view.Accounts, AccountView{account, signedIn[ref]})
		for _, saved := range file.Accounts {
			if saved.Agent == agent && saved.ID != "default" && agentAccountID.MatchString(saved.ID) {
				view.Accounts = append(view.Accounts, AccountView{saved, signedIn[Ref{agent, saved.ID}]})
			}
		}
		view.Active[agent] = file.ActiveOf(agent)
	}
	return view
}
