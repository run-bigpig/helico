package attachments

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"

	"helico/internal/protocol"
)

func inspect(data []byte) (image.Config, string, []byte, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 1 || config.Height < 1 {
		return config, "", nil, protocol.Reject("attachment-not-image", "only readable PNG, JPEG, GIF and WebP images are accepted")
	}
	if config.Width > 16_384 || config.Height > 16_384 || int64(config.Width)*int64(config.Height) > 40_000_000 {
		return config, "", nil, protocol.Reject("attachment-too-many-pixels", fmt.Sprintf("%d×%d is larger than an image may be", config.Width, config.Height))
	}
	switch format {
	case "png":
		data = stripPNG(data)
	case "jpeg":
		format = "jpg"
		data = stripJPEG(data)
	case "gif", "webp":
	default:
		data = nil
	}
	if data == nil {
		return config, "", nil, protocol.Reject("attachment-not-image", "image data is incomplete or invalid")
	}
	return config, format, data, nil
}

func stripPNG(data []byte) []byte {
	output := append(make([]byte, 0, len(data)), data[:8]...)
	for offset := 8; offset <= len(data)-12; {
		length := binary.BigEndian.Uint32(data[offset : offset+4])
		if uint64(length) > uint64(len(data)-offset-12) {
			return nil
		}
		end := offset + 12 + int(length)
		tag := string(data[offset+4 : offset+8])
		switch tag {
		case "iTXt", "tEXt", "zTXt", "eXIf":
		default:
			output = append(output, data[offset:end]...)
		}
		if tag == "IEND" {
			return output
		}
		offset = end
	}
	return nil
}

func stripJPEG(data []byte) []byte {
	output := append(make([]byte, 0, len(data)), data[:2]...)
	for offset := 2; offset <= len(data)-2; {
		if data[offset] != 0xff {
			return nil
		}
		marker := data[offset+1]
		switch {
		case marker == 0xff:
			offset++
			continue
		case marker == 0x01 || marker >= 0xd0 && marker <= 0xd7:
			output = append(output, data[offset:offset+2]...)
			offset += 2
			continue
		case marker == 0xd9:
			return append(output, data[offset:offset+2]...)
		}
		if offset > len(data)-4 {
			return nil
		}
		length := int(binary.BigEndian.Uint16(data[offset+2 : offset+4]))
		end := offset + 2 + length
		if length < 2 || end > len(data) {
			return nil
		}
		switch marker {
		case 0xda:
			return append(output, data[offset:]...)
		case 0xe1, 0xed, 0xfe:
		default:
			output = append(output, data[offset:end]...)
		}
		offset = end
	}
	return nil
}
