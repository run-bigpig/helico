package channels

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"sync"
)

type activeChannel struct {
	config    Channel
	connector Connector
}

// RunGateway receives only private IPC commands from its Go core parent. Platform adapters
// decide which events to forward, and only an accepted command releases a deferred ACK.
func RunGateway(ctx context.Context, input io.Reader, output io.Writer, factories map[string]Factory) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	commands := make(chan Command)
	go func() {
		defer close(commands)
		reader := json.NewDecoder(input)
		for {
			var cmd Command
			if reader.Decode(&cmd) != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case commands <- cmd:
			}
		}
	}()
	writer := json.NewEncoder(output)
	var writeMu sync.Mutex
	emit := func(event Event) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		err := writer.Encode(event)
		if err != nil {
			stop()
		}
		return err
	}
	active := make(map[string]activeChannel)
	defer func() {
		for _, channel := range active {
			channel.connector.Stop()
		}
	}()
	var workers sync.WaitGroup
	defer func() { stop(); workers.Wait() }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case cmd, open := <-commands:
			if !open {
				return nil
			}
			if cmd.Type == "channels" {
				applyChannels(ctx, cmd.Channels, active, factories, emit)
				continue
			}
			current := active[cmd.ChannelID].connector
			switch cmd.Type {
			case "accepted":
				if current != nil && validRef(cmd.EventKey) {
					workers.Go(func() { current.Accepted(cmd.EventKey) })
				}
			case "fetch":
				if !validID(cmd.RequestID) || len(cmd.Images) > 16 {
					continue
				}
				workers.Go(func() {
					if current == nil {
						for _, ref := range cmd.Images {
							_ = emit(Event{Type: "image", Image: &Image{RequestID: cmd.RequestID, Ref: ref, Data: []byte{}, Done: true, Error: stringValue("not connected")}})
						}
					} else {
						current.Fetch(ctx, cmd.RequestID, cmd.Images)
					}
				})
			case "deliver":
				if cmd.Delivery == nil || !validID(cmd.OutboxID) || !validRef(cmd.Place) || cmd.Op != "post" && cmd.Op != "react" {
					continue
				}
				workers.Go(func() {
					reply := DeliverResult{OutboxID: cmd.OutboxID, Error: stringValue("not connected")}
					if current != nil {
						reply = current.Deliver(ctx, *cmd.Delivery)
					}
					_ = emit(Event{Type: "delivered", DeliverResult: &reply})
				})
			}
		}
	}
}

func applyChannels(ctx context.Context, wanted []Channel, active map[string]activeChannel, factories map[string]Factory, emit Emit) {
	keep := make(map[string]bool, len(wanted))
	for _, config := range wanted {
		if !validID(config.ID) || keep[config.ID] {
			continue
		}
		keep[config.ID] = true
		if old, found := active[config.ID]; found {
			if config.Platform == old.config.Platform && config.Revision == old.config.Revision && maps.Equal(config.Credentials, old.config.Credentials) {
				continue
			}
			old.connector.Stop()
			delete(active, config.ID)
		}
		factory := factories[config.Platform]
		if factory == nil {
			_ = emit(Event{Type: "state", ChannelID: config.ID, Revision: config.Revision, ChannelState: &ChannelState{State: "failed", Error: stringValue("adapter-unavailable")}})
			continue
		}
		_ = emit(Event{Type: "state", ChannelID: config.ID, Revision: config.Revision, ChannelState: &ChannelState{State: "connecting"}})
		send := func(event Event) error {
			event.Revision = config.Revision
			return emit(event)
		}
		active[config.ID] = activeChannel{config, factory(ctx, config, send)}
	}
	for id, old := range active {
		if !keep[id] {
			old.connector.Stop()
			delete(active, id)
		}
	}
}
