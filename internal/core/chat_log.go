package core

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func (s *Server) chatLog(conversationID, stageID string) string {
	return filepath.Join(s.dataHome, "sessions", conversationID, "stages", stageID+".jsonl")
}

func readChatLog(path string, chat *chatDriver) (int64, error) {
	var offset int64
	err := visitChatLog(path, func(record chatRecord) {
		chat.apply(record)
		if record.Dir == "in" && record.End != nil {
			offset = max(offset, *record.End)
		}
	})
	return offset, err
}

func visitChatLog(path string, visit func(chatRecord)) error {
	return visitChatLogWhile(path, func(record chatRecord) bool {
		visit(record)
		return true
	})
}

func visitChatLogWhile(path string, visit func(chatRecord) bool) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var record chatRecord
		if json.Unmarshal(line, &record) == nil && !visit(record) {
			return nil
		}
	}
}

func trimTornChatRecord(path string) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0600)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	end, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	buf := make([]byte, 4096)
	for next := end; next > 0; {
		size := min(int64(len(buf)), next)
		next -= size
		if _, err := file.ReadAt(buf[:size], next); err != nil {
			return err
		}
		if index := bytes.LastIndexByte(buf[:size], '\n'); index != -1 {
			if complete := next + int64(index) + 1; complete != end {
				return file.Truncate(complete)
			}
			return nil
		}
	}
	return file.Truncate(0)
}

func appendChatRecords(path string, records []chatRecord) error {
	if len(records) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	for _, record := range records {
		if err := encoder.Encode(record); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(buffer.Bytes())
	return errors.Join(err, file.Close())
}
