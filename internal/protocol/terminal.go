package protocol

type Terminal struct {
	ID             string  `json:"id"`
	SessionID      string  `json:"sessionId"`
	Cwd            string  `json:"cwd"`
	Title          string  `json:"title"`
	CreatedAt      int64   `json:"createdAt"`
	ConversationID *string `json:"conversationId"`
	Command        *string `json:"command"`
	Exited         bool    `json:"exited"`
	ExitCode       *int    `json:"exitCode"`
	Purpose        *string `json:"purpose"`
}

type TerminalRun struct {
	Outcome  string    `json:"outcome"`
	Terminal *Terminal `json:"terminal,omitempty"`
}

type TerminalOutput struct {
	ID        string `json:"id"`
	Command   string `json:"command"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
	Running   bool   `json:"running"`
	ExitCode  *int   `json:"exitCode"`
}
