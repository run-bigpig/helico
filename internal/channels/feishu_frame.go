package channels

import (
	"errors"

	"google.golang.org/protobuf/encoding/protowire"
)

type feishuHeader struct{ key, value string }

type feishuFrame struct {
	seqID, logID          uint64
	service, method       int32
	headers               []feishuHeader
	encoding, payloadType *string
	payload               []byte
	logIDNew              *string
}

func (f feishuFrame) header(key string) string {
	for _, field := range f.headers {
		if field.key == key {
			return field.value
		}
	}
	return ""
}

func readFeishuFrame(data []byte) (feishuFrame, error) {
	var f feishuFrame
	for len(data) > 0 {
		number, wire, n := protowire.ConsumeTag(data)
		if n < 0 {
			return f, protowire.ParseError(n)
		}
		data = data[n:]
		switch {
		case wire == protowire.VarintType && number >= 1 && number <= 4:
			value, size := protowire.ConsumeVarint(data)
			n = size
			switch number {
			case 1:
				f.seqID = value
			case 2:
				f.logID = value
			case 3:
				f.service = int32(value)
			case 4:
				f.method = int32(value)
			}
		case wire == protowire.BytesType && number >= 5 && number <= 9:
			dataField, size := protowire.ConsumeBytes(data)
			if size < 0 {
				return f, protowire.ParseError(size)
			}
			n = size
			switch number {
			case 5:
				header, err := readFeishuHeader(dataField)
				if err != nil {
					return f, err
				}
				f.headers = append(f.headers, header)
			case 6:
				text := string(dataField)
				f.encoding = &text
			case 7:
				text := string(dataField)
				f.payloadType = &text
			case 8:
				f.payload = dataField
			case 9:
				text := string(dataField)
				f.logIDNew = &text
			}
		default:
			n = protowire.ConsumeFieldValue(number, wire, data)
		}
		if n < 0 {
			return f, protowire.ParseError(n)
		}
		data = data[n:]
	}
	return f, nil
}

func readFeishuHeader(data []byte) (feishuHeader, error) {
	var header feishuHeader
	for len(data) > 0 {
		number, wire, n := protowire.ConsumeTag(data)
		if n < 0 {
			return header, protowire.ParseError(n)
		}
		data = data[n:]
		if wire == protowire.BytesType && (number == 1 || number == 2) {
			field, size := protowire.ConsumeString(data)
			n = size
			if number == 1 {
				header.key = field
			} else {
				header.value = field
			}
		} else {
			n = protowire.ConsumeFieldValue(number, wire, data)
		}
		if n < 0 {
			return header, protowire.ParseError(n)
		}
		data = data[n:]
	}
	if header.key == "" {
		return header, errors.New("Feishu frame header has no name")
	}
	return header, nil
}

func (f feishuFrame) encode() []byte {
	var out []byte
	for i, number := range []uint64{f.seqID, f.logID, uint64(int64(f.service)), uint64(int64(f.method))} {
		out = protowire.AppendVarint(protowire.AppendTag(out, protowire.Number(i+1), protowire.VarintType), number)
	}
	for _, header := range f.headers {
		data := protowire.AppendString([]byte{10}, header.key)
		data = protowire.AppendString(append(data, 18), header.value)
		out = protowire.AppendBytes(append(out, 42), data)
	}
	if f.encoding != nil {
		out = protowire.AppendString(append(out, 50), *f.encoding)
	}
	if f.payloadType != nil {
		out = protowire.AppendString(append(out, 58), *f.payloadType)
	}
	if f.payload != nil {
		out = protowire.AppendBytes(append(out, 66), f.payload)
	}
	if f.logIDNew != nil {
		out = protowire.AppendString(append(out, 74), *f.logIDNew)
	}
	return out
}
