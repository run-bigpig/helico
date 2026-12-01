package daemon

import (
	"strings"
	"unicode/utf8"
)

type outputChunk struct {
	text  string
	chars int64
}

type outputBuffer struct {
	limit  int64
	end    int64
	size   int64
	chunks []outputChunk
}

func utf16Length(text string) int64 {
	var length int64
	for _, r := range text {
		length++
		if r > 0xffff {
			length++
		}
	}
	return length
}

func trimUTF16(text string, chars int64) (string, int64) {
	if chars <= 0 {
		return text, 0
	}
	var dropped int64
	for start, r := range text {
		if dropped >= chars {
			return text[start:], dropped
		}
		dropped++
		if r > 0xffff {
			dropped++
		}
	}
	return "", dropped
}

func (b *outputBuffer) append(text string) int64 {
	offset := b.end
	length := utf16Length(text)
	b.end += length
	b.size += length
	b.chunks = append(b.chunks, outputChunk{text, length})
	for b.size > b.limit {
		excess := b.size - b.limit
		first := &b.chunks[0]
		if first.chars <= excess {
			b.size -= first.chars
			*first = outputChunk{}
			b.chunks = b.chunks[1:]
		} else {
			suffix, dropped := trimUTF16(first.text, excess)
			first.text = strings.Clone(suffix)
			first.chars -= dropped
			b.size -= dropped
		}
	}
	return offset
}

func (b *outputBuffer) snapshot() (string, int64, int64) {
	var out strings.Builder
	for _, chunk := range b.chunks {
		out.WriteString(chunk.text)
	}
	return out.String(), b.end - b.size, b.end
}

// streamWriter preserves UTF-8 characters split across reads from pipes or a PTY.
type streamWriter struct {
	tail []byte
	emit func(string)
}

func (w *streamWriter) Write(data []byte) (int, error) {
	input := data
	if len(w.tail) > 0 {
		input = append(w.tail, data...)
	}
	var text strings.Builder
	for len(input) > 0 && utf8.FullRune(input) {
		r, size := utf8.DecodeRune(input)
		text.WriteRune(r)
		input = input[size:]
	}
	w.tail = append(w.tail[:0], input...)
	if text.Len() > 0 {
		w.emit(text.String())
	}
	return len(data), nil
}

func (w *streamWriter) flush() {
	if len(w.tail) != 0 {
		w.emit(string(utf8.RuneError))
		w.tail = nil
	}
}
