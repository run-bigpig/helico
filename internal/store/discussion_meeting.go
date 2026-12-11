package store

import "helico/internal/protocol"

type DiscussionMeeting struct {
	DiscussionMedia
	Background string               `json:"background,omitempty"`
	Order      string               `json:"order,omitempty"`
	RoundRecap bool                 `json:"roundRecap,omitempty"`
	Consensus  *DiscussionConsensus `json:"consensus,omitempty"`
}

type DiscussionMedia struct {
	Materials []DiscussionMaterial `json:"materials,omitempty"`
	Images    []protocol.TaskImage `json:"images,omitempty"`
}

type DiscussionMaterial struct {
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
	Path string `json:"path,omitempty"`
}

type DiscussionConsensus struct {
	Proposal  string `json:"proposal"`
	Threshold int    `json:"threshold"`
}
