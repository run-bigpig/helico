package imagegen

import (
	"bytes"
	"encoding/base64"
	"image/jpeg"
	"image/png"
	"regexp"
	"strings"

	"github.com/HugoSmits86/nativewebp"
)

// Some Responses gateways return the generated image inside a Markdown image in output_text.
var markdownImage = regexp.MustCompile(`!\[[^\]\r\n]*\]\(data:image/`)

func inlineImage(text string) string {
	address := strings.TrimSpace(text)
	if !strings.HasPrefix(address, "data:image/") {
		match := markdownImage.FindStringIndex(address)
		if match == nil {
			return ""
		}
		var closed bool
		address, _, closed = strings.Cut(address[match[1]:], ")")
		if !closed {
			return ""
		}
	}
	_, encoded, _ := strings.Cut(address, ";base64,")
	return encoded
}

func outputImage(encoded, format string) ([]byte, Info, error) {
	tooLarge := &Problem{"image-too-large", "the generated image exceeds the byte limit"}
	if len(encoded) > base64.StdEncoding.EncodedLen(MaxBytes) {
		return nil, Info{}, tooLarge
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, Info{}, &Problem{"invalid-response", "the image API returned invalid base64"}
	}
	if len(data) > MaxBytes {
		return nil, Info{}, tooLarge
	}
	pixels, info, err := decodeImage(data)
	if err != nil {
		return nil, Info{}, err
	}
	if format == "" {
		format = "png"
	}
	mime := "image/" + format
	if info.MIME == mime {
		return data, info, nil
	}
	var out bytes.Buffer
	switch format {
	case "png":
		err = png.Encode(&out, pixels)
	case "jpeg":
		err = jpeg.Encode(&out, pixels, &jpeg.Options{Quality: 90})
	case "webp":
		err = nativewebp.Encode(&out, pixels, nil)
	default:
		return nil, Info{}, &Problem{"invalid-output", "unsupported output image format"}
	}
	if err != nil {
		return nil, Info{}, &Problem{"invalid-output", "could not encode the generated image as " + format}
	}
	if out.Len() > MaxBytes {
		return nil, Info{}, tooLarge
	}
	info.MIME = mime
	return out.Bytes(), info, nil
}
