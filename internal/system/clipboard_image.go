package system

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"time"

	"helico/internal/attachments"
)

func (f *Files) ReadClipboardImage(ctx context.Context) (string, error) {
	if fileWindow(ctx) == nil {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return readClipboardImage(ctx)
}

func (f *Files) WriteClipboardImage(ctx context.Context, encoded string) (bool, error) {
	if fileWindow(ctx) == nil || len(encoded) > base64.StdEncoding.EncodedLen(attachments.MaxBytes) {
		return false, nil
	}
	png, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG\r\n\x1a\n")) {
		return false, errors.New("invalid clipboard PNG")
	}
	if len(png) > attachments.MaxBytes {
		return false, nil
	}
	return writeClipboardImage(ctx, png)
}
