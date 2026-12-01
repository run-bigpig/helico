package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

type Client struct {
	conn    net.Conn
	done    chan struct{}
	events  chan Event
	close   sync.Once
	write   sync.Mutex
	mu      sync.Mutex
	next    atomic.Int64
	pending map[int64]chan inbound
}

type inbound struct {
	ID     int64           `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
	Event
}

func Dial(ctx context.Context, home string) (*Client, error) {
	conn, err := DialContext(ctx, home)
	if err != nil {
		return nil, err
	}
	client := &Client{
		conn: conn, done: make(chan struct{}), events: make(chan Event, 1024),
		pending: map[int64]chan inbound{},
	}
	go client.read()
	return client, nil
}

func (c *Client) Events() <-chan Event  { return c.events }
func (c *Client) Done() <-chan struct{} { return c.done }

func (c *Client) Close() {
	c.close.Do(func() {
		close(c.done)
		c.conn.Close()
	})
}

func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	id := c.next.Add(1)
	if params == nil {
		params = struct{}{}
	}
	request := struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params"`
	}{id, method, params}
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	if len(data)+1 > maxDaemonFrame {
		return errors.New("daemon request exceeds the frame limit")
	}
	reply := make(chan inbound, 1)
	c.mu.Lock()
	c.pending[id] = reply
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	c.write.Lock()
	deadline, found := ctx.Deadline()
	if limit := time.Now().Add(5 * time.Second); !found || limit.Before(deadline) {
		deadline = limit
	}
	if err = ctx.Err(); err == nil {
		_ = c.conn.SetWriteDeadline(deadline)
		_, err = c.conn.Write(append(data, '\n'))
	}
	c.write.Unlock()
	if err != nil {
		return err
	}
	var response inbound
	select {
	case response = <-reply:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		// The read loop can queue a reply and then see EOF, such as after retire.
		select {
		case response = <-reply:
		default:
			return net.ErrClosed
		}
	}
	if response.Error != "" {
		return errors.New(response.Error)
	}
	if out != nil {
		return json.Unmarshal(response.Result, out)
	}
	return nil
}

func (c *Client) read() {
	defer close(c.events)
	defer c.Close()
	scan := bufio.NewScanner(c.conn)
	scan.Buffer(make([]byte, 16*1024), maxDaemonFrame)
	for scan.Scan() {
		var frame inbound
		if json.Unmarshal(scan.Bytes(), &frame) != nil {
			return
		}
		if frame.Event.Event != "" {
			select {
			case c.events <- frame.Event:
			default:
				// Core reconnects and replays its last offset after a slow consumer.
				return
			}
			continue
		}
		c.mu.Lock()
		reply := c.pending[frame.ID]
		c.mu.Unlock()
		if reply != nil {
			select {
			case reply <- frame:
			default:
			}
		}
	}
}
