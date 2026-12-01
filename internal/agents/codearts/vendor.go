package codearts

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"helico/internal/protocol"
)

const (
	ServerUser     = "helico"
	startupTimeout = 60 * time.Second
)

type Vendor struct {
	base, password string
	client         *http.Client
	cancel         context.CancelFunc
	done           chan struct{}
	err            error
}

func StartVendor(ctx context.Context, program, dir string, environment map[string]string) (*Vendor, error) {
	var secret [24]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	address := listener.Addr().(*net.TCPAddr)
	if err := listener.Close(); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	vendor := &Vendor{base: "http://" + address.String(), password: hex.EncodeToString(secret[:]),
		cancel: cancel, done: make(chan struct{}),
		client: &http.Client{
			Transport: &http.Transport{ResponseHeaderTimeout: 45 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}}
	command := exec.CommandContext(ctx, program, "serve", "--port", strconv.Itoa(address.Port), "--hostname", "127.0.0.1")
	command.Dir, command.WaitDelay = dir, time.Second
	command.Env = command.Environ()
	for key, value := range environment {
		command.Env = append(command.Env, key+"="+value)
	}
	command.Env = append(command.Env,
		"CODEARTS_SERVER_USERNAME="+ServerUser, "CODEARTS_SERVER_PASSWORD="+vendor.password)
	hideConsole(command)
	output := &startupOutput{needle: []byte("listening on " + vendor.base), ready: make(chan struct{})}
	command.Stdout, command.Stderr = output, output
	if err := command.Start(); err != nil {
		cancel()
		return nil, err
	}
	go func() {
		vendor.err = command.Wait()
		close(vendor.done)
	}()

	timer := time.NewTimer(startupTimeout)
	defer timer.Stop()
	select {
	case <-output.ready:
		return vendor, nil
	case <-ctx.Done():
		vendor.Close()
		return nil, ctx.Err()
	case <-timer.C:
		vendor.Close()
		return nil, errors.New("CodeArts 本地服务 60 秒内没有启动")
	case <-vendor.done:
		vendor.Close()
		message := strings.TrimSpace(ansiColor.ReplaceAllString(string(output.tail), ""))
		if message == "" {
			return nil, fmt.Errorf("CodeArts 本地服务启动失败: %v", vendor.err)
		}
		return nil, errors.New(message)
	}
}

func (vendor *Vendor) Close() {
	vendor.cancel()
	<-vendor.done
	vendor.client.CloseIdleConnections()
}

var ansiColor = regexp.MustCompile("\x1b\\[[0-9;]*m")

type startupOutput struct {
	needle, tail []byte
	ready        chan struct{}
	found        bool
}

func (output *startupOutput) Write(chunk []byte) (int, error) {
	if !output.found {
		output.tail = append(output.tail, chunk...)
		if bytes.Contains(output.tail, output.needle) {
			output.found = true
			close(output.ready)
		}
		const limit = 32 * 1024
		if len(output.tail) > limit {
			output.tail = output.tail[:copy(output.tail, output.tail[len(output.tail)-limit:])]
		}
	}
	return len(chunk), nil
}

type HTTPError struct {
	Status int
	Text   string
}

func (failure *HTTPError) Error() string { return failure.Text }

func (vendor *Vendor) Call(ctx context.Context, method, path, dir string, body, result any) error {
	var source io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		source = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, vendor.base+path+"?"+url.Values{"directory": {dir}}.Encode(), source)
	if err != nil {
		return err
	}
	request.SetBasicAuth(ServerUser, vendor.password)
	request.Header.Set("Content-Type", "application/json")
	response, err := vendor.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	const limit = protocol.MaxCoreFrame * 4
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("CodeArts HTTP response exceeds the message limit")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var failure struct {
			Message string
			Data    struct{ Message string }
		}
		_ = json.Unmarshal(data, &failure)
		message := failure.Data.Message
		if message == "" {
			message = failure.Message
		}
		if message == "" {
			message = strings.TrimSpace(string(data))
		}
		if message == "" {
			message = response.Status
		}
		return &HTTPError{Status: response.StatusCode, Text: protocol.ClipText(message, 4096)}
	}
	if result != nil {
		return json.Unmarshal(data, result)
	}
	return nil
}

func (vendor *Vendor) events(ctx context.Context, connected func(), handle func(json.RawMessage)) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, vendor.base+"/global/event", nil)
	if err != nil {
		return err
	}
	request.SetBasicAuth(ServerUser, vendor.password)
	request.Header.Set("Accept", "text/event-stream")
	response, err := vendor.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		return fmt.Errorf("CodeArts event stream: %s", response.Status)
	}
	connected()
	reader := bufio.NewScanner(response.Body)
	reader.Buffer(make([]byte, 64*1024), protocol.MaxCoreFrame)
	var data bytes.Buffer
	for reader.Scan() {
		line := reader.Bytes()
		if len(line) == 0 {
			if data.Len() > 0 {
				handle(bytes.TrimSuffix(data.Bytes(), []byte("\n")))
				data.Reset()
			}
			continue
		}
		if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			value, _ = bytes.CutPrefix(value, []byte(" "))
			if data.Len()+len(value) >= protocol.MaxCoreFrame {
				return errors.New("CodeArts event exceeds the message limit")
			}
			data.Write(value)
			data.WriteByte('\n')
		}
	}
	return reader.Err()
}
