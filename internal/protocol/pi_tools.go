package protocol

type PiFileChange struct {
	Path    string       `json:"path"`
	Content *string      `json:"content,omitempty"`
	Edits   []PiTextEdit `json:"edits,omitempty"`
}

type PiTextEdit struct {
	Old *string `json:"oldText"`
	New *string `json:"newText"`
}
