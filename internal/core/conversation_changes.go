package core

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"

	"github.com/google/uuid"

	"helico/internal/git"
	"helico/internal/protocol"
)

type folderChanges struct {
	Path    string         `json:"path"`
	Branch  *string        `json:"branch"`
	Head    *string        `json:"head"`
	Commits []changeCommit `json:"commits"`
	Files   []changedFile  `json:"files"`
}

func (s *Server) conversationChangesCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var input struct{ ID, Project, File string }
	if json.Unmarshal(params, &input) != nil || uuid.Validate(input.ID) != nil || len(input.ID) != 36 {
		return nil, invalid("id must be a UUID")
	}
	if method == "conversations.diff" && (input.Project == "" || input.File == "") {
		return nil, invalid("project and file must be nonempty strings")
	}
	conversation, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	var projects []string
	if err := json.Unmarshal(conversation.ProjectPaths, &projects); err != nil {
		return nil, err
	}
	if method == "conversations.diff" {
		if !slices.Contains(projects, input.Project) {
			return nil, protocol.Reject("repo-not-found", input.Project+" is not one of the conversation's projects")
		}
		changes, root, head, err := inspectConversationFolder(ctx, input.Project, "")
		if err != nil {
			return nil, err
		}
		if change, ok := findChangedFile(root, changes.Files, input.File); ok {
			return gitFileDiff(ctx, root, head, change)
		}
		return nil, protocol.Reject("file-not-changed", input.File+" has no uncommitted change")
	}
	var starts map[string]string
	_ = json.Unmarshal(conversation.ProjectStarts, &starts)
	key := "conversation:" + conversation.ID + ":" + strconv.FormatInt(conversation.UpdatedAt, 10)
	return s.gitInspection(ctx, key, func(ctx context.Context) (any, error) {
		result := make([]folderChanges, 0, len(projects))
		for _, project := range projects {
			changes, _, _, err := inspectConversationFolder(ctx, project, starts[project])
			if err != nil {
				return nil, err
			}
			result = append(result, changes)
		}
		return result, nil
	})
}

func inspectConversationFolder(ctx context.Context, folder, start string) (folderChanges, string, string, error) {
	result := folderChanges{Path: folder, Files: []changedFile{}}
	root := git.Root(ctx, folder)
	if root == "" {
		return result, "", "", ctx.Err()
	}
	head := git.Commit(ctx, root, "HEAD")
	if len(head) >= 7 {
		result.Head = optionalText(head[:7])
	}
	result.Branch = optionalText(git.Read(ctx, root, "symbolic-ref", "--quiet", "--short", "HEAD"))
	if start != "" && head != "" {
		anchor := git.Commit(ctx, root, start)
		if anchor != "" {
			base := git.Read(ctx, root, "merge-base", anchor, head)
			if base != "" {
				commits, err := gitCommitsSince(ctx, root, base)
				if err != nil {
					return result, root, head, err
				}
				result.Commits = commits
			}
		}
	}
	files, err := gitChangedFiles(ctx, root, head)
	result.Files = files
	return result, root, head, err
}
