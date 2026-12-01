package core

import (
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/attachments"
	"helico/internal/backend"
	"helico/internal/channels"
	"helico/internal/store"
)

type channelService struct {
	server      *Server
	binary      string
	credentials *store.Credentials
	wake        chan struct{}
	done        chan struct{}
	mu          sync.Mutex
	states      map[string]channels.ChannelState
	matching    map[string]channels.Channel
	images      map[string]*channelImages
	canRun      bool
	workers     sync.WaitGroup
	turns       map[string]context.CancelFunc
}

type channelImages struct {
	parts map[string][]byte
	kept  []string
	lost  int
	until time.Time
}

type activeChannelDelivery struct {
	row   store.ChannelOutboxRow
	until time.Time
}

func (s *Server) StartChannels(binary string) error {
	mcpBinary, err := backend.CompanionPath("helico-mcp")
	if err != nil {
		return err
	}
	file, err := os.Stat(mcpBinary)
	canRun := err == nil && file.Mode().IsRegular()
	return s.startChannelService(binary, canRun)
}

func (s *Server) startChannelService(binary string, canRun bool) error {
	file, err := os.Stat(binary)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !file.Mode().IsRegular() {
		return errors.New("channel gateway is not a regular file")
	}
	if err := s.db.RecoverChannelRequests(s.ctx); err != nil {
		return err
	}
	service := &channelService{
		server: s, binary: binary, credentials: s.credentials,
		wake: make(chan struct{}, 1), done: make(chan struct{}),
		states: map[string]channels.ChannelState{}, matching: map[string]channels.Channel{}, images: map[string]*channelImages{},
	}
	service.canRun = canRun
	service.turns = map[string]context.CancelFunc{}
	s.channels.Store(service)
	go service.run()
	return nil
}

func (c *channelService) changed() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *channelService) run() {
	defer close(c.done)
	defer c.workers.Wait()
	ctx := c.server.ctx
	var gateway *channels.GatewayLink
	defer func() {
		if gateway != nil {
			gateway.Close()
		}
	}()
	var events <-chan channels.Event
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var retryAt time.Time
	var attempts int
	delays := []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, time.Minute}
	posting := map[string]activeChannelDelivery{}
	posted := map[string]int64{}
	restart := func() {
		if gateway != nil {
			gateway.Close()
			gateway, events = nil, nil
		}
		clear(posting)
		c.mu.Lock()
		for id, state := range c.states {
			if state.State != "failed" {
				c.states[id] = channels.ChannelState{State: "connecting"}
			}
		}
		c.mu.Unlock()
		retryAt = time.Now().Add(delays[min(attempts, len(delays)-1)])
		attempts++
		c.notify()
	}
	var synchronized []channels.Channel
	for {
		if ctx.Err() != nil {
			return
		}
		wanted, err := c.wanted(ctx)
		if err != nil {
			log.Printf("Load channel configurations: %v", err)
		} else if len(wanted) == 0 {
			if gateway != nil {
				gateway.Close()
				gateway, events = nil, nil
				clear(posting)
			}
		} else if gateway == nil && !time.Now().Before(retryAt) {
			gateway, err = channels.StartGateway(ctx, c.binary)
			if err != nil {
				log.Printf("Launch channel gateway: %v", err)
				restart()
			} else {
				events = gateway.Events()
				synchronized = nil
			}
		}
		if gateway != nil && err == nil {
			if !slices.EqualFunc(wanted, synchronized, equalChannelConnector) {
				gateway.Send(channels.Command{Type: "channels", Channels: wanted})
				synchronized = wanted
			}
			c.pump(ctx, gateway, posting, posted)
		}
		for request, upload := range c.images {
			if time.Now().After(upload.until) {
				c.finishImages(ctx, request, upload)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			c.schedule(ctx)
		case <-ticker.C:
			c.schedule(ctx)
		case event, open := <-events:
			if !open {
				restart()
				continue
			}
			switch event.Type {
			case "state":
				if c.channelState(ctx, event) && event.ChannelState.State == "connected" {
					attempts = 0
				}
			case "event":
				c.accept(ctx, gateway, event)
			case "image":
				c.imagePart(ctx, event.Image)
			case "delivered":
				c.delivered(ctx, event.DeliverResult, posting, posted)
			}
		}
	}
}

func equalChannelConnector(a, b channels.Channel) bool {
	return a.ID == b.ID && a.Platform == b.Platform && a.Revision == b.Revision && maps.Equal(a.Credentials, b.Credentials)
}

func (c *channelService) wanted(ctx context.Context) ([]channels.Channel, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.server.db.Channels(ctx)
	if err != nil {
		return nil, err
	}
	wanted := make([]channels.Channel, 0, len(saved))
	loaded := map[string]channels.Channel{}
	for _, channel := range saved {
		if !channel.Enabled || len(channelCredentialKeys(channel.Platform)) == 0 {
			continue
		}
		payload, err := c.channelCredentials(channel)
		if err != nil {
			return nil, err
		}
		if !hasChannelCredentials(channel.Platform, payload) {
			continue
		}
		next := channels.Channel{ID: channel.ID, Platform: channel.Platform, Credentials: payload}
		last, ok := c.matching[channel.ID]
		if ok && last.Platform == next.Platform && maps.Equal(last.Credentials, payload) {
			next.Revision = last.Revision
		} else {
			next.Revision = uuid.NewString()
			delete(c.states, channel.ID)
		}
		loaded[channel.ID] = next
		wanted = append(wanted, next)
	}
	for id := range c.states {
		if _, ok := loaded[id]; !ok {
			delete(c.states, id)
		}
	}
	c.matching = loaded
	return wanted, nil
}

func (c *channelService) channelState(ctx context.Context, event channels.Event) bool {
	state := event.ChannelState
	if state == nil || !slices.Contains([]string{"connected", "connecting", "failed"}, state.State) {
		return false
	}
	c.mu.Lock()
	config, ok := c.matching[event.ChannelID]
	if !ok || config.Revision != event.Revision {
		c.mu.Unlock()
		return false
	}
	channel, err := c.server.db.Channel(ctx, event.ChannelID)
	if err != nil || !channel.Enabled {
		c.mu.Unlock()
		return false
	}
	if state.Tenant != nil && *state.Tenant != "" {
		channel.Tenant, channel.TenantName, channel.BotUserID = state.Tenant, state.TenantName, state.BotUserID
		if err := c.server.db.SaveChannel(ctx, channel); err != nil {
			c.mu.Unlock()
			log.Printf("Save channel platform identity: %v", err)
			return false
		}
	}
	if state.Error != nil {
		message := *state.Error
		for _, secret := range config.Credentials {
			if len(secret) >= 4 {
				message = strings.ReplaceAll(message, secret, "[已隐藏]")
			}
		}
		state.Error = &message
	}
	c.states[event.ChannelID] = *state
	c.mu.Unlock()
	c.notify()
	return true
}

func (c *channelService) accept(ctx context.Context, link *channels.GatewayLink, event channels.Event) {
	if event.Incoming == nil || !event.Incoming.Valid() {
		return
	}
	c.mu.Lock()
	config, ok := c.matching[event.ChannelID]
	if !ok || config.Revision != event.Revision {
		c.mu.Unlock()
		return
	}
	taken, err := c.server.db.TakeChannelEvent(ctx, event.ChannelID, *event.Incoming)
	c.mu.Unlock()
	if err != nil {
		log.Printf("Commit channel event: %v", err)
		return
	}
	if !link.Send(channels.Command{Type: "accepted", ChannelID: event.ChannelID, EventKey: event.EventKey}) {
		return
	}
	if len(taken.Images) > 0 {
		refs := make([]string, 0, len(taken.Images))
		upload := &channelImages{parts: make(map[string][]byte), kept: []string{}, until: time.Now().Add(45 * time.Second)}
		for _, image := range taken.Images {
			refs = append(refs, image.Ref)
			upload.parts[image.Ref] = nil
		}
		c.images[taken.RequestID] = upload
		if !link.Send(channels.Command{Type: "fetch", RequestID: taken.RequestID, ChannelID: event.ChannelID, Images: refs}) {
			c.finishImages(ctx, taken.RequestID, upload)
		}
	}
}

func (c *channelService) imagePart(ctx context.Context, image *channels.Image) {
	if image == nil {
		return
	}
	upload := c.images[image.RequestID]
	if upload == nil {
		return
	}
	data, waiting := upload.parts[image.Ref]
	if !waiting {
		return
	}
	if image.Error != nil || len(image.Data) > attachments.MaxChunk || len(data)+len(image.Data) > attachments.MaxBytes {
		upload.lost++
	} else if data = append(data, image.Data...); !image.Done {
		upload.parts[image.Ref] = data
		return
	} else if kept, err := c.server.attachments.Put(ctx, data, false); err == nil {
		upload.kept = append(upload.kept, kept.ID)
	} else {
		upload.lost++
	}
	delete(upload.parts, image.Ref)
	if len(upload.parts) == 0 {
		c.finishImages(ctx, image.RequestID, upload)
	}
}

func (c *channelService) finishImages(ctx context.Context, request string, upload *channelImages) {
	if err := c.server.db.ChannelImages(ctx, request, upload.kept, upload.lost+len(upload.parts)); err != nil && ctx.Err() == nil {
		log.Printf("Save channel request images: %v", err)
		upload.until = time.Now().Add(time.Second)
		return
	}
	delete(c.images, request)
}

func (c *channelService) pump(ctx context.Context, link *channels.GatewayLink, posting map[string]activeChannelDelivery, posted map[string]int64) {
	now := time.Now()
	for _, delivery := range posting {
		if now.After(delivery.until) {
			link.Stop()
			return
		}
	}
	if len(posting) >= 16 {
		return
	}
	pending, err := c.server.db.ChannelOutbox(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("Read channel outbox: %v", err)
		}
		return
	}
	held := make(map[string]bool)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, row := range pending {
		where := row.ChannelID + ":" + row.Place
		if held[where] {
			continue
		}
		held[where] = true
		if posting[where].row.OutboxID != "" || c.states[row.ChannelID].State != "connected" ||
			row.NextAt > now.UnixMilli() || now.UnixMilli()-posted[where] < channelGap(row.Platform) {
			continue
		}
		if !link.Send(channels.Command{Type: "deliver", ChannelID: row.ChannelID, Delivery: &row.Delivery}) {
			return
		}
		posting[where] = activeChannelDelivery{row: row, until: now.Add(60 * time.Second)}
		if len(posting) >= 16 {
			return
		}
	}
	for where, last := range posted {
		if now.UnixMilli()-last > 3100 {
			delete(posted, where)
		}
	}
}

func (c *channelService) delivered(ctx context.Context, result *channels.DeliverResult, posting map[string]activeChannelDelivery, posted map[string]int64) {
	if result == nil {
		return
	}
	for place, match := range posting {
		if match.row.OutboxID == result.OutboxID {
			now := time.Now().UnixMilli()
			if err := c.server.db.ChannelDeliveryResult(ctx, match.row, *result, now); err != nil {
				log.Printf("Save channel delivery result: %v", err)
			}
			delete(posting, place)
			if match.row.Op == "post" {
				posted[place] = now
			}
			return
		}
	}
}

func channelGap(platform string) int64 {
	switch platform {
	case "slack":
		return 1100
	case "dingtalk":
		return 3100
	default:
		return 250
	}
}
