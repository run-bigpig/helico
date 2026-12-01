package core

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"strings"

	"helico/internal/protocol"
)

type zcodeWireAssembler struct {
	parts map[string]*zcodeWireParts
	size  int
}

type zcodeWireParts struct {
	count, size int
	checksum    string
	data        map[int][]byte
}

func (a *zcodeWireAssembler) read(raw json.RawMessage) json.RawMessage {
	var envelope struct {
		Kind, LogicalFrameID, DataBase64 string
		FragmentIndex, FragmentCount     int
		Checksum                         struct{ Algorithm, Value string }
		Frame                            json.RawMessage
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return nil
	}
	if envelope.Kind == "complete" {
		return envelope.Frame
	}
	id, index, count := envelope.LogicalFrameID, envelope.FragmentIndex, envelope.FragmentCount
	if envelope.Kind != "fragment" || id == "" || count <= 0 || index < 0 || index >= count {
		return nil
	}
	piece, err := base64.StdEncoding.DecodeString(envelope.DataBase64)
	if err != nil || len(piece) == 0 {
		a.drop(id)
		return nil
	}
	if a.parts == nil {
		a.parts = make(map[string]*zcodeWireParts)
	}
	parts := a.parts[id]
	if parts == nil {
		parts = &zcodeWireParts{count: count, data: make(map[int][]byte)}
		a.parts[id] = parts
	}
	if parts.count != count {
		a.drop(id)
		return nil
	}
	if envelope.Checksum.Algorithm == "crc32" {
		parts.checksum = envelope.Checksum.Value
	}
	change := len(piece) - len(parts.data[index])
	if a.size+change > protocol.MaxCoreFrame {
		a.drop(id)
		return nil
	}
	parts.size += change
	a.size += change
	parts.data[index] = piece
	if len(parts.data) != parts.count {
		return nil
	}
	a.drop(id)
	joined := make([]byte, 0, parts.size)
	for index := range parts.count {
		joined = append(joined, parts.data[index]...)
	}
	if !json.Valid(joined) || parts.checksum != "" && !strings.EqualFold(parts.checksum, fmt.Sprintf("%08x", crc32.ChecksumIEEE(joined))) {
		return nil
	}
	return joined
}

func (a *zcodeWireAssembler) drop(id string) {
	if parts := a.parts[id]; parts != nil {
		a.size -= parts.size
		delete(a.parts, id)
	}
}
