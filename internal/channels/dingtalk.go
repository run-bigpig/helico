package channels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"helico/internal/protocol"
)

const dingTopic = "/v1.0/im/bot/messages/get"

type dingReply struct {
	Endpoint, Ticket, Code, Message string
	AccessToken, ProcessQueryKey    string
	DownloadURL                     string `json:"downloadUrl"`
	ExpireIn                        int
	ErrCode                         *int
}

type dingMessage struct {
	MsgID, ConversationID, ConversationType    string
	SenderStaffID, SenderCorpID, ChatbotCorpID string
	SessionWebhook, RobotCode, MsgType         string
	IsInAtList                                 *bool
	SessionWebhookExpiredTime                  int64
	Text                                       struct{ Content string }
	Content                                    struct {
		DownloadCode string
		RichText     []struct{ Text, Type, DownloadCode string }
	}
}

type dingOrigin struct {
	group                bool
	user, robot, webhook string
	expires              int64
}

type dingPicture struct {
	code, robot string
}

// Bounded lookup tables allow asynchronous deliveries while the socket receives
// more events. Updating an existing key moves it to the back of the eviction list.
type dingRecent[T any] struct {
	keys []string
	data map[string]T
}

func (r *dingRecent[T]) put(key string, item T) {
	if r.data == nil {
		r.data = make(map[string]T)
	}
	if i := slices.Index(r.keys, key); i >= 0 {
		r.keys = slices.Delete(r.keys, i, i+1)
	}
	r.keys = append(r.keys, key)
	r.data[key] = item
	if len(r.keys) > 500 {
		delete(r.data, r.keys[0])
		r.keys = slices.Delete(r.keys, 0, 1)
	}
}

type dingConnector struct {
	*socketConnector
	options          platformOptions
	appID, appSecret string
	// Read and changed only by the socket worker.
	tenant    string
	mu        sync.Mutex
	origins   dingRecent[dingOrigin]
	pictures  dingRecent[dingPicture]
	mentioned dingRecent[bool]
	tokenMu   sync.Mutex
	token     string
	until     time.Time
}

func newDingtalk(ctx context.Context, channel Channel, emit Emit, options platformOptions) Connector {
	if options.api == "" {
		options.api = "https://api.dingtalk.com"
	}
	if len(options.fileHosts) == 0 {
		options.fileHosts = []string{"oapi.dingtalk.com", "api.dingtalk.com"}
	}
	link := &dingConnector{socketConnector: newConnector(ctx, channel, emit), options: options,
		appID: channel.Credentials["appId"], appSecret: channel.Credentials["appSecret"]}
	link.socketConnector.deliver = link.postReply
	link.socketConnector.picture = link.getPicture
	link.run(options.retry, link.connect)
	return link
}

func (d *dingConnector) post(ctx context.Context, address string, body any, token string) (dingReply, int, *int64) {
	var reply dingReply
	headers := map[string]string{"Accept": "application/json"}
	if token != "" {
		headers["x-acs-dingtalk-access-token"] = token
	}
	status, response, err := callJSON(ctx, http.MethodPost, address, body, headers, &reply)
	if err != nil {
		reply = dingReply{}
	}
	if status == 429 {
		return reply, status, retryAfter(response, "Retry-After")
	}
	return reply, status, nil
}

func (d *dingConnector) accessToken(ctx context.Context) (string, error) {
	d.tokenMu.Lock()
	defer d.tokenMu.Unlock()
	if d.token != "" && time.Now().Before(d.until) {
		return d.token, nil
	}
	reply, _, _ := d.post(ctx, d.options.api+"/v1.0/oauth2/accessToken",
		map[string]string{"appKey": d.appID, "appSecret": d.appSecret}, "")
	if reply.AccessToken == "" {
		return "", errors.New("token: " + first(reply.Message, reply.Code, "no reply"))
	}
	expiry := reply.ExpireIn
	if expiry <= 0 {
		expiry = 7200
	}
	d.token = reply.AccessToken
	d.until = time.Now().Add(time.Duration(max(expiry-300, 1)) * time.Second)
	return d.token, nil
}

func (d *dingConnector) connect(connected func()) string {
	body := map[string]any{"clientId": d.appID, "clientSecret": d.appSecret, "ua": "helico",
		"subscriptions": []map[string]string{{"type": "CALLBACK", "topic": dingTopic}}}
	opened, status, _ := d.post(d.ctx, d.options.api+"/v1.0/gateway/connections/open", body, "")
	if status >= 400 && status < 500 && status != 429 {
		return "Client ID / Client Secret: " + first(opened.Message, opened.Code, fmt.Sprintf("http %d", status))
	}
	address, err := url.Parse(opened.Endpoint)
	if err != nil || opened.Ticket == "" {
		return ""
	}
	query := address.Query()
	query.Set("ticket", opened.Ticket)
	address.RawQuery = query.Encode()
	ws, err := dialPlatform(d.ctx, address.String())
	if err != nil {
		return ""
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithCancel(d.ctx)
	defer cancel()
	connected()
	d.state("connected", "", d.tenant, "", "")
	go pingSocket(ctx, ws)
	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			return ""
		}
		var frame struct {
			Type, Data string
			Headers    map[string]string
		}
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		topic, messageID := frame.Headers["topic"], frame.Headers["messageId"]
		if frame.Type == "SYSTEM" {
			switch topic {
			case "ping":
				_ = sendJSON(ctx, ws, map[string]any{"code": 200, "headers": frame.Headers, "message": "OK", "data": frame.Data})
			case "disconnect":
				return ""
			}
			continue
		}
		if messageID == "" {
			continue
		}
		var event *Incoming
		if frame.Type == "CALLBACK" && topic == dingTopic {
			var message dingMessage
			if json.Unmarshal([]byte(frame.Data), &message) == nil {
				event = d.event(message)
			}
		}
		d.receive(event, func() {
			data := `{"response":null}`
			if frame.Type == "EVENT" {
				data = `{"status":"SUCCESS"}`
			}
			_ = sendJSON(ctx, ws, map[string]any{"code": 200, "headers": map[string]string{
				"contentType": "application/json", "messageId": messageID}, "message": "OK", "data": data})
		})
	}
}

func dingContent(message dingMessage) (string, []string, int) {
	switch message.MsgType {
	case "text":
		return strings.TrimSpace(slackSpaces.ReplaceAllString(message.Text.Content, " ")), nil, 0
	case "picture":
		if message.Content.DownloadCode != "" {
			return "", []string{message.Content.DownloadCode}, 0
		}
	case "richText":
		if message.Content.RichText == nil {
			break
		}
		var text strings.Builder
		var images []string
		for _, part := range message.Content.RichText {
			text.WriteString(part.Text)
			if part.Type == "picture" && part.DownloadCode != "" {
				images = append(images, part.DownloadCode)
			}
		}
		return strings.TrimSpace(blankLines.ReplaceAllString(text.String(), "\n\n")), images, 0
	}
	return "", nil, 1
}

func (d *dingConnector) event(message dingMessage) *Incoming {
	direct := message.ConversationType == "1"
	mention := message.ConversationType == "2" && (message.IsInAtList == nil || *message.IsInAtList)
	if !direct && !mention || !validRef(message.SenderStaffID) || !validRef(message.MsgID) || !validRef(message.ConversationID) {
		return nil
	}
	if message.ChatbotCorpID != "" && message.ChatbotCorpID != d.tenant {
		d.tenant = message.ChatbotCorpID
		d.state("connected", "", d.tenant, "", "")
	}
	text, refs, other := dingContent(message)
	kind, tenant := "mention", first(message.SenderCorpID, "external")
	if direct {
		kind, tenant = "direct", first(message.SenderCorpID, message.ChatbotCorpID, "external")
	}
	event := &Incoming{EventKey: message.MsgID, Kind: kind, Tenant: tenant, Place: message.ConversationID,
		MessageID: message.MsgID, User: message.SenderStaffID, Text: protocol.ClipText(text, 40_000),
		Images: []ImageRef{}, OtherFiles: other}
	d.mu.Lock()
	defer d.mu.Unlock()
	origin := dingOrigin{!direct, event.User, message.RobotCode, message.SessionWebhook, message.SessionWebhookExpiredTime}
	d.origins.put(event.MessageID, origin)
	d.origins.put(event.Place, origin)
	for _, code := range refs {
		if len(event.Images) == 32 {
			event.OtherFiles++
			continue
		}
		hash := sha256.Sum256([]byte(code))
		ref := "pic-" + hex.EncodeToString(hash[:12])
		d.pictures.put(ref, dingPicture{code, message.RobotCode})
		event.Images = append(event.Images, ImageRef{ref, ref, "image/png", 0})
	}
	return event
}

func (d *dingConnector) getPicture(ctx context.Context, ref string) ([]byte, error) {
	d.mu.Lock()
	known := d.pictures.data[ref]
	d.mu.Unlock()
	if known.code == "" {
		return nil, errors.New("file no longer known")
	}
	token, err := d.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	reply, _, _ := d.post(ctx, d.options.api+"/v1.0/robot/messageFiles/download",
		map[string]string{"downloadCode": known.code, "robotCode": first(known.robot, d.appID)}, token)
	address, err := url.Parse(reply.DownloadURL)
	if err != nil || address.Host == "" || address.User != nil ||
		(address.Scheme != "https" && !(strings.HasPrefix(d.options.api, "http://") && address.Scheme == "http")) {
		return nil, errors.New("invalid platform download URL")
	}
	return download(ctx, reply.DownloadURL, nil, false)
}

var dingTitle = strings.NewReplacer("#", "", ">", "", "*", "", "_", "", "`", "", "[", "", "]", "")

func (d *dingConnector) postReply(ctx context.Context, job Delivery) DeliverResult {
	if job.Op != "post" {
		return DeliverResult{Error: stringValue("a robot cannot react")}
	}
	text := value(job.Text)
	title := "回答"
	for line := range strings.SplitSeq(text, "\n") {
		if firstLine := strings.TrimSpace(dingTitle.Replace(line)); firstLine != "" {
			title = protocol.ClipText(firstLine, 40)
			break
		}
	}
	thread := value(job.Thread)
	d.mu.Lock()
	origin, found := d.origins.data[thread]
	if !found {
		origin, found = d.origins.data[job.Place]
	}
	mention := origin.group && thread != "" && !d.mentioned.data[thread]
	d.mu.Unlock()
	if result := d.postWebhook(ctx, origin, thread, title, text, mention); result != nil {
		return *result
	}
	group := thread != ""
	if found {
		group = origin.group
	}
	if !group && !found {
		return DeliverResult{Error: stringValue("asker no longer known")}
	}
	token, err := d.accessToken(ctx)
	if err != nil {
		return DeliverResult{Error: stringValue(err.Error())}
	}
	content, _ := json.Marshal(map[string]string{"title": title, "text": text})
	body := map[string]any{"robotCode": first(origin.robot, d.appID), "msgKey": "sampleMarkdown", "msgParam": string(content)}
	path := "/v1.0/robot/oToMessages/batchSend"
	if group {
		path = "/v1.0/robot/groupMessages/send"
		body["openConversationId"] = job.Place
	} else {
		body["userIds"] = []string{origin.user}
	}
	reply, status, retry := d.post(ctx, d.options.api+path, body, token)
	if retry != nil {
		return DeliverResult{RetryAfterMS: retry, Error: stringValue("ratelimited")}
	}
	if status == 200 && reply.ProcessQueryKey != "" {
		return DeliverResult{OK: true, PlatformID: stringValue(reply.ProcessQueryKey)}
	}
	return DeliverResult{Error: stringValue(first(reply.Message, reply.Code, fmt.Sprintf("http %d", status)))}
}

func (d *dingConnector) postWebhook(ctx context.Context, origin dingOrigin, thread, title, text string, mention bool) *DeliverResult {
	address, err := url.Parse(origin.webhook)
	if err != nil || origin.expires < time.Now().Add(10*time.Second).UnixMilli() ||
		address.User != nil || !slices.Contains(d.options.fileHosts, address.Host) ||
		(address.Scheme != "https" && !(strings.HasPrefix(d.options.api, "http://") && address.Scheme == "http")) {
		return nil
	}
	body := map[string]any{"msgtype": "markdown"}
	if mention {
		text += "\n\n@" + origin.user
		body["at"] = map[string]any{"atUserIds": []string{origin.user}, "isAtAll": false}
	}
	body["markdown"] = map[string]string{"title": title, "text": text}
	reply, status, retry := d.post(ctx, origin.webhook, body, "")
	if retry == nil && reply.ErrCode != nil && *reply.ErrCode == 130101 {
		delay := int64(3000)
		retry = &delay
	}
	if retry != nil {
		return &DeliverResult{RetryAfterMS: retry, Error: stringValue("ratelimited")}
	}
	if status != 200 || reply.ErrCode == nil || *reply.ErrCode != 0 {
		return nil
	}
	if mention {
		d.mu.Lock()
		d.mentioned.put(thread, true)
		d.mu.Unlock()
	}
	return &DeliverResult{OK: true}
}
