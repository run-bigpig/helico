package core

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

var portOwnerPattern = regexp.MustCompile(`^(conversation|terminal):([0-9a-f-]{36})$`)

func (s *Server) portCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == "ports.list" {
		if err := validateEmptyObjectParams(params); err != nil {
			return nil, err
		}
		result := s.portScans.DoChan("ports", func() (any, error) {
			scan, cancel := context.WithTimeout(s.ctx, 20*time.Second)
			defer cancel()
			return s.listListeningPorts(scan), nil
		})
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case answer := <-result:
			return answer.Val, answer.Err
		}
	}
	ref, err := protocol.ParsePortRef(params)
	if err != nil {
		return nil, invalid(err.Error())
	}
	conn, err := s.sessionDaemon(ctx)
	if err != nil {
		return nil, err
	}
	ports, err := s.ownedListeningPorts(ctx, conn)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(ports, func(port protocol.ListeningPort) bool { return port.PortRef == ref }) {
		return nil, changedPort()
	}
	if err := conn.Call(ctx, "portsStop", ref, nil); err != nil {
		switch err.Error() {
		case "port-process-changed":
			return nil, changedPort()
		case "port-process-protected":
			return nil, protocol.Reject("port-process-protected", "此端口属于 Agent 主进程，无法停止。")
		default:
			return nil, err
		}
	}
	return terminalOK, nil
}

func changedPort() error {
	return protocol.Reject("port-process-changed", "服务已经结束或端口归属发生变化，请刷新后重试。")
}

func (s *Server) listListeningPorts(ctx context.Context) protocol.PortList {
	conn, err := s.sessionDaemon(ctx)
	if err == nil {
		var ports []protocol.ListeningPort
		ports, err = s.ownedListeningPorts(ctx, conn)
		if err == nil {
			return protocol.PortList{Ports: ports}
		}
	}
	problem := "无法读取监听端口：" + err.Error()
	if err.Error() == "unknown-method" {
		problem = "当前 daemon 不支持端口管理，请重启 helico daemon。"
	}
	return protocol.PortList{Ports: []protocol.ListeningPort{}, Problem: &problem}
}

func (s *Server) ownedListeningPorts(ctx context.Context, conn *daemon.Client) ([]protocol.ListeningPort, error) {
	var hosted []protocol.HostedPort
	if err := conn.Call(ctx, "portsList", nil, &hosted); err != nil {
		return nil, err
	}
	if len(hosted) == 0 {
		return []protocol.ListeningPort{}, nil
	}
	terminals, err := s.db.Terminals(ctx)
	if err != nil {
		return nil, err
	}
	conversations, err := s.db.AllConversations(ctx)
	if err != nil {
		return nil, err
	}
	tasks, err := s.db.Tasks(ctx, "")
	if err != nil {
		return nil, err
	}
	return ownedPorts(hosted, terminals, conversations, tasks), nil
}

func ownedPorts(hosted []protocol.HostedPort, terminals []protocol.Terminal, conversations []store.Conversation, tasks []protocol.Task) []protocol.ListeningPort {
	ports := make([]protocol.ListeningPort, 0, len(hosted))
	labels := make(map[string]map[int]string)
	for _, entry := range hosted {
		terminal, conversation := -1, -1
		if entry.SessionID != "" {
			terminal = slices.IndexFunc(terminals, func(item protocol.Terminal) bool { return item.SessionID == entry.SessionID })
			conversation = slices.IndexFunc(conversations, func(item store.Conversation) bool { return derefText(item.SessionID) == entry.SessionID })
		} else if owner := portOwnerPattern.FindStringSubmatch(entry.Owner); owner != nil {
			if owner[1] == "terminal" {
				terminal = slices.IndexFunc(terminals, func(item protocol.Terminal) bool { return item.ID == owner[2] })
			} else {
				conversation = slices.IndexFunc(conversations, func(item store.Conversation) bool { return item.ID == owner[2] })
			}
		}
		if terminal == -1 && (conversation == -1 || !entry.CanStop) {
			continue
		}
		port := protocol.ListeningPort{HostedPort: entry}
		if terminal != -1 {
			item := terminals[terminal]
			port.TerminalID, port.ConversationID, port.Cwd = &item.ID, item.ConversationID, item.Cwd
			if item.ConversationID != nil {
				conversation = slices.IndexFunc(conversations, func(each store.Conversation) bool { return each.ID == *item.ConversationID })
			}
		} else {
			port.Cwd = conversations[conversation].WorkspacePath
		}
		if entry.Cwd != nil {
			port.Cwd = *entry.Cwd
		}
		task := -1
		if conversation != -1 {
			port.TaskID = conversations[conversation].TaskID
			if port.TaskID != nil {
				task = slices.IndexFunc(tasks, func(item protocol.Task) bool { return item.ID == *port.TaskID })
			}
		} else if port.ConversationID == nil && entry.Cwd != nil && *entry.Cwd != "" {
			task, conversation = portWorktree(port.Cwd, tasks, conversations)
		}
		folder := port.Cwd
		longest := ""
		chooseRoot := func(root string) {
			if len(root) > len(longest) && portInDirectory(port.Cwd, root) {
				longest = root
			}
		}
		if task != -1 {
			port.TaskID = &tasks[task].ID
			for _, repo := range tasks[task].Repos {
				chooseRoot(derefText(repo.WorktreePath))
			}
		}
		if conversation != -1 {
			item := conversations[conversation]
			port.ConversationID = &item.ID
			var roots []string
			if json.Unmarshal(item.ProjectPaths, &roots) == nil {
				for _, root := range roots {
					chooseRoot(root)
				}
			}
		}
		if longest != "" {
			folder = longest
		}
		if _, ok := labels[folder]; !ok {
			labels[folder] = readPortLabels(folder)
		}
		if label := labels[folder][entry.Port]; label != "" {
			port.Label = &label
		}
		ports = append(ports, port)
	}
	return ports
}

func portInDirectory(path, root string) bool {
	if root == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func portWorktree(cwd string, tasks []protocol.Task, conversations []store.Conversation) (int, int) {
	task := -1
	for i, item := range tasks {
		if slices.ContainsFunc(item.Repos, func(repo protocol.TaskRepo) bool { return portInDirectory(cwd, derefText(repo.WorktreePath)) }) {
			if task != -1 {
				task = -1
				break
			}
			task = i
		}
	}
	if task != -1 {
		conversation := slices.IndexFunc(conversations, func(item store.Conversation) bool { return item.ID == derefText(tasks[task].ConversationID) })
		return task, conversation
	}
	conversation := -1
	for i, item := range conversations {
		if item.TaskID == nil && portInDirectory(cwd, item.WorkspacePath) {
			if conversation != -1 {
				return -1, -1
			}
			conversation = i
		}
	}
	return -1, conversation
}

func readPortLabels(folder string) map[int]string {
	const maxSize = 64 * 1024
	if folder == "" {
		return nil
	}
	path := filepath.Join(folder, ".helico", "ports.json")
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	var config struct {
		Ports []struct {
			Port  int
			Label string
		}
	}
	if err != nil || len(data) > maxSize || json.Unmarshal(data, &config) != nil || len(config.Ports) > 200 {
		return nil
	}
	labels := make(map[int]string, len(config.Ports))
	for _, entry := range config.Ports {
		label := strings.TrimSpace(entry.Label)
		if entry.Port < 1 || entry.Port > 65535 || label == "" || textLength(label) > 80 {
			return nil
		}
		labels[entry.Port] = label
	}
	return labels
}
