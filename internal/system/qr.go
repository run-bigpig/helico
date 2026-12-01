package system

import "github.com/skip2/go-qrcode"

type QR struct{}

func (QR) QRModules(text string) ([][]bool, error) {
	code, err := qrcode.New(text, qrcode.Medium)
	if err != nil {
		return nil, err
	}
	// The renderer draws the same four-module quiet zone around each code.
	code.DisableBorder = true
	return code.Bitmap(), nil
}
