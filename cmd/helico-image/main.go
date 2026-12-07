package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"helico/internal/backend"
	"helico/internal/imagegen"
	"helico/internal/protocol"
)

type result struct {
	Path string `json:"path"`
	imagegen.Info
}

const usage = `Usage:
  helico-image status [--json]
  helico-image generate --prompt TEXT --output PATH [--reference PATH ...] [--json]
  helico-image edit --input BASE --prompt TEXT --output PATH [--reference PATH ...] [--json]

Repeat --reference to send multiple reference images in one request, in order.
For edit, the first --input is the base. Additional --input paths are accepted as references.
Relative paths are read and written in the current directory. Output files must be new.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	jsonOutput, err := run(ctx, os.Args[1:])
	if err == nil {
		return
	}
	problem, ok := errors.AsType[*imagegen.Problem](err)
	if !ok {
		problem = &imagegen.Problem{Code: "local-error", Message: err.Error()}
	}
	if jsonOutput {
		_ = json.NewEncoder(os.Stderr).Encode(problem)
	} else {
		fmt.Fprintf(os.Stderr, "%s: %s\n", problem.Code, problem.Message)
	}
	os.Exit(1)
}

func run(ctx context.Context, args []string) (bool, error) {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Print(usage)
		return false, nil
	}
	if args[0] == "--version" {
		fmt.Println(protocol.AppVersion)
		return false, nil
	}
	operation := args[0]
	if operation != "status" && operation != "generate" && operation != "edit" {
		return false, &imagegen.Problem{Code: "unknown-operation", Message: "use status, generate or edit"}
	}
	flags := flag.NewFlagSet(operation, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	jsonOutput := flags.Bool("json", false, "emit JSON")
	var prompt, output *string
	var inputs, references []string
	if operation != "status" {
		prompt = flags.String("prompt", "", "image instructions")
		output = flags.String("output", "", "new output file")
		flags.Func("reference", "reference image file (repeat for multiple references)", func(path string) error {
			references = append(references, path)
			return nil
		})
	}
	if operation == "edit" {
		flags.Func("input", "input image file (repeat for multiple references)", func(path string) error {
			inputs = append(inputs, path)
			return nil
		})
	}
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(usage)
			return *jsonOutput, nil
		}
		return *jsonOutput, &imagegen.Problem{Code: "invalid-arguments", Message: "see helico-image --help"}
	}
	var err error
	if operation == "status" {
		var data []byte
		data, err = call(ctx, operation, "", "", nil)
		if err == nil {
			var status imagegen.Status
			err = json.Unmarshal(data, &status)
			if err == nil {
				if *jsonOutput {
					return *jsonOutput, json.NewEncoder(os.Stdout).Encode(status)
				}
				fmt.Println(status.State, strings.TrimSpace(status.Model))
			}
		}
		return *jsonOutput, err
	}
	if operation == "edit" && (len(inputs) == 0 || inputs[0] == "") {
		return *jsonOutput, &imagegen.Problem{Code: "invalid-arguments", Message: "provide the base image with --input for editing"}
	}
	image, err := saveImage(ctx, operation, *prompt, append(inputs, references...), *output)
	if err != nil {
		return *jsonOutput, err
	}
	if *jsonOutput {
		return *jsonOutput, json.NewEncoder(os.Stdout).Encode(image)
	}
	fmt.Println(image.Path)
	return *jsonOutput, nil
}

func call(ctx context.Context, operation, contentType, format string, body io.Reader) ([]byte, error) {
	home := os.Getenv(imagegen.HomeEnv)
	if home == "" {
		var err error
		home, err = imageHome()
		if err != nil {
			return nil, err
		}
	}
	offline := &imagegen.Problem{Code: "core-unavailable", Message: "start an updated Helico Core on this machine"}
	token := os.Getenv(imagegen.SessionEnv)
	if token == "" && strings.HasPrefix(os.Getenv("HELICO_OWNER"), "conversation:") {
		return nil, &imagegen.Problem{Code: "permission-denied", Message: "open a new writable Helico conversation after enabling image generation"}
	}
	endpoint, err := imagegen.ReadEndpoint(home)
	if err != nil {
		return nil, offline
	}
	if token == "" {
		token = endpoint.Token
	}
	method := http.MethodPost
	if operation == "status" {
		method = http.MethodGet
	}
	ctx, cancel := context.WithTimeout(ctx, imagegen.RequestTimeout+5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, endpoint.Address(operation), body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if format != "" && format != "png" {
		request.Header.Set(imagegen.FormatHeader, format)
	}
	client := &http.Client{
		Transport:     &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		if operation != "status" {
			return nil, &imagegen.Problem{Code: "outcome-unknown", Message: "Helico Core did not confirm this request; check before trying again"}
		}
		return nil, offline
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		raw, _ := imagegen.ReadLimit(response.Body, 8192)
		var problem imagegen.Problem
		if json.Unmarshal(raw, &problem) == nil && problem.Code != "" {
			return nil, &problem
		}
		return nil, offline
	}
	limit := int64(imagegen.MaxBytes)
	if operation == "status" {
		limit = 8192
	}
	return imagegen.ReadLimit(response.Body, limit)
}

func saveImage(ctx context.Context, operation, prompt string, inputs []string, destination string) (result, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" || len(prompt) > imagegen.MaxPrompt || destination == "" {
		return result{}, &imagegen.Problem{Code: "invalid-arguments", Message: "provide a prompt within the image prompt limit and an output path"}
	}
	if len(inputs) > imagegen.MaxEditImages {
		return result{}, &imagegen.Problem{Code: "too-many-inputs", Message: fmt.Sprintf("provide at most %d input images", imagegen.MaxEditImages)}
	}
	output, err := filepath.Abs(destination)
	if err != nil {
		return result{}, err
	}
	expected := map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp"}[strings.ToLower(filepath.Ext(output))]
	if expected == "" {
		return result{}, &imagegen.Problem{Code: "invalid-output", Message: "use a .png, .jpg, .jpeg or .webp output path"}
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return result{}, err
		}
		return result{}, &imagegen.Problem{Code: "output-exists", Message: "choose an unused output path"}
	}
	temp, err := os.CreateTemp(filepath.Dir(output), ".helico-image-*")
	if err != nil {
		return result{}, &imagegen.Problem{Code: "invalid-output", Message: err.Error()}
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	var body io.Reader
	contentType := "application/json"
	if len(inputs) == 0 {
		payload, err := json.Marshal(map[string]string{"prompt": prompt})
		if err != nil {
			return result{}, err
		}
		body = bytes.NewReader(payload)
	} else {
		images := make([][]byte, 0, len(inputs))
		remaining := int64(imagegen.MaxBytes)
		for _, path := range inputs {
			file, err := os.Open(path)
			if err != nil {
				return result{}, &imagegen.Problem{Code: "invalid-input", Message: err.Error()}
			}
			stat, err := file.Stat()
			if err != nil || !stat.Mode().IsRegular() {
				file.Close()
				return result{}, &imagegen.Problem{Code: "invalid-input", Message: fmt.Sprintf("the input %q must be a regular image file", path)}
			}
			data, err := imagegen.ReadLimit(file, remaining)
			file.Close()
			if err != nil {
				return result{}, err
			}
			remaining -= int64(len(data))
			images = append(images, data)
		}
		body, contentType, err = imagegen.EditBody(prompt, images, "", "")
		if err != nil {
			return result{}, err
		}
	}
	data, err := call(ctx, operation, contentType, strings.TrimPrefix(expected, "image/"), body)
	if err != nil {
		return result{}, err
	}
	info, err := imagegen.Inspect(data)
	if err != nil {
		return result{}, err
	}
	if info.MIME != expected {
		return result{}, &imagegen.Problem{Code: "output-format-mismatch", Message: "the chosen extension does not match the returned " + info.MIME}
	}
	if _, err := temp.Write(data); err != nil {
		return result{}, err
	}
	if err := temp.Close(); err != nil {
		return result{}, err
	}
	if ctx.Err() != nil {
		return result{}, ctx.Err()
	}
	if err := publish(temp.Name(), output); err != nil {
		if _, statErr := os.Lstat(output); statErr == nil {
			return result{}, &imagegen.Problem{Code: "output-exists", Message: "another process wrote the output path"}
		}
		return result{}, err
	}
	return result{Path: output, Info: info}, nil
}

func imageHome() (string, error) {
	if os.Getenv(backend.HomeEnv) != "" {
		return backend.Home()
	}
	// Remote bundles live in <data directory>/runtime/<release>.
	binary, err := os.Executable()
	if err == nil {
		resolved, err := filepath.EvalSymlinks(binary)
		if err == nil {
			runtimeDir := filepath.Dir(filepath.Dir(resolved))
			if filepath.Base(runtimeDir) == "runtime" {
				data := filepath.Dir(runtimeDir)
				if _, err := imagegen.ReadEndpoint(data); err == nil {
					return data, nil
				}
			}
		}
	}
	return backend.Home()
}
