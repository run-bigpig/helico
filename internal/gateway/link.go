package gateway

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/flynn/noise"
	"golang.org/x/crypto/blake2s"
)

const (
	MobileVersion    = 1
	chunkBytes       = 60 * 1024
	chunkHeaderBytes = 5
	maxFrameBytes    = 8 * 1024 * 1024
	frameTimeout     = 30 * time.Second
	handshakeTimeout = 10 * time.Second
)

type opening struct {
	Helico  string `json:"helico"`
	Version int    `json:"v"`
	Mode    string `json:"mode"`
	Pairing string `json:"pairing,omitempty"`
}

func (o opening) valid() bool {
	return o.Helico == "mobile" && o.Version == MobileVersion &&
		(o.Mode == "connect" || o.Mode == "pair") && len(o.Pairing) <= 100
}

type Hello struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	App      string `json:"app"`
}

func PrivateKey(encoded string) (noise.DHKey, error) {
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return noise.DHKey{}, err
	}
	key, err := ecdh.X25519().NewPrivateKey(data)
	if err != nil {
		return noise.DHKey{}, err
	}
	return noise.DHKey{Private: data, Public: key.PublicKey().Bytes()}, nil
}

func DeviceID(key []byte) string {
	digest := blake2s.Sum256(key)
	return hex.EncodeToString(digest[:10])
}

func confirmationCode(binding []byte) string {
	data := append(append([]byte(nil), binding...), "helico-pair-code"...)
	digest := blake2s.Sum256(data)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(digest[:4])%1_000_000)
}

func mobileHandshake(o opening, key noise.DHKey, psk []byte, initiator bool) (*noise.HandshakeState, error) {
	placement := 0
	if o.Mode == "pair" && len(psk) != 32 {
		return nil, errors.New("pairing needs a 32-byte secret")
	}
	if o.Mode == "pair" {
		placement = 3
	}
	return noise.NewHandshakeState(noise.Config{
		CipherSuite:           noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashBLAKE2s),
		Pattern:               noise.HandshakeXX,
		Initiator:             initiator,
		Prologue:              fmt.Appendf(nil, "helico-mobile/%d/%s/%s", o.Version, o.Mode, o.Pairing),
		StaticKeypair:         key,
		PresharedKey:          psk,
		PresharedKeyPlacement: placement,
	})
}

type mobileLink struct {
	socket  *websocket.Conn
	send    *noise.CipherState
	receive *noise.CipherState
	writeMu sync.Mutex
	sent    uint64
	read    uint64
}

func readBinary(ctx context.Context, socket *websocket.Conn) ([]byte, error) {
	kind, data, err := socket.Read(ctx)
	if err == nil && kind != websocket.MessageBinary {
		err = errors.New("expected a binary mobile message")
	}
	return data, err
}

func (link *mobileLink) writeJSON(ctx context.Context, value any) error {
	frame, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return link.writeFrame(ctx, frame)
}

func (link *mobileLink) writeFrame(ctx context.Context, frame []byte) error {
	if len(frame) > maxFrameBytes {
		return errors.New("mobile frame is too large")
	}
	link.writeMu.Lock()
	defer link.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, frameTimeout)
	defer cancel()
	for {
		if link.sent > 1<<32-1 {
			return errors.New("mobile link sequence exhausted")
		}
		size := min(len(frame), chunkBytes)
		chunk := make([]byte, chunkHeaderBytes+size)
		if size == len(frame) {
			chunk[0] = 1
		}
		binary.BigEndian.PutUint32(chunk[1:chunkHeaderBytes], uint32(link.sent))
		copy(chunk[chunkHeaderBytes:], frame[:size])
		ciphertext, err := link.send.Encrypt(nil, nil, chunk)
		if err != nil {
			return err
		}
		if err := link.socket.Write(ctx, websocket.MessageBinary, ciphertext); err != nil {
			return err
		}
		link.sent++
		frame = frame[size:]
		if len(frame) == 0 {
			return nil
		}
	}
}

func (link *mobileLink) readFrame(ctx context.Context) ([]byte, error) {
	data, err := readBinary(ctx, link.socket)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, frameTimeout)
	defer cancel()
	var frame []byte
	for {
		if len(data) < chunkHeaderBytes+16 || len(data) > noise.MaxMsgLen {
			return nil, errors.New("invalid mobile chunk length")
		}
		chunk, err := link.receive.Decrypt(nil, nil, data)
		if err != nil {
			return nil, err
		}
		if uint64(binary.BigEndian.Uint32(chunk[1:chunkHeaderBytes])) != link.read {
			return nil, errors.New("mobile chunk arrived out of order")
		}
		link.read++
		if len(frame)+len(chunk)-chunkHeaderBytes > maxFrameBytes {
			return nil, errors.New("mobile frame is too large")
		}
		frame = append(frame, chunk[chunkHeaderBytes:]...)
		if chunk[0]&1 != 0 {
			if !utf8.Valid(frame) {
				return nil, errors.New("mobile frame is not UTF-8")
			}
			return frame, nil
		}
		data, err = readBinary(ctx, link.socket)
		if err != nil {
			return nil, err
		}
	}
}
