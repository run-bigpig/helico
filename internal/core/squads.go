package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
)

type squadMember struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Agent      string        `json:"agent"`
	Model      *string       `json:"model"`
	Effort     *string       `json:"effort"`
	Role       string        `json:"role"`
	Capability string        `json:"capability"`
	ProfileID  *string       `json:"profileId,omitempty"`
	Profile    *agentProfile `json:"profile,omitempty"`
}

func (m *squadMember) UnmarshalJSON(raw []byte) error {
	type member squadMember
	fields, err := object(raw)
	if err != nil {
		return err
	}
	for _, key := range []string{"role", "capability", "profile"} {
		if string(fields[key]) == "null" {
			return errors.New(key + " cannot be null")
		}
	}
	decoded := member{Capability: "readOnly"}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	if fields["profile"] != nil {
		profile, err := readAgentProfile(fields["profile"])
		if err != nil || !channelUUID(profile.ID) || profile.Name == "" || !slices.Contains(agentKinds, profile.Agent) {
			return errors.New("invalid member profile snapshot")
		}
		decoded.Profile = &profile
	}
	*m = squadMember(decoded)
	return nil
}

type squadFields struct {
	Name         string        `json:"name"`
	Description  string        `json:"description"`
	Instructions string        `json:"instructions"`
	Members      []squadMember `json:"members"`
	LeaderID     string        `json:"leaderId"`
}

type squadRecord struct {
	squadFields
	ID         string `json:"id"`
	ArchivedAt *int64 `json:"archivedAt"`
	CreatedAt  int64  `json:"createdAt"`
	UpdatedAt  int64  `json:"updatedAt"`
}

func decodeSquadFields(raw json.RawMessage, fields map[string]json.RawMessage) (squadFields, error) {
	var squad squadFields
	if err := json.Unmarshal(raw, &squad); err != nil {
		return squad, invalid(err.Error())
	}
	if string(fields["description"]) == "null" || string(fields["instructions"]) == "null" {
		return squad, invalid("squad description and instructions cannot be null")
	}
	squad.Name = strings.TrimSpace(squad.Name)
	squad.Description = strings.TrimSpace(squad.Description)
	squad.Instructions = strings.TrimSpace(squad.Instructions)
	if squad.Name == "" || textLength(squad.Name) > 200 || textLength(squad.Description) > 2000 || textLength(squad.Instructions) > 10000 ||
		len(squad.Members) < 2 || len(squad.Members) > 5 || !channelUUID(squad.LeaderID) {
		return squad, invalid("invalid squad name, description, instructions, members or leader")
	}
	ids := make(map[string]bool, len(squad.Members))
	names := make(map[string]bool, len(squad.Members))
	var readOnlyLeader, developer, duplicate bool
	for index := range squad.Members {
		member := &squad.Members[index]
		member.Name = strings.TrimSpace(member.Name)
		member.Role = strings.TrimSpace(member.Role)
		if !channelUUID(member.ID) || member.ProfileID != nil && !channelUUID(*member.ProfileID) ||
			member.Name == "" || textLength(member.Name) > 60 || textLength(member.Role) > 2000 || !slices.Contains(agentKinds, member.Agent) ||
			member.Capability != "readOnly" && member.Capability != "develop" {
			return squad, invalid("invalid squad member")
		}
		for _, option := range []*string{member.Model, member.Effort} {
			if option != nil {
				*option = strings.TrimSpace(*option)
				if *option == "" || textLength(*option) > 200 {
					return squad, invalid("invalid squad member model or effort")
				}
			}
		}
		name := strings.ToLower(member.Name)
		duplicate = duplicate || ids[member.ID] || names[name]
		ids[member.ID], names[name] = true, true
		readOnlyLeader = readOnlyLeader || member.ID == squad.LeaderID && member.Capability == "readOnly"
		developer = developer || member.Capability == "develop"
	}
	if !readOnlyLeader {
		return squad, invalid("队长必须是只读成员")
	}
	if !developer {
		return squad, invalid("至少需要一名开发成员")
	}
	if duplicate {
		return squad, invalid("成员标识和名称不能重复")
	}
	return squad, nil
}

func (s *Server) squadCatalogCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "squads.list" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		rows, err := s.db.Squads(ctx)
		if err != nil {
			return nil, err
		}
		squads := make([]squadRecord, len(rows))
		for index, row := range rows {
			if err := json.Unmarshal(row, &squads[index]); err != nil {
				return nil, err
			}
		}
		return squads, nil
	}
	fields, err := object(raw)
	if err != nil {
		return nil, invalid("expected an object")
	}
	var id string
	if method != "squads.create" && (json.Unmarshal(fields["id"], &id) != nil || !channelUUID(id)) {
		return nil, invalid("expected a squad ID")
	}
	s.squadWrites.Lock()
	defer s.squadWrites.Unlock()
	var squad squadRecord
	var saved json.RawMessage
	now := time.Now().UnixMilli()
	if method == "squads.archive" {
		var archived *bool
		if json.Unmarshal(fields["archived"], &archived) != nil || archived == nil {
			return nil, invalid("archived must be a boolean")
		}
		var at *int64
		if *archived {
			at = &now
		}
		saved, err = s.db.ArchiveSquad(ctx, id, at, now)
	} else {
		squad.squadFields, err = decodeSquadFields(raw, fields)
		if err != nil {
			return nil, err
		}
		if method == "squads.create" {
			squad.ID = uuid.NewString()
			squad.CreatedAt, squad.UpdatedAt = now, now
			err = s.db.CreateSquad(ctx, squad.ID, encodeJSON(squad))
		} else {
			saved, err = s.db.UpdateSquad(ctx, id, encodeJSON(squad.squadFields), now)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, protocol.Reject("squad-not-found", "团队不存在")
	}
	if err != nil {
		return nil, err
	}
	if saved != nil {
		if err := json.Unmarshal(saved, &squad); err != nil {
			return nil, err
		}
	}
	s.broadcast("squads.changed", map[string]any{"squad": squad})
	return squad, nil
}
