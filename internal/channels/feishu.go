package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"helico/internal/protocol"
)

type feishuReply struct {
	Code    *int   `json:"code"`
	Message string `json:"msg"`
	Token   string `json:"tenant_access_token"`
	Expire  int    `json:"expire"`
	Bot     struct {
		Name   string `json:"app_name"`
		OpenID string `json:"open_id"`
	} `json:"bot"`
	Data struct {
		URL       string                     `json:"URL"`
		Client    struct{ PingInterval int } `json:"ClientConfig"`
		MessageID string                     `json:"message_id"`
		Tenant    struct {
			Name string `json:"name"`
			Key  string `json:"tenant_key"`
		} `json:"tenant"`
	} `json:"data"`
}

func (r feishuReply) failure() string {
	if r.Code == nil {
		return "bad reply"
	}
	return first(r.Message, strconv.Itoa(*r.Code))
}

type feishuAPI struct {
	api, appID, appSecret string
	tokenMu               sync.Mutex
	token                 string
	until                 time.Time
}

func (f *feishuAPI) request(ctx context.Context, method, path string, body any, token string) (feishuReply, *int64) {
	var reply feishuReply
	var headers map[string]string
	if token != "" {
		headers = bearer(token)
	}
	status, response, err := callJSON(ctx, method, f.api+path, body, headers, &reply)
	if status == 429 || reply.Code != nil && slices.Contains([]int{230020, 99991400}, *reply.Code) {
		return reply, retryAfter(response, "X-Ogw-Ratelimit-Reset")
	}
	if err != nil || status < 200 || status >= 300 {
		return feishuReply{}, nil
	}
	return reply, nil
}

func (f *feishuAPI) auth(ctx context.Context, stale string) (string, *int64, string) {
	f.tokenMu.Lock()
	defer f.tokenMu.Unlock()
	if f.token != "" && f.token != stale && time.Now().Before(f.until) {
		return f.token, nil, ""
	}
	reply, retry := f.request(ctx, http.MethodPost, "/open-apis/auth/v3/tenant_access_token/internal",
		map[string]string{"app_id": f.appID, "app_secret": f.appSecret}, "")
	if retry != nil || reply.Code == nil {
		return "", retry, ""
	}
	if *reply.Code != 0 || reply.Token == "" {
		return "", nil, "App ID / App Secret: " + reply.failure()
	}
	expiry := reply.Expire
	if expiry <= 0 {
		expiry = 7200
	}
	f.token = reply.Token
	f.until = time.Now().Add(time.Duration(max(expiry-300, 1)) * time.Second)
	return f.token, nil, ""
}

func (f *feishuAPI) call(ctx context.Context, method, path string, body any) (feishuReply, *int64, string) {
	token, retry, fatal := f.auth(ctx, "")
	if token == "" {
		return feishuReply{}, retry, fatal
	}
	reply, retry := f.request(ctx, method, path, body, token)
	if retry == nil && reply.Code != nil && slices.Contains([]int{99991661, 99991663, 99991664, 99991668}, *reply.Code) {
		token, retry, fatal = f.auth(ctx, token)
		if token == "" {
			return feishuReply{}, retry, fatal
		}
		reply, retry = f.request(ctx, method, path, body, token)
	}
	return reply, retry, ""
}

func newFeishu(ctx context.Context, channel Channel, emit Emit, options platformOptions) Connector {
	c := newConnector(ctx, channel, emit)
	if options.api == "" {
		options.api = "https://open.feishu.cn"
		if channel.Platform == "lark" {
			options.api = "https://open.larksuite.com"
		}
	}
	f := feishuAPI{api: options.api, appID: channel.Credentials["appId"], appSecret: channel.Credentials["appSecret"]}
	c.deliver = func(ctx context.Context, job Delivery) DeliverResult {
		path := "/open-apis/im/v1/messages?receive_id_type=chat_id"
		content, _ := json.Marshal(map[string]any{"zh_cn": map[string]any{"content": [][]map[string]string{{{"tag": "md", "text": value(job.Text)}}}}})
		body := map[string]any{"msg_type": "post", "content": string(content), "uuid": job.OutboxID}
		switch {
		case job.Op == "react":
			path = "/open-apis/im/v1/messages/" + url.PathEscape(value(job.Target)) + "/reactions"
			emoji := value(job.Emoji)
			if emoji == "eyes" {
				emoji = "OnIt"
			}
			body = map[string]any{"reaction_type": map[string]string{"emoji_type": emoji}}
		case job.Thread != nil:
			path = "/open-apis/im/v1/messages/" + url.PathEscape(*job.Thread) + "/reply"
			body["reply_in_thread"] = true
		default:
			body["receive_id"] = job.Place
		}
		reply, retry, fatal := f.call(ctx, http.MethodPost, path, body)
		if retry != nil {
			return DeliverResult{RetryAfterMS: retry, Error: stringValue("ratelimited")}
		}
		if reply.Code != nil && *reply.Code == 0 {
			return DeliverResult{OK: true, PlatformID: stringValue(reply.Data.MessageID)}
		}
		return DeliverResult{Error: stringValue(first(fatal, reply.failure()))}
	}
	c.picture = func(ctx context.Context, ref string) ([]byte, error) {
		message := c.file(ref)
		if message == "" {
			return nil, errors.New("file no longer known")
		}
		token, _, fatal := f.auth(ctx, "")
		if token == "" {
			return nil, errors.New(first(fatal, "no token"))
		}
		return download(ctx, f.api+"/open-apis/im/v1/messages/"+url.PathEscape(message)+"/resources/"+url.PathEscape(ref)+"?type=image", bearer(token), false)
	}
	c.run(options.retry, func(connected func()) string {
		bot, retry, fatal := f.call(c.ctx, http.MethodGet, "/open-apis/bot/v3/info", nil)
		if retry != nil {
			return ""
		}
		if fatal != "" {
			return fatal
		}
		if bot.Code != nil && *bot.Code != 0 {
			return "bot: " + bot.failure()
		}
		if bot.Bot.OpenID == "" {
			return ""
		}
		company, retry, fatal := f.call(c.ctx, http.MethodGet, "/open-apis/tenant/v2/tenant/query", nil)
		if retry != nil {
			return ""
		}
		if fatal != "" {
			return fatal
		}
		if company.Code != nil && *company.Code != 0 {
			return "tenant: " + company.failure()
		}
		tenant := company.Data.Tenant
		if tenant.Key == "" {
			return ""
		}
		opened, retry := f.request(c.ctx, http.MethodPost, "/callback/ws/endpoint",
			map[string]string{"AppID": f.appID, "AppSecret": f.appSecret}, "")
		if retry != nil || opened.Code == nil {
			return ""
		}
		if *opened.Code != 0 {
			if *opened.Code == 1 || *opened.Code == 1000040343 {
				return ""
			}
			return "connection: " + opened.failure()
		}
		address, err := url.Parse(opened.Data.URL)
		if err != nil {
			return ""
		}
		service, _ := strconv.ParseInt(address.Query().Get("service_id"), 10, 32)
		ws, err := dialPlatform(c.ctx, opened.Data.URL)
		if err != nil {
			return ""
		}
		defer ws.CloseNow()
		connected()
		c.state("connected", "", tenant.Key, first(tenant.Name, bot.Bot.Name), bot.Bot.OpenID)
		c.listenFeishu(ws, int32(service), opened.Data.Client.PingInterval, bot.Bot.OpenID)
		return ""
	})
	return c
}

type feishuParts struct {
	pieces  [][]byte
	total   int
	expires time.Time
}

func (c *socketConnector) listenFeishu(ws *websocket.Conn, service int32, interval int, bot string) {
	ctx, stop := context.WithCancel(c.ctx)
	defer stop()
	intervals := make(chan int, 1)
	go pingFeishu(ctx, ws, service, interval, intervals)
	pieces := map[string]feishuParts{}
	for {
		_, body, err := ws.Read(ctx)
		if err != nil {
			return
		}
		frame, err := readFeishuFrame(body)
		if err != nil {
			continue
		}
		if frame.method == 0 && frame.header("type") == "pong" {
			var pong struct{ PingInterval int }
			_ = json.Unmarshal(frame.payload, &pong)
			select {
			case intervals <- pong.PingInterval:
			default:
			}
		}
		if frame.method != 1 || frame.header("type") != "event" {
			continue
		}
		content := mergeFeishu(frame, pieces)
		if content == nil {
			continue
		}
		event := c.feishuEvent(content, bot)
		c.receive(event, func() {
			frame.headers = append(frame.headers, feishuHeader{"biz_rt", "0"})
			frame.payload = []byte(`{"code":200}`)
			_ = sendFrame(ctx, ws, websocket.MessageBinary, frame.encode())
		})
	}
}

func pingFeishu(ctx context.Context, ws *websocket.Conn, service int32, interval int, pong <-chan int) {
	if interval <= 0 {
		interval = 120
	}
	ping := feishuFrame{service: service, headers: []feishuHeader{{"type", "ping"}}}.encode()
	alive := true
	for {
		if !alive || sendFrame(ctx, ws, websocket.MessageBinary, ping) != nil {
			_ = ws.CloseNow()
			return
		}
		timer := time.NewTimer(time.Duration(min(interval, 600)) * time.Second)
		alive = false
	wait:
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case next := <-pong:
				alive = true
				if next > 0 {
					interval = next
				}
			case <-timer.C:
				break wait
			}
		}
	}
}

func mergeFeishu(frame feishuFrame, pending map[string]feishuParts) []byte {
	sum, errSum := strconv.Atoi(first(frame.header("sum"), "1"))
	seq, errSeq := strconv.Atoi(first(frame.header("seq"), "0"))
	if errSum != nil || errSeq != nil || sum < 1 || sum > 100 || seq < 0 || seq >= sum {
		return nil
	}
	if sum == 1 {
		return append([]byte{}, frame.payload...)
	}
	key := frame.header("message_id")
	if key == "" {
		return nil
	}
	now := time.Now()
	for id, value := range pending {
		if now.After(value.expires) {
			delete(pending, id)
		}
	}
	batch, ok := pending[key]
	if !ok {
		if len(pending) >= 32 {
			return nil
		}
		batch = feishuParts{pieces: make([][]byte, sum), expires: now.Add(30 * time.Second)}
	}
	if len(batch.pieces) != sum {
		return nil
	}
	batch.total += len(frame.payload) - len(batch.pieces[seq])
	if batch.total > 2<<20 {
		delete(pending, key)
		return nil
	}
	batch.pieces[seq] = append([]byte{}, frame.payload...)
	for _, data := range batch.pieces {
		if data == nil {
			pending[key] = batch
			return nil
		}
	}
	delete(pending, key)
	return bytes.Join(batch.pieces, nil)
}

type feishuID struct {
	OpenID string `json:"open_id"`
}
type feishuMention struct {
	Key, Name string
	ID        feishuID
}

var blankLines = regexp.MustCompile(`\n{3,}`)

func feishuContent(kind string, raw []byte, mentions []feishuMention, bot string) (string, []string, int) {
	named := func(key string) string {
		for _, mention := range mentions {
			if mention.Key == key {
				if mention.ID.OpenID != "" && mention.ID.OpenID == bot {
					return ""
				}
				return "@" + first(mention.Name, key)
			}
		}
		return key
	}
	slices.SortStableFunc(mentions, func(a, b feishuMention) int { return len(b.Key) - len(a.Key) })
	unmention := func(text string) string {
		for _, mention := range mentions {
			if mention.Key != "" {
				text = strings.ReplaceAll(text, mention.Key, named(mention.Key))
			}
		}
		return text
	}
	type post struct {
		Title   string
		Content [][]struct {
			Tag, Text, Href, Language string
			UserID                    string `json:"user_id"`
			ImageKey                  string `json:"image_key"`
		}
	}
	switch kind {
	case "text", "image":
		var body struct {
			Text     string
			ImageKey string `json:"image_key"`
		}
		_ = json.Unmarshal(raw, &body)
		if kind == "text" {
			return strings.TrimSpace(slackSpaces.ReplaceAllString(unmention(body.Text), " ")), nil, 0
		}
		if body.ImageKey != "" {
			return "", []string{body.ImageKey}, 0
		}
	case "post":
		var body post
		if json.Unmarshal(raw, &body) != nil || body.Content == nil {
			var localized map[string]post
			_ = json.Unmarshal(raw, &localized)
			for _, item := range localized {
				if item.Content != nil {
					body = item
					break
				}
			}
		}
		if body.Content == nil {
			break
		}
		var text strings.Builder
		images := []string{}
		other := 0
		text.WriteString(body.Title)
		for _, paragraph := range body.Content {
			text.WriteByte('\n')
			for _, node := range paragraph {
				switch node.Tag {
				case "text", "md":
					text.WriteString(unmention(node.Text))
				case "a":
					text.WriteString(node.Text)
					if node.Href != "" && node.Href != node.Text {
						fmt.Fprintf(&text, " (%s)", node.Href)
					}
				case "at":
					text.WriteString(named(node.UserID))
				case "code_block":
					fmt.Fprintf(&text, "\n```%s\n%s\n```\n", node.Language, node.Text)
				case "hr":
					text.WriteString("---")
				case "img":
					images = append(images, node.ImageKey)
				case "media":
					other++
				}
			}
		}
		return strings.TrimSpace(blankLines.ReplaceAllString(text.String(), "\n\n")), images, other
	}
	return "", nil, 1
}

func (c *socketConnector) feishuEvent(raw []byte, bot string) *Incoming {
	var payload struct {
		Header struct {
			Type   string `json:"event_type"`
			Tenant string `json:"tenant_key"`
		}
		Event struct {
			Sender struct {
				ID     feishuID `json:"sender_id"`
				Type   string   `json:"sender_type"`
				Tenant string   `json:"tenant_key"`
			}
			Message struct {
				ID       string `json:"message_id"`
				Root     string `json:"root_id"`
				Thread   string `json:"thread_id"`
				Chat     string `json:"chat_id"`
				ChatType string `json:"chat_type"`
				Type     string `json:"message_type"`
				Content  string
				Mentions []feishuMention
			}
		}
	}
	if json.Unmarshal(raw, &payload) != nil || payload.Header.Type != "im.message.receive_v1" {
		return nil
	}
	msg, sender := payload.Event.Message, payload.Event.Sender
	kind := "mention"
	if msg.ChatType == "p2p" {
		kind = "direct"
	} else if !slices.ContainsFunc(msg.Mentions, func(m feishuMention) bool { return m.ID.OpenID == bot }) {
		return nil
	}
	text, refs, other := feishuContent(msg.Type, []byte(msg.Content), msg.Mentions, bot)
	event := &Incoming{EventKey: msg.ID, Kind: kind, Tenant: first(sender.Tenant, payload.Header.Tenant),
		Place: msg.Chat, MessageID: msg.ID, User: sender.ID.OpenID, Ignorable: sender.Type != "user",
		Text: protocol.ClipText(text, 40_000), Images: []ImageRef{}, OtherFiles: other}
	if msg.Thread != "" && msg.Root != msg.ID {
		event.Thread = stringValue(msg.Root)
	}
	for _, ref := range refs {
		if !validRef(ref) || len(event.Images) == 32 {
			event.OtherFiles++
			continue
		}
		c.rememberFile(ref, msg.ID)
		event.Images = append(event.Images, ImageRef{ref, protocol.ClipText(ref, 300), "image/png", 0})
	}
	return event
}
