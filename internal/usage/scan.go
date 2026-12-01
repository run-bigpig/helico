// Package usage scans Agent usage history and prices token counts.
package usage

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"helico/internal/store"
)

const maxUsageTranscriptLine = 32 << 20

type usageCheckpoint struct {
	Size     int64            `json:"size"`
	MTime    float64          `json:"mtime"`
	FileID   string           `json:"fileId"`
	Offset   int64            `json:"offset"`
	Head     string           `json:"head"`
	Boundary string           `json:"boundary"`
	State    usageParserState `json:"state"`
	Skipping bool             `json:"skipping"`
}

// Scan reads one usage file. An unchanged file returns a result without a checkpoint.
func Scan(ctx context.Context, request Request) (Result, error) {
	var result Result
	agent, path := request.Agent, request.Path
	if !filepath.IsAbs(path) || agent != "codex" && agent != "claude" && agent != "opencode" {
		return result, errors.New("invalid usage scan source")
	}
	file, err := os.Open(path)
	if err != nil {
		return result, err
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return result, err
	}
	if !before.Mode().IsRegular() {
		return result, errors.New("usage transcript is not a regular file")
	}
	if agent == "opencode" {
		return scanOpenCodeUsage(ctx, path, file, before, request.Previous)
	}
	checkpoint := usageCheckpoint{FileID: usageFileID(file, before), Size: before.Size(), MTime: usageFileMTime(before)}
	var previous usageCheckpoint
	sameFile := len(request.Previous) != 0 && json.Unmarshal(request.Previous, &previous) == nil &&
		checkpoint.FileID != "" && previous.FileID == checkpoint.FileID
	compressed := strings.HasSuffix(path, ".zst")
	if sameFile && checkpoint.Size == previous.Size && checkpoint.MTime == previous.MTime {
		return result, nil
	}
	resume := sameFile && !compressed && previous.Offset >= 0 && checkpoint.Size >= previous.Offset &&
		previous.Head == usageFileDigest(file, 0, min(4096, previous.Offset)) &&
		previous.Boundary == usageFileDigest(file, max(0, previous.Offset-4096), min(4096, previous.Offset))
	if resume {
		checkpoint.Offset, checkpoint.State, checkpoint.Skipping = previous.Offset, previous.State, previous.Skipping
	}
	var input io.Reader = io.NewSectionReader(file, checkpoint.Offset, checkpoint.Size-checkpoint.Offset)
	if compressed {
		decoder, err := zstd.NewReader(input, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20))
		if err != nil {
			return result, err
		}
		defer decoder.Close()
		input = decoder
	}
	events, err := readUsageTranscript(ctx, input, agent, &checkpoint)
	if err != nil {
		return result, err
	}
	after, err := os.Stat(path)
	if err != nil {
		return result, err
	}
	if !os.SameFile(before, after) || after.Size() < before.Size() || after.Size() == before.Size() && !after.ModTime().Equal(before.ModTime()) {
		return result, errors.New("usage transcript changed while reading")
	}
	if compressed {
		checkpoint.Offset = before.Size()
	} else {
		checkpoint.Head = usageFileDigest(file, 0, min(4096, checkpoint.Offset))
		checkpoint.Boundary = usageFileDigest(file, max(0, checkpoint.Offset-4096), min(4096, checkpoint.Offset))
	}
	raw, err := json.Marshal(checkpoint)
	return Result{Events: events, Reset: !resume, Checkpoint: raw}, err
}

func usageFileMTime(info fs.FileInfo) float64 {
	return float64(info.ModTime().UnixNano()) / float64(time.Millisecond)
}

func usageFileDigest(file *os.File, start, length int64) string {
	buffer := make([]byte, length)
	n, err := file.ReadAt(buffer, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	return Fingerprint([]byte(base64.StdEncoding.EncodeToString(buffer[:n])))
}

func readUsageTranscript(ctx context.Context, input io.Reader, agent string, checkpoint *usageCheckpoint) ([]store.UsageEvent, error) {
	reader := bufio.NewReaderSize(input, 64<<10)
	parse := parseCodexUsageLine
	if agent == "claude" {
		parse = parseClaudeUsageLine
	}
	events := []store.UsageEvent{}
	var pending []byte
	for ctx.Err() == nil {
		line, err := reader.ReadSlice('\n')
		switch {
		case errors.Is(err, io.EOF):
			if checkpoint.Skipping || len(pending)+len(line) > maxUsageTranscriptLine {
				checkpoint.Skipping = true
				checkpoint.Offset += int64(len(pending) + len(line))
			}
			return events, nil
		case errors.Is(err, bufio.ErrBufferFull):
			if !checkpoint.Skipping && len(pending)+len(line) <= maxUsageTranscriptLine {
				pending = append(pending, line...)
			} else {
				checkpoint.Skipping = true
				checkpoint.Offset += int64(len(pending) + len(line))
				pending = nil
			}
		case err == nil:
			if !checkpoint.Skipping && len(pending)+len(line)-1 <= maxUsageTranscriptLine {
				raw := line[:len(line)-1]
				if len(pending) != 0 {
					raw = append(pending, raw...)
				}
				if event := parse(raw, &checkpoint.State); event != nil {
					events = append(events, *event)
				}
			}
			checkpoint.Offset += int64(len(pending) + len(line))
			checkpoint.Skipping, pending = false, nil
		default:
			return nil, err
		}
	}
	return nil, ctx.Err()
}
