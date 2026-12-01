package gateway

import (
	"encoding/json"
	"io"
	"os/exec"
	"time"
)

type Child struct {
	Events <-chan Event
	input  io.WriteCloser
	send   *json.Encoder
	cmd    *exec.Cmd
	done   chan struct{}
	stop   chan struct{}
}

func Launch(binary string, errorsOut io.Writer) (*Child, error) {
	cmd := exec.Command(binary)
	cmd.Stderr = errorsOut
	configureChild(cmd)
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		return nil, err
	}
	events := make(chan Event, 16)
	child := &Child{Events: events, input: input, send: json.NewEncoder(input), cmd: cmd, done: make(chan struct{}), stop: make(chan struct{})}
	go func() {
		defer close(events)
		defer close(child.done)
		decoder := json.NewDecoder(output)
		for {
			var event Event
			if err := decoder.Decode(&event); err != nil {
				break
			}
			select {
			case events <- event:
			case <-child.stop:
			}
		}
		_ = cmd.Wait()
	}()
	return child, nil
}

// Send and Close are owned by the core's mobile service lock.
func (child *Child) Send(command Command) error { return child.send.Encode(command) }

func (child *Child) Close() {
	close(child.stop)
	_ = child.input.Close()
	select {
	case <-child.done:
	case <-time.After(3 * time.Second):
		_ = child.cmd.Process.Kill()
		<-child.done
	}
}
