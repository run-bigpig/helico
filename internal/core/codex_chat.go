package core

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"helico/internal/agents/accounts"
	"helico/internal/agents/claude"
	"helico/internal/agents/codex"
	"helico/internal/agents/jsonrpc"
	"helico/internal/attachments"
	"helico/internal/protocol"
)

func encodeJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}

type chatRecord struct {
	claudeQuota *claude.RateLimit
	Dir         string              `json:"dir"`
	At          int64               `json:"at"`
	Frame       json.RawMessage     `json:"frame,omitempty"`
	End         *int64              `json:"end,omitempty"`
	Ref         string              `json:"ref,omitempty"`
	RequestID   string              `json:"requestId,omitempty"`
	Resolution  string              `json:"resolution,omitempty"`
	Chosen      string              `json:"chosen,omitempty"`
	Option      string              `json:"option,omitempty"`
	Value       string              `json:"value,omitempty"`
	Effort      string              `json:"effort,omitempty"`
	Text        *string             `json:"text,omitempty"`
	Held        bool                `json:"held,omitempty"`
	Release     bool                `json:"release,omitempty"`
	Ask         *chatAsk            `json:"ask,omitempty"`
	Item        chatItem            `json:"item,omitempty"`
	ID          string              `json:"id,omitempty"`
	Level       string              `json:"level,omitempty"`
	Action      *chatRetryAction    `json:"action,omitempty"`
	Code        json.RawMessage     `json:"code,omitempty"`
	Stderr      *string             `json:"stderr,omitempty"`
	Images      []chatImage         `json:"images,omitempty"`
	References  []json.RawMessage   `json:"references,omitempty"`
	Answers     map[string][]string `json:"answers,omitempty"`
}

type chatImage struct {
	ID     string `json:"id"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type chatItem map[string]any

type chatApproval struct {
	ID            json.RawMessage
	Decisions     map[string]json.RawMessage
	Plan          bool
	Browser       bool
	ExternalWrite bool
	Terminal      bool
	DSHQuestion   bool
	DSHPlan       bool
	DSHLegacy     bool
	DSHOnce       bool
	Claude        *claude.Permission
	ACP           *acpPermission
	ACPQuestion   bool
	CursorMethod  string
	ZCode         bool
	ZCodeQuestion bool
}

type chatMessage struct {
	role, text, key string
	complete        bool
	at              int64
}

type chatDriver struct {
	defaultModel      *accounts.ModelBinding
	agent             string
	handoff           *chatRecord
	resumeHistory     string
	claude            *claudeChat
	acp               *acpChat
	zcode             *zcodeChat
	pi                *piChat
	locked            bool
	offeredModes      []string
	planning          bool
	stageID           string
	threadID          string
	turnID            string
	turnRef           string
	lastTurn          string
	codexLimit        *string
	codexReconnecting bool
	lastActive        int64
	firstRecordAt     int64
	codexMetering     codexTurnUsage
	codexBackground   codexBackground
	assistant         string
	turns             int
	model             string
	effort            string
	permission        string
	modelList         json.RawMessage
	providerModels    []chatModel
	knowledge         *knowledgeBase
	configModel       string
	optionChanges     map[string]string
	queue             []chatQueued
	queueVersion      int
	steering          map[string]chatQueued
	steers            int
	requests          map[string]string
	pending           map[string]chatApproval
	dshPlanReplies    map[string]string
	dshModeControl    bool
	dshGrants         map[string]dshGrant
	automatic         map[string]jsonrpc.Frame
	cwd               string
	references        []string
	items             map[string]chatItem
	order             []string
	messages          []chatMessage
}

func newCodexChat(stageID string) *chatDriver {
	return &chatDriver{
		agent: "codex", stageID: stageID, requests: map[string]string{}, pending: map[string]chatApproval{},
		items: map[string]chatItem{}, automatic: map[string]jsonrpc.Frame{},
		optionChanges: map[string]string{},
		steering:      map[string]chatQueued{},
		codexBackground: codexBackground{processes: make(map[string]string), stops: make(map[string]string),
			listed: make(map[string]bool), running: make(map[string]bool)},
	}
}

// Each update replaces the prior item for this stage and ID. Replaying the same log produces
// the same revisions, including when app-server ended in the middle of a streamed message.
func (c *chatDriver) put(id string, at int64, item chatItem) chatItem {
	revision := 1
	if previous := c.items[id]; previous != nil {
		revision, _ = previous["revision"].(int)
		if revision == 0 {
			// Snapshot records decoded from old logs carry JSON numbers.
			number, _ := previous["revision"].(float64)
			revision = int(number)
		}
		revision++
		item["at"] = previous["at"]
	} else {
		c.order = append(c.order, id)
		item["at"] = at
	}
	item["id"], item["stageId"], item["revision"] = id, c.stageID, revision
	c.items[id] = item
	return item
}

func (c *chatDriver) page() []chatItem {
	items := make([]chatItem, 0, len(c.order))
	for _, id := range c.order {
		items = append(items, c.items[id])
	}
	return items
}

func (c *chatDriver) optionsState(at int64) chatItem {
	models := []chatModel{}
	if catalog := codexModelList(c.modelList, c.configModel); catalog != nil {
		models = catalog.Models
	}
	effort := c.effort
	if effort == "" {
		for _, model := range models {
			if model.ID == c.model {
				effort = model.DefaultEffort
				break
			}
		}
	}
	state := maps.Clone(c.items["state"])
	if state == nil {
		state = chatItem{
			"id": "state", "kind": "state", "at": at, "stageId": c.stageID, "revision": 1,
			"todos": []any{}, "queue": []any{}, "commands": []any{}, "context": nil, "activity": nil,
			"queued": nil, "turnUsage": nil, "steerable": false,
		}
	}
	modes := c.offeredModes
	if modes == nil {
		modes = codexPermissionModes(false, c.locked, false)
	}
	state["permissionModes"], state["models"] = modes, models
	state["permissionMode"] = nil
	if c.permission != "" {
		state["permissionMode"] = c.permission
	}
	state["model"], state["effort"] = optionalText(c.model), optionalText(effort)
	if c.claude != nil {
		c.claudeOptionsState(state)
	}
	if c.acp != nil {
		c.acp.optionsState(c, state)
	}
	if c.zcode != nil {
		state["models"] = c.zcode.models
	}
	if c.pi != nil {
		state["models"] = c.pi.models
		if !c.pi.managedTools {
			state["permissionModes"] = slices.DeleteFunc(slices.Clone(modes), func(mode string) bool {
				return mode == "acceptEdits" || mode == "plan"
			})
		}
	}
	if c.providerModels != nil {
		state["models"] = c.providerModels
		if c.model != "" {
			state["model"] = optionalText(c.model)
		}
	}
	c.setDeliveryState(state)
	return state
}

func (c *chatDriver) refreshOptions(at int64) []chatItem {
	if !c.ready() {
		return nil
	}
	return []chatItem{c.put("state", at, c.optionsState(at))}
}

func (c *chatDriver) ready() bool {
	if c.claude != nil {
		return c.claude.initialized
	}
	if c.zcode != nil {
		return c.zcode.session != "" && c.zcode.snapshot && c.zcode.read
	}
	if c.pi != nil {
		return c.pi.stateRead && c.pi.modelsRead && c.model != ""
	}
	return c.threadID != ""
}

type chatDiff struct {
	Path   string `json:"path"`
	Change string `json:"change"`
	Patch  string `json:"patch"`
}

func (c *chatDriver) finishTurn(event codex.Event, status string, failure *string, at int64) []chatItem {
	if c.turnRef == "" || event.Turn.ID != "" && c.turnID != "" && event.Turn.ID != c.turnID {
		return nil
	}
	result := []chatItem{}
	for _, item := range c.page() {
		if c.agent == "codex" && item["kind"] == "tool" && item["status"] == "running" && item["display"] != nil {
			updated := maps.Clone(item)
			updated["status"] = "interrupted"
			result = append(result, c.put(item["id"].(string), at, updated))
		}
		if item["streaming"] == true {
			updated := chatItem{"kind": item["kind"], "text": item["text"], "streaming": false}
			result = append(result, c.put(item["id"].(string), at, updated))
		}
	}
	pending := c.pendingIDs(false)
	if c.claude != nil || c.acp != nil {
		pending = append(pending, c.pendingIDs(true)...)
	}
	for _, requestID := range pending {
		if c.pending[requestID].ExternalWrite {
			continue
		}
		if item := c.resolveApproval(requestID, "cancelled", at); item != nil {
			result = append(result, item)
		}
	}
	clear(c.dshGrants)
	turn := c.put("turn:"+c.turnRef, at, chatItem{
		"kind": "turn", "state": status, "error": failure, "durationMs": event.Turn.DurationMs,
		"providerRef": optionalText(c.turnID),
	})
	if c.agent == "codex" {
		if metering := c.codexMetering.finish(); metering != nil {
			turn["metering"] = metering
			var input, output int64
			for _, model := range metering.Models {
				input += model.Input
				output += model.Output
			}
			turn["usage"] = map[string]int64{"input": input, "output": output}
		}
	}
	if c.assistant != "" {
		c.messages = append(c.messages, chatMessage{"assistant", c.assistant, "chat:" + c.turnRef + ":assistant", true, at})
	}
	result = append(result, turn)
	if c.agent == "codex" && status == "failed" && (c.codexLimit != nil ||
		event.Turn.Error != nil && isCodexUsageLimit(event.Turn.Error.Info)) {
		message := failure
		if message == nil {
			message = c.codexLimit
		}
		result = append(result, c.put("limit:"+c.turnRef, at, chatItem{"kind": "usageLimit", "message": message, "resetsAt": nil}))
	}
	c.codexLimit = nil
	c.codexReconnecting = false
	c.turnRef, c.turnID, c.assistant = "", "", ""
	c.lastTurn = status
	if c.agent == "codex" && status == "completed" {
		result = append(result, c.markCodexBackground(at)...)
	}
	if status != "completed" {
		for i := range c.queue {
			c.queue[i].Held = true
		}
		if len(c.queue) > 0 {
			c.queueVersion++
		}
	}
	return result
}

func (c *chatDriver) apply(record chatRecord) (items []chatItem) {
	c.lastActive = max(c.lastActive, record.At)
	if c.firstRecordAt == 0 {
		c.firstRecordAt = record.At
	}
	if record.Dir == "handoff" {
		c.handoff = &record
		return nil
	}
	if record.Dir == "agent-default-model" {
		_ = json.Unmarshal(record.Frame, &c.defaultModel)
		return nil
	}
	if record.Dir == "resume-history" {
		c.resumeHistory = record.Value
		return nil
	}
	queueVersion := c.queueVersion
	defer func() {
		state := c.items["state"]
		if state != nil && (queueVersion != c.queueVersion || state["steerable"] != c.canSteer()) {
			updated := maps.Clone(state)
			c.setDeliveryState(updated)
			items = append(items, c.put("state", record.At, updated))
		}
	}()
	if record.Dir == "queue" {
		c.applyQueueRecord(record)
		return nil
	}
	if record.Dir == "knowledge" {
		if base, valid := parseKnowledgeBase(json.RawMessage(record.Value)); valid && base != nil {
			c.knowledge = base
			if !base.Write && !slices.Contains(c.references, base.Path) {
				c.references = append(c.references, base.Path)
			}
		}
		return nil
	}
	if record.Dir == "exit" {
		var items []chatItem
		if c.acp != nil {
			c.dropCursorPlan()
			if c.agent == "cursor" {
				items = c.interruptCursorChildren(record.At)
				items = append(items, c.endCursorWatch(record.At)...)
			}
		}
		message := "Agent 已退出"
		items = append(items, c.finishTurn(codex.Event{}, "interrupted", &message, record.At)...)
		for _, requestID := range append(c.pendingIDs(false), c.pendingIDs(true)...) {
			items = append(items, c.resolveApproval(requestID, "cancelled", record.At))
		}
		if c.claude != nil || c.agent == "codex" {
			if c.claude != nil {
				clear(c.claude.background)
			}
			for _, id := range c.order {
				item := c.items[id]
				if item["kind"] == "tool" && item["status"] == "running" {
					updated := maps.Clone(item)
					updated["status"], updated["stoppable"] = "interrupted", false
					items = append(items, c.put(id, record.At, updated))
				}
			}
			if c.agent == "codex" {
				clear(c.codexBackground.processes)
				clear(c.codexBackground.stops)
				clear(c.codexBackground.listed)
				clear(c.codexBackground.running)
				items = append(items, c.codexBackgroundActivity(record.At)...)
			}
		}
		return items
	}
	if record.Dir == "note" && record.ID != "" && record.Text != nil {
		return []chatItem{c.applyChatNotice(record)}
	}
	if record.Dir == "answer" {
		dshPlan := c.pending[record.RequestID].DSHPlan
		if dshPlan && record.Text != nil {
			if c.dshPlanReplies == nil {
				c.dshPlanReplies = make(map[string]string)
			}
			c.dshPlanReplies[record.RequestID] = *record.Text
		}
		if item := c.resolveApproval(record.RequestID, record.Resolution, record.At); item != nil {
			if record.Chosen != "" && item["choices"] != nil {
				item["chosen"] = record.Chosen
			}
			if record.Answers != nil && item["kind"] == "question" {
				item["answers"] = record.Answers
			}
			if dshPlan && record.Resolution == "allowed" && record.Value == "acceptEdits" {
				item["mode"] = record.Value
				c.permission = record.Value
				c.optionChanges["permissionMode"] = record.Value
				return append([]chatItem{item}, c.refreshOptions(record.At)...)
			}
			return []chatItem{item}
		}
		return nil
	}
	if record.Dir == "ask" && record.Ask != nil && record.Ask.Kind == "browser-host" && record.RequestID != "" {
		c.pending[record.RequestID] = chatApproval{Browser: true}
		return []chatItem{c.put("a:"+record.RequestID, record.At, browserApprovalItem(record.RequestID, *record.Ask))}
	}
	if record.Dir == "ask" && record.Ask != nil && record.Ask.Kind == "plugin-tool-write" && record.RequestID != "" {
		c.pending[record.RequestID] = chatApproval{ExternalWrite: true}
		return []chatItem{c.put("a:"+record.RequestID, record.At, chatItem{
			"kind": "approval", "requestId": record.RequestID, "tool": record.Ask.Host,
			"title": record.Ask.Title, "detail": record.Ask.Detail, "toolItemId": nil,
			"resolution": nil, "decisions": []string{"allow", "deny"},
		})}
	}
	if record.Dir == "ask" && record.Ask != nil && record.Ask.Kind == "pull-request" && record.RequestID != "" {
		c.pending[record.RequestID] = chatApproval{ExternalWrite: true}
		return []chatItem{c.put("a:"+record.RequestID, record.At, pullRequestApprovalItem(record.RequestID, *record.Ask))}
	}
	if record.Dir == "ask" && record.Ask != nil && record.Ask.Kind == "terminal-run" && record.RequestID != "" {
		c.pending[record.RequestID] = chatApproval{Terminal: true}
		return []chatItem{c.put("a:"+record.RequestID, record.At, chatItem{"kind": "approval", "requestId": record.RequestID,
			"tool": agentTerminalTool, "title": record.Ask.Command, "detail": record.Ask.Cwd, "toolItemId": nil,
			"resolution": nil, "decisions": []string{"allow", "allowForSession", "deny"}})}
	}
	if record.Dir == "ask" && record.Ask != nil && record.Ask.Kind == "dsh-question" && record.RequestID != "" {
		c.pending[record.RequestID] = chatApproval{DSHQuestion: true}
		return []chatItem{c.put("q:"+record.RequestID, record.At, chatItem{
			"kind": "question", "requestId": record.RequestID, "questions": record.Ask.Questions, "answers": nil, "resolution": nil,
		})}
	}
	if record.Dir == "ask" && record.Ask != nil && record.Ask.Kind == "dsh-plan" && record.RequestID != "" {
		c.pending[record.RequestID] = chatApproval{Plan: true, DSHPlan: true}
		item := chatItem{
			"kind": "approval", "requestId": record.RequestID, "tool": "plan", "title": record.Ask.Title,
			"detail": record.Ask.Detail, "resolution": nil, "decisions": []string{"deny"},
		}
		if len(record.Ask.RunModes) != 0 {
			item["runModes"], item["decisions"] = record.Ask.RunModes, []string{"allow", "deny"}
		}
		return []chatItem{c.put("a:"+record.RequestID, record.At, item)}
	}
	if record.Dir == "ask" && record.Ask != nil && record.RequestID != "" &&
		(record.Ask.Kind == "dsh-file" || record.Ask.Kind == "dsh-mcp" || record.Ask.Kind == "dsh-command") {
		c.pending[record.RequestID] = chatApproval{DSHOnce: true}
		if c.dshGrants == nil {
			c.dshGrants = make(map[string]dshGrant)
		}
		c.dshGrants[record.RequestID] = dshGrant{digest: record.Ask.Digest, turn: c.turnRef}
		tool := "fileChange"
		switch record.Ask.Kind {
		case "dsh-mcp":
			tool = "mcpToolCall"
		case "dsh-command":
			tool = "commandExecution"
		}
		return []chatItem{c.put("a:"+record.RequestID, record.At, chatItem{
			"kind": "approval", "requestId": record.RequestID, "tool": tool,
			"title": record.Ask.Title, "detail": record.Ask.Detail, "resolution": nil, "decisions": []string{"allow", "deny"},
		})}
	}
	if record.Dir == "dsh-file-use" || record.Dir == "dsh-mcp-use" || record.Dir == "dsh-command-use" {
		delete(c.dshGrants, record.RequestID)
		return nil
	}
	if record.Dir == "item" {
		id, _ := record.Item["id"].(string)
		if id != "" {
			if id == "state" {
				c.permission, _ = record.Item["permissionMode"].(string)
				if record.Effort != "" {
					c.effort = record.Effort
				}
				if c.items[id] != nil {
					return []chatItem{c.put(id, record.At, record.Item)}
				}
			}
			if c.items[id] == nil {
				c.order = append(c.order, id)
			}
			c.items[id] = record.Item
			return []chatItem{record.Item}
		}
		return nil
	}
	if record.Dir == "option" {
		switch record.Option {
		case "pi-managed-tools":
			if c.pi == nil {
				return nil
			}
			c.pi.managedTools, c.permission = true, record.Value
			return c.refreshOptions(record.At)
		case "dsh-mode":
			if c.agent != "dsh" {
				return nil
			}
			c.dshModeControl, c.permission = true, record.Value
			return c.refreshOptions(record.At)
		case "permissionMode":
			c.permission = record.Value
			if c.zcode != nil {
				c.zcode.readOnly = record.Value == "readOnly"
				c.zcode.pendingPermission = ""
				if c.projectedZCodePermission() != record.Value {
					c.zcode.pendingPermission = record.Value
				}
			}
		case "model":
			c.model = record.Value
		case "effort":
			c.effort = record.Value
		default:
			return nil
		}
		c.optionChanges[record.Option] = record.Value
		return c.refreshOptions(record.At)
	}
	if c.claude != nil {
		return c.applyClaude(record)
	}
	if c.acp != nil {
		return c.applyACP(record)
	}
	if c.zcode != nil {
		return c.applyZCode(record)
	}
	if c.pi != nil {
		return c.applyPi(record)
	}
	var frame jsonrpc.Frame
	if json.Unmarshal(record.Frame, &frame) != nil {
		return nil
	}
	id := jsonrpc.ID(frame.ID)
	if record.Dir == "out" {
		if frame.Method == "" && id != "" {
			delete(c.automatic, id)
			var answer struct {
				Decision json.RawMessage
				Action   string
				Meta     struct{ Persist string } `json:"_meta"`
			}
			if json.Unmarshal(frame.Result, &answer) == nil {
				resolution := "denied"
				switch jsonrpc.ID(answer.Decision) {
				case "accept":
					resolution = "allowed"
				case "acceptForSession":
					resolution = "allowedForSession"
				}
				if answer.Action == "accept" {
					resolution = "allowed"
					if answer.Meta.Persist == "session" {
						resolution = "allowedForSession"
					}
				}
				if item := c.resolveApproval(id, resolution, record.At); item != nil {
					return []chatItem{item}
				}
			}
		} else if id != "" {
			c.requests[id] = frame.Method
			c.recordCodexBackgroundRequest(frame, id)
		}
		if frame.Method == "turn/start" {
			return c.startTurn(frame, record)
		}
		if frame.Method == "turn/steer" {
			c.steers++
			ref := record.Ref
			if ref == "" {
				ref = "steer-" + strconv.Itoa(c.steers)
			}
			var params codex.TurnParams
			_ = json.Unmarshal(frame.Params, &params)
			c.dropQueued(ref)
			c.steering[id] = chatQueued{Ref: ref, Text: params.Text(), Images: record.Images, References: record.References}
		}
		if c.threadID == "" && (frame.Method == "thread/start" || frame.Method == "thread/resume" || frame.Method == "thread/fork") {
			var params struct{ ApprovalPolicy, Sandbox string }
			if json.Unmarshal(frame.Params, &params) == nil {
				for name, mode := range codexModes {
					if name != "plan" && mode.approval == params.ApprovalPolicy && mode.sandbox == params.Sandbox {
						c.permission = name
						break
					}
				}
			}
		}
		return nil
	}
	if record.Dir != "in" {
		return nil
	}
	if frame.Method == "" {
		method := c.requests[id]
		delete(c.requests, id)
		switch method {
		case "thread/start", "thread/resume", "thread/fork":
			var result struct {
				ReasoningEffort   string
				Model             string
				Thread            struct{ ID string }
				CollaborationMode *struct{ Mode string }
			}
			if json.Unmarshal(frame.Result, &result) == nil && result.Thread.ID != "" {
				c.threadID, c.model, c.effort = result.Thread.ID, result.Model, result.ReasoningEffort
				c.planning = result.CollaborationMode != nil && result.CollaborationMode.Mode == "plan"
				if len(c.offeredModes) == 1 {
					c.permission = c.offeredModes[0]
				}
				return c.refreshOptions(record.At)
			}
		case "model/list":
			if frame.Error == nil && len(frame.Result) != 0 {
				c.modelList = frame.Result
				return c.refreshOptions(record.At)
			}
		case "config/read":
			if frame.Error == nil {
				c.configModel = codex.ConfiguredModel(frame.Result)
				if len(c.modelList) != 0 {
					return c.refreshOptions(record.At)
				}
			}
		case "turn/start":
			if frame.Error != nil {
				var event codex.Event
				event.Turn.Error = frame.Error
				return c.finishTurn(event, "failed", &frame.Error.Message, record.At)
			}
			if event, err := codex.DecodeEvent(frame.Result); err == nil && c.turnRef != "" && c.turnID == "" {
				c.turnID = event.Turn.ID
			}
		case "turn/steer":
			return c.finishSteering(id, frame.Error, record.At)
		case codexListTerminals, codexStopTerminal:
			return c.codexBackgroundResponse(method, id, frame, record.At)
		}
		return nil
	}
	event, err := codex.DecodeEvent(frame.Params)
	if err != nil {
		return nil
	}
	if c.threadID != "" && event.ThreadID != "" && event.ThreadID != c.threadID {
		return nil
	}
	if frame.Method == "thread/tokenUsage/updated" {
		c.recordCodexTurnUsage(frame.Params)
		return nil
	}
	item := c.applyEvent(frame, event, record.At)
	if item != nil {
		if frame.Method == "item/completed" && item["background"] == true {
			return append([]chatItem{item}, c.codexBackgroundActivity(record.At)...)
		}
		return []chatItem{item}
	}
	if frame.Method == "turn/completed" {
		status := event.Turn.Status
		if status != "failed" && status != "interrupted" {
			status = "completed"
		}
		var failure *string
		if event.Turn.Error != nil {
			failure = optionalText(event.Turn.Error.Message)
		}
		return c.finishTurn(event, status, failure, record.At)
	}
	return nil
}

func (c *chatDriver) startTurn(frame jsonrpc.Frame, record chatRecord) []chatItem {
	var params codex.TurnParams
	_ = json.Unmarshal(frame.Params, &params)
	c.turns++
	ref := record.Ref
	if ref == "" {
		ref = "turn-" + strconv.Itoa(c.turns)
	}
	c.turnRef, c.turnID, c.assistant = ref, "", ""
	c.lastTurn = ""
	c.dropQueued(ref)
	items := []chatItem{}
	mode := c.permission
	if params.CollaborationMode != nil && params.CollaborationMode.Mode == "plan" {
		mode = "plan"
	} else {
		switch params.SandboxPolicy.Type {
		case "workspaceWrite":
			mode = "acceptEdits"
			if params.ApprovalPolicy == "untrusted" {
				mode = "ask"
			}
		case "readOnly":
			if params.CollaborationMode != nil || mode != "plan" {
				mode = "readOnly"
			}
		case "dangerFullAccess":
			mode = "bypass"
		}
	}
	c.planning = mode == "plan"
	if mode != "" {
		items = append(items, c.applyTurnMode(mode, record.At)...)
	}
	return append(items, c.recordUserMessage(chatQueued{Ref: ref, Text: params.Text(), Images: record.Images}, record.At, record.References))
}

func (c *chatDriver) pendingIDs(plans bool) []string {
	ids := []string{}
	for id, pending := range c.pending {
		if pending.Plan == plans {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func (c *chatDriver) applyTurnMode(mode string, at int64) []chatItem {
	var items []chatItem
	if mode != c.permission {
		if state := c.items["state"]; state != nil {
			updated := maps.Clone(state)
			updated["permissionMode"] = mode
			items = append(items, c.put("state", at, updated))
		}
		c.permission = mode
		if _, chosen := c.optionChanges["permissionMode"]; chosen {
			c.optionChanges["permissionMode"] = mode
		}
	}
	resolution := "allowedForSession"
	switch mode {
	case "plan":
		resolution = "denied"
	case "ask":
		resolution = "allowed"
	}
	for _, requestID := range c.pendingIDs(true) {
		item := c.resolveApproval(requestID, resolution, at)
		item["mode"] = mode
		items = append(items, item)
	}
	return items
}

func (c *chatDriver) applyEvent(frame jsonrpc.Frame, event codex.Event, at int64) chatItem {
	if c.agent == "codex" && c.turnRef != "" &&
		event.TurnID != "" && event.TurnID == c.turnID {
		switch frame.Method {
		case "error":
			c.codexReconnecting = event.RetryingResponseStream()
		case "item/started", "item/completed", "item/agentMessage/delta",
			"item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
			c.codexReconnecting = false
		}
	}
	switch frame.Method {
	case "thread/started":
		if c.threadID == "" {
			c.threadID = event.Thread.ID
		}
	case "error":
		if c.agent == "codex" && c.turnRef != "" && event.Error != nil && isCodexUsageLimit(event.Error.Info) && !event.WillRetry {
			c.codexLimit = &event.Error.Message
		}
	case "turn/started":
		if c.turnRef != "" && c.turnID == "" {
			c.turnID = event.Turn.ID
		}
	case "item/agentMessage/delta":
		if event.ItemID == "" {
			return nil
		}
		id := "m:" + event.ItemID
		previous, _ := c.items[id]["text"].(string)
		return c.put(id, at, chatItem{"kind": "assistant", "text": previous + event.Delta, "streaming": true})
	case "item/completed", "item/started":
		return c.providerItem(frame.Method == "item/completed", event, at)
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		if len(frame.ID) != 0 {
			return c.approval(frame, event, at)
		}
	case "mcpServer/elicitation/request":
		if len(frame.ID) != 0 {
			if event.IsToolApproval() {
				return c.codexMCPApproval(frame.ID, event.MCPConfirmation, at)
			}
			c.automatic[jsonrpc.ID(frame.ID)] = jsonrpc.Frame{ID: frame.ID, Error: &jsonrpc.Error{Code: -32601, Message: "unsupported MCP elicitation form"}}
		}
	case "serverRequest/resolved":
		id := jsonrpc.ID(event.RequestID)
		delete(c.automatic, id)
		return c.resolveApproval(id, "cancelled", at)
	default:
		if len(frame.ID) != 0 {
			c.automatic[jsonrpc.ID(frame.ID)] = jsonrpc.Frame{ID: frame.ID, Error: &jsonrpc.Error{Code: -32601, Message: "helico does not handle this request"}}
		}
	}
	return nil
}

func (c *chatDriver) providerItem(complete bool, event codex.Event, at int64) chatItem {
	item := event.Item
	if item.ID == "" {
		return nil
	}
	switch item.Type {
	case "plan":
		if complete && strings.TrimSpace(item.Text) != "" {
			requestID := "plan:" + item.ID
			c.pending[requestID] = chatApproval{Plan: true}
			return c.put("a:"+requestID, at, chatItem{
				"kind": "approval", "requestId": requestID, "tool": "plan", "title": "计划",
				"detail": item.Text, "toolItemId": nil, "decisions": []string{"allow", "allowForSession", "deny"}, "resolution": nil,
			})
		}
	case "agentMessage":
		if complete {
			if c.turnRef != "" && strings.TrimSpace(item.Text) != "" {
				c.assistant = item.Text
			}
			return c.put("m:"+item.ID, at, chatItem{"kind": "assistant", "text": item.Text, "streaming": false})
		}
	case "mcpToolCall":
		fields := codexMCPTool(item.Server, item.Tool, item.Arguments, item.Result.Content, codex.ToolStatus(complete, item.Status, nil))
		if item.Error != nil {
			fields["status"], fields["output"] = "failed", protocol.ClipText(item.Error.Message, 20_000)
		}
		if item.Server == "helico" && item.Tool == "browser_screenshot" {
			var result struct{ Image chatImage }
			if json.Unmarshal(item.Result.StructuredContent, &result) == nil && attachments.ID.MatchString(result.Image.ID) && result.Image.Width > 0 && result.Image.Height > 0 {
				fields["images"] = []chatImage{result.Image}
			}
		}
		return c.put("t:"+item.ID, at, fields)
	case "commandExecution":
		id := "t:" + item.ID
		if item.ProcessID != "" {
			c.codexBackground.processes[id] = item.ProcessID
		}
		command := codex.DisplayCommand(item.Command)
		status := codex.ToolStatus(complete, item.Status, item.ExitCode)
		stopped := complete && status != "running" && c.finishCodexCommand(id)
		fields := chatItem{
			"kind": "tool", "name": item.Type, "title": command, "input": command,
			"status": status, "output": item.AggregatedOutput, "diffs": []any{},
		}
		if c.items[id]["background"] == true {
			fields["background"] = true
			fields["stoppable"] = status == "running" && c.codexBackground.processes[id] != ""
		}
		if stopped {
			fields["status"], fields["stopReason"] = "interrupted", "user"
		} else if complete && (item.Status == "completed" || item.Status == "failed") {
			fields["execution"] = map[string]any{"status": item.Status, "exitCode": item.ExitCode}
		}
		return c.put(id, at, fields)
	case "fileChange":
		diffs := make([]chatDiff, 0, len(item.Changes))
		paths := make([]string, 0, len(item.Changes))
		for _, change := range item.Changes {
			diffs, paths = append(diffs, codexDiff(change)), append(paths, change.Path)
		}
		return c.put("t:"+item.ID, at, chatItem{
			"kind": "tool", "name": item.Type, "title": strings.Join(paths, ", "),
			"input": nil, "status": codex.ToolStatus(complete, item.Status, nil), "output": nil, "diffs": diffs,
		})
	}
	return nil
}

func codexDiff(change codex.FileChange) chatDiff {
	kind, patch := change.Patch()
	return chatDiff{Path: change.Path, Change: kind, Patch: patch}
}

func (c *chatDriver) approval(frame jsonrpc.Frame, event codex.Event, at int64) chatItem {
	id := jsonrpc.ID(frame.ID)
	decisions := map[string]json.RawMessage{"deny": encodeJSON("decline")}
	if len(event.AvailableDecisions) == 0 {
		decisions["allow"], decisions["allowForSession"] = encodeJSON("accept"), encodeJSON("acceptForSession")
	}
	for _, raw := range event.AvailableDecisions {
		switch jsonrpc.ID(raw) {
		case "accept":
			decisions["allow"] = raw
		case "acceptForSession":
			decisions["allowForSession"] = raw
		case "decline", "cancel":
			decisions["deny"] = raw
		}
	}
	offered := []string{}
	for _, choice := range []string{"allow", "allowForSession", "deny"} {
		if decisions[choice] != nil {
			offered = append(offered, choice)
		}
	}
	tool := "commandExecution"
	if frame.Method == "item/fileChange/requestApproval" {
		tool = "fileChange"
	}
	title := codex.DisplayCommand(event.Command)
	if title == "" {
		title = tool
	}
	var toolID *string
	var fenced string
	if event.ItemID != "" {
		toolID = optionalText("t:" + event.ItemID)
		if tool == "fileChange" {
			if item := c.items[*toolID]; item != nil {
				if name, _ := item["title"].(string); name != "" {
					title = name
				}
				if diffs, _ := item["diffs"].([]chatDiff); len(diffs) != 0 {
					fenced = c.firstReferenceEdit(diffs)
				}
			}
		}
	}
	var resolution *string
	detail := event.Reason
	if c.locked || fenced != "" {
		resolution = optionalText("denied")
		if c.locked {
			detail = optionalText("已拒绝聊天平台会话的权限请求")
		} else {
			detail = optionalText("参考项目只读，helico 已拒绝修改 " + fenced)
		}
		c.automatic[id] = jsonrpc.Frame{ID: frame.ID, Result: encodeJSON(map[string]string{"decision": "decline"})}
	} else {
		for key, decision := range decisions {
			decisions[key] = encodeJSON(map[string]json.RawMessage{"decision": decision})
		}
		c.pending[id] = chatApproval{ID: frame.ID, Decisions: decisions}
	}
	return c.put("a:"+id, at, chatItem{
		"kind": "approval", "requestId": id, "tool": tool, "title": title, "detail": detail,
		"toolItemId": toolID, "decisions": offered, "reason": event.Reason, "resolution": resolution,
	})
}

func (c *chatDriver) codexMCPApproval(rawID json.RawMessage, request codex.MCPConfirmation, at int64) chatItem {
	id := jsonrpc.ID(rawID)
	name := request.ServerName + "." + request.Meta.Tool
	offered := []string{"allow", "deny"}
	if slices.Contains(request.Meta.Persist, "session") {
		offered = []string{"allow", "allowForSession", "deny"}
	}
	var resolution *string
	if c.locked {
		resolution = optionalText("denied")
		c.automatic[id] = jsonrpc.Frame{ID: rawID, Result: encodeJSON(codex.MCPApprovalResponse("deny"))}
	} else {
		replies := make(map[string]json.RawMessage, len(offered))
		for _, decision := range offered {
			replies[decision] = encodeJSON(codex.MCPApprovalResponse(decision))
		}
		c.pending[id] = chatApproval{ID: rawID, Decisions: replies}
	}
	detail := request.Message
	if len(request.Meta.Params) != 0 && string(request.Meta.Params) != "null" {
		detail += "\n" + string(request.Meta.Params)
	}
	return c.put("a:"+id, at, chatItem{
		"kind": "approval", "requestId": id, "tool": name, "title": name, "detail": protocol.ClipText(detail, 4000),
		"toolItemId": nil, "decisions": offered, "resolution": resolution,
	})
}

func (c *chatDriver) firstReferenceEdit(diffs []chatDiff) string {
	if len(c.references) == 0 {
		return ""
	}
	roots := slices.Clone(c.references)
	for _, root := range c.references {
		if canonical, err := dshExistingPath(root); err == nil && canonical != root {
			roots = append(roots, canonical)
		}
	}
	for _, diff := range diffs {
		if diff.Path == "" {
			continue
		}
		path := diff.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(c.cwd, path)
		}
		if root, _ := fileLocation(path, roots); root != nil {
			return diff.Path
		}
		if canonical, err := dshRealPath(path); err == nil && canonical != path {
			if root, _ := fileLocation(canonical, roots); root != nil {
				return diff.Path
			}
		}
	}
	return ""
}

func (c *chatDriver) resolveApproval(id, resolution string, at int64) chatItem {
	approval, ok := c.pending[id]
	if !ok {
		return nil
	}
	delete(c.pending, id)
	itemID := "a:" + id
	if approval.DSHQuestion || approval.ACPQuestion || approval.ZCodeQuestion || approval.CursorMethod == cursorQuestionMethod || approval.Claude != nil && approval.Claude.Tool == "AskUserQuestion" {
		itemID = "q:" + id
	}
	item := make(chatItem)
	for key, value := range c.items[itemID] {
		item[key] = value
	}
	item["resolution"] = resolution
	return c.put(itemID, at, item)
}
