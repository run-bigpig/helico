package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"

	"helico/internal/backend"
	"helico/internal/process"
	"helico/internal/usage"
)

type usageScanWorker struct {
	command *exec.Cmd
	input   io.WriteCloser
	output  io.ReadCloser
	encode  *json.Encoder
	decode  *json.Decoder
}

func startUsageScanWorker(ctx context.Context) (*usageScanWorker, error) {
	executable, err := backend.CompanionPath("helico-helper")
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(executable); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Development can run core from go run without installing companion binaries.
			return nil, nil
		}
		return nil, err
	}
	command := exec.CommandContext(ctx, executable, "usage-scan")
	process.HideConsole(command)
	input, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := command.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return nil, err
	}
	if err := command.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		return nil, err
	}
	return &usageScanWorker{command: command, input: input, output: output, encode: json.NewEncoder(input), decode: json.NewDecoder(output)}, nil
}

func (worker *usageScanWorker) scan(request usage.Request) (usage.Result, error) {
	var result usage.Result
	if err := worker.encode.Encode(request); err != nil {
		return result, err
	}
	if err := worker.decode.Decode(&result); err != nil {
		return result, err
	}
	if result.Problem != "" {
		return result, errors.New(result.Problem)
	}
	return result, nil
}

func (worker *usageScanWorker) close() {
	_ = worker.input.Close()
	_ = worker.output.Close()
	_ = worker.command.Wait()
}
