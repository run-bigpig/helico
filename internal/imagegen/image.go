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
	"net"
	"net/http"
	"net/url"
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
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Height > MaxPixels || config.Width > MaxPixels/config.Height {
		return Info{}, &Problem{"invalid-image", "expected a PNG, JPEG or WebP within the image pixel limit"}
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return Info{}, &Problem{"invalid-image", "the image is incomplete or invalid"}
	}
	return Info{"image/" + format, config.Width, config.Height}, nil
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

func EditBody(prompt string, inputs [][]byte, model, format string) (io.Reader, string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	field := "image"
	if model != "" {
		field = "image[]"
		if err := writer.WriteField("model", model); err != nil {
			return nil, "", err
		}
		if err := writer.WriteField("n", "1"); err != nil {
			return nil, "", err
		}
	}
	if format != "" {
		if err := writer.WriteField("output_format", format); err != nil {
			return nil, "", err
		}
	}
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
		part, err := writer.CreateFormFile(field, name)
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

var providerHTTP = &http.Client{CheckRedirect: rejectRedirect}
var publicImageTransport = &http.Transport{DialContext: dialPublicImage}
var publicImageHTTP = &http.Client{Transport: publicImageTransport, CheckRedirect: rejectRedirect}

func rejectRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (p Provider) Run(ctx context.Context, prompt string, inputs [][]byte, format string) ([]byte, Info, error) {
	var body io.Reader
	contentType := "application/json"
	operation := "generations"
	if len(inputs) == 0 {
		fields := map[string]any{"model": p.Model, "prompt": prompt, "n": 1}
		if format != "" {
			fields["output_format"] = format
		}
		bodyJSON, err := json.Marshal(fields)
		if err != nil {
			return nil, Info{}, err
		}
		body = bytes.NewReader(bodyJSON)
	} else {
		operation = "edits"
		var err error
		body, contentType, err = EditBody(prompt, inputs, p.Model, format)
		if err != nil {
			return nil, Info{}, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.Base, "/")+"/images/"+operation, body)
	if err != nil {
		return nil, Info{}, &Problem{"invalid-provider", "invalid image API address"}
	}
	for name, value := range p.Headers {
		request.Header.Set(name, value)
	}
	request.Header.Set("Authorization", "Bearer "+p.Key)
	request.Header.Set("Content-Type", contentType)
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
		Data []struct {
			Base64 string `json:"b64_json"`
			URL    string `json:"url"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &result) != nil || len(result.Data) == 0 {
		return nil, Info{}, &Problem{"invalid-response", "the image API did not return an image"}
	}
	entry := result.Data[0]
	var data []byte
	if entry.Base64 != "" {
		if len(entry.Base64) > base64.StdEncoding.EncodedLen(MaxBytes) {
			return nil, Info{}, &Problem{"image-too-large", "the provider image exceeds the byte limit"}
		}
		data, err = base64.StdEncoding.DecodeString(entry.Base64)
		if err != nil {
			return nil, Info{}, &Problem{"invalid-response", "the image API returned invalid base64"}
		}
	} else {
		data, err = fetchImage(ctx, request.URL, entry.URL)
		if err != nil {
			return nil, Info{}, err
		}
	}
	if len(data) > MaxBytes {
		return nil, Info{}, &Problem{"image-too-large", "the provider image exceeds the byte limit"}
	}
	info, err := Inspect(data)
	return data, info, err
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
	message := strings.Join(strings.Fields(strings.ReplaceAll(reply.Error.Message, key, "[redacted]")), " ")
	if chars := []rune(message); len(chars) > 240 {
		message = string(chars[:240]) + "…"
	}
	if message != "" {
		message = " — " + message
	}
	return &Problem{code, fmt.Sprintf("image API HTTP %d%s", response.StatusCode, message)}
}

func fetchImage(ctx context.Context, origin *url.URL, address string) ([]byte, error) {
	failed := &Problem{"image-download-failed", "the provider returned an unavailable or invalid image download URL"}
	link, err := url.Parse(address)
	if err != nil || address == "" || link.User != nil {
		return nil, failed
	}
	link = origin.ResolveReference(link)
	sameOrigin := strings.EqualFold(origin.Host, link.Host) && origin.Scheme == link.Scheme
	client := publicImageHTTP
	switch {
	case sameOrigin:
		client = providerHTTP
	case link.Scheme != "https":
		return nil, failed
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, link.String(), nil)
	if err != nil {
		return nil, failed
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, failed
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, failed
	}
	data, err := ReadLimit(response.Body, MaxBytes)
	if _, ok := errors.AsType[*Problem](err); ok {
		return nil, err
	}
	if err != nil {
		return nil, failed
	}
	return data, nil
}

func dialPublicImage(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{}
	for _, ip := range ips {
		if !ip.IP.IsGlobalUnicast() || ip.IP.IsPrivate() || ip.IP.IsLoopback() ||
			(ip.IP.To4() != nil && ip.IP.To4()[0] == 100 && ip.IP.To4()[1]&0xc0 == 64) {
			continue
		}
		if connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port)); err == nil {
			return connection, nil
		}
	}
	return nil, errors.New("no reachable public image download address")
}
