package core

import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"

	"helico/internal/protocol"
)

type historyProtoField struct {
	number protowire.Number
	bytes  []byte
	value  uint64
	kind   protowire.Type
}

type historyProto []historyProtoField

type historyProtoReader struct{ err error }

func (r *historyProtoReader) decode(data []byte) historyProto {
	if r.err != nil {
		return nil
	}
	var fields historyProto
	for len(data) != 0 {
		number, kind, tag := protowire.ConsumeTag(data)
		if tag < 0 {
			r.err = protowire.ParseError(tag)
			return nil
		}
		field := historyProtoField{number: number, kind: kind}
		data = data[tag:]
		var size int
		switch kind {
		case protowire.VarintType:
			field.value, size = protowire.ConsumeVarint(data)
		case protowire.BytesType:
			field.bytes, size = protowire.ConsumeBytes(data)
		case protowire.Fixed64Type:
			size = 8
		case protowire.Fixed32Type:
			size = 4
		default:
			r.err = fmt.Errorf("unsupported transcript protobuf wire type %d", kind)
			return nil
		}
		if size < 0 {
			r.err = protowire.ParseError(size)
			return nil
		}
		if size > len(data) || len(fields) >= 1_000_000 {
			r.err = fmt.Errorf("invalid transcript protobuf field %d", number)
			return nil
		}
		if kind == protowire.Fixed32Type || kind == protowire.Fixed64Type {
			field.bytes = data[:size]
		}
		fields = append(fields, field)
		data = data[size:]
	}
	return fields
}

func (p historyProto) bytes(number protowire.Number) []byte {
	for _, field := range p {
		if field.number == number && field.bytes != nil {
			return field.bytes
		}
	}
	return nil
}

func (p historyProto) repeated(number protowire.Number) [][]byte {
	var values [][]byte
	for _, field := range p {
		if field.number == number && field.bytes != nil {
			values = append(values, field.bytes)
		}
	}
	return values
}

func (p historyProto) text(number protowire.Number) string {
	return strings.ToValidUTF8(string(p.bytes(number)), "�")
}

func (p historyProto) integer(number protowire.Number, fallback int64) int64 {
	for _, field := range p {
		if field.number == number && field.kind == protowire.VarintType && field.value < 1<<53 {
			return int64(field.value)
		}
	}
	return fallback
}

func (p historyProto) preview() map[string]any {
	value := map[string]any{}
	for index, field := range p {
		if index >= 50 {
			value["truncated"] = true
			break
		}
		key := strconv.Itoa(int(field.number)) + ":" + strconv.Itoa(index)
		if field.kind == protowire.VarintType {
			value[key] = field.value
		} else if !utf8.Valid(field.bytes) || strings.IndexFunc(string(field.bytes), func(r rune) bool {
			return r < 9 || r >= 14 && r < 32 || r == utf8.RuneError
		}) >= 0 {
			value[key] = map[string]string{"hex": hex.EncodeToString(field.bytes[:min(len(field.bytes), 2048)])}
		} else {
			value[key] = protocol.ClipText(string(field.bytes), 20_000)
		}
	}
	return value
}
