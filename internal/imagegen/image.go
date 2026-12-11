package imagegen

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	_ "golang.org/x/image/webp"
)

const (
	MaxBytes       = 32 << 20
	MaxEditImages  = 16
	MaxPixels      = 24_000_000
	MaxPrompt      = 32_000
	RequestTimeout = 5 * time.Minute
)

const Route = "/helico-image/v1/"
const FormatHeader = "X-Helico-Image-Format"

type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (p *Problem) Error() string { return p.Message }

type Info struct {
	MIME   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

func Inspect(data []byte) (Info, error) {
	_, info, err := decodeImage(data)
	return info, err
}

func decodeImage(data []byte) (image.Image, Info, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Height > MaxPixels || config.Width > MaxPixels/config.Height {
		return nil, Info{}, &Problem{"invalid-image", "expected a PNG, JPEG or WebP within the image pixel limit"}
	}
	pixels, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, Info{}, &Problem{"invalid-image", "the image is incomplete or invalid"}
	}
	return pixels, Info{"image/" + format, config.Width, config.Height}, nil
}

func ReadLimit(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, &Problem{"image-too-large", "image request or response exceeds the byte limit"}
	}
	return data, nil
}

// ReadEdit preserves the input order and caps the combined image bytes.
func ReadEdit(r *http.Request) (string, [][]byte, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return "", nil, err
	}
	var prompt string
	var hasPrompt bool
	var inputs [][]byte
	remaining := int64(MaxBytes)
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", nil, err
		}
		switch {
		case part.FormName() == "prompt" && !hasPrompt:
			content, err := ReadLimit(part, MaxPrompt)
			if err != nil {
				return "", nil, err
			}
			prompt = string(content)
			hasPrompt = true
		case part.FormName() == "image":
			if len(inputs) == MaxEditImages {
				return "", nil, &Problem{"too-many-inputs", fmt.Sprintf("provide at most %d input images", MaxEditImages)}
			}
			input, err := ReadLimit(part, remaining)
			if err != nil {
				return "", nil, err
			}
			if len(input) == 0 {
				return "", nil, &Problem{"invalid-input", fmt.Sprintf("input image %d is empty", len(inputs)+1)}
			}
			remaining -= int64(len(input))
			inputs = append(inputs, input)
		default:
			return "", nil, &Problem{"invalid-request", "expected one prompt and one or more input images"}
		}
	}
	if len(inputs) == 0 {
		return "", nil, &Problem{"invalid-request", "an input image is required"}
	}
	return prompt, inputs, nil
}

func EditBody(prompt string, inputs [][]byte) (io.Reader, string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("prompt", prompt); err != nil {
		return nil, "", err
	}
	for index, input := range inputs {
		info, err := Inspect(input)
		if err != nil {
			return nil, "", &Problem{"invalid-image", fmt.Sprintf("input image %d: %s", index+1, err)}
		}
		extension := strings.TrimPrefix(info.MIME, "image/")
		name := "input." + extension
		if len(inputs) > 1 {
			name = fmt.Sprintf("input-%d.%s", index+1, extension)
		}
		part, err := writer.CreateFormFile("image", name)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(input); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return &body, writer.FormDataContentType(), nil
}

type Provider struct {
	Base, Model, Key string
	Headers          map[string]string
}

var providerHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

type responseInput struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

func (p Provider) Run(ctx context.Context, prompt string, inputs [][]byte, format string) ([]byte, Info, error) {
	content := make([]responseInput, 1, len(inputs)+1)
	content[0] = responseInput{Type: "input_text", Text: prompt}
	for index, input := range inputs {
		info, err := Inspect(input)
		if err != nil {
			return nil, Info{}, &Problem{"invalid-image", fmt.Sprintf("input image %d: %s", index+1, err)}
		}
		content = append(content, responseInput{Type: "input_image", ImageURL: "data:" + info.MIME + ";base64," + base64.StdEncoding.EncodeToString(input)})
	}
	body, err := json.Marshal(map[string]any{
		"model": p.Model, "input": []map[string]any{{"role": "user", "content": content}}, "store": false,
	})
	if err != nil {
		return nil, Info{}, err
	}
	address := strings.TrimRight(p.Base, "/")
	if !strings.HasSuffix(address, "/responses") {
		address += "/responses"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return nil, Info{}, &Problem{"invalid-provider", "invalid image API address"}
	}
	for name, value := range p.Headers {
		request.Header.Set(name, value)
	}
	request.Header.Set("Authorization", "Bearer "+p.Key)
	request.Header.Set("Content-Type", "application/json")
	response, err := providerHTTP.Do(request)
	if err != nil {
		return nil, Info{}, &Problem{"upstream-outcome-unknown", "the image API did not confirm the result; check the provider before trying again"}
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, Info{}, providerProblem(response, p.Key)
	}
	raw, err := ReadLimit(response.Body, int64(base64.StdEncoding.EncodedLen(MaxBytes))+(1<<20))
	if err != nil {
		if problem, ok := errors.AsType[*Problem](err); ok {
			return nil, Info{}, problem
		}
		return nil, Info{}, &Problem{"upstream-outcome-unknown", "the image API response was interrupted"}
	}
	var result struct {
		Status string
		Output []struct {
			Type, Status, Result string
			Content              []struct {
				Type, Text string
				ImageURL   string `json:"image_url"`
			}
		}
		Error *struct{ Message string }
	}
	if json.Unmarshal(raw, &result) != nil {
		return nil, Info{}, &Problem{"upstream-outcome-unknown", "the image API did not return a valid Responses result"}
	}
	if result.Error != nil {
		return nil, Info{}, &Problem{"upstream-rejected", "image API request failed" + providerErrorDetail(result.Error.Message, p.Key)}
	}
	if result.Status != "" && result.Status != "completed" {
		return nil, Info{}, &Problem{"upstream-outcome-unknown", "the image API did not return a completed response"}
	}
	for _, item := range result.Output {
		if item.Status != "" && item.Status != "completed" {
			continue
		}
		if item.Type == "image_generation_call" && item.Result != "" {
			return outputImage(item.Result, format)
		}
		if item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			var encoded string
			switch part.Type {
			case "output_text":
				encoded = inlineImage(part.Text)
			case "output_image":
				encoded = inlineImage(part.ImageURL)
			}
			if encoded != "" {
				return outputImage(encoded, format)
			}
		}
	}
	return nil, Info{}, &Problem{"invalid-response", "the Responses API did not return a generated image"}
}

func providerProblem(response *http.Response, key string) *Problem {
	code := "upstream-rejected"
	switch response.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		code = "provider-unauthorized"
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		code = "operation-unavailable"
	case http.StatusTooManyRequests:
		code = "provider-rate-limited"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout, http.StatusBadGateway:
		return &Problem{"upstream-outcome-unknown", fmt.Sprintf("the image API returned HTTP %d without confirming the result", response.StatusCode)}
	}
	body, _ := ReadLimit(response.Body, 16<<10)
	var reply struct{ Error struct{ Message string } }
	_ = json.Unmarshal(body, &reply)
	return &Problem{code, fmt.Sprintf("image API HTTP %d%s", response.StatusCode, providerErrorDetail(reply.Error.Message, key))}
}

func providerErrorDetail(message, key string) string {
	if key != "" {
		message = strings.ReplaceAll(message, key, "[redacted]")
	}
	message = strings.Join(strings.Fields(message), " ")
	if chars := []rune(message); len(chars) > 240 {
		message = string(chars[:240]) + "…"
	}
	if message == "" {
		return ""
	}
	return " — " + message
}
