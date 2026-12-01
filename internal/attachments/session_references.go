package attachments

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

var imageMention = regexp.MustCompile(strings.Trim(ID.String(), "^$"))

func (s *Store) VisitConversationMentions(ctx context.Context, id string, visit func(string)) error {
	if !fs.ValidPath(id) || id == "." || filepath.Base(id) != id {
		return errors.New("invalid conversation directory")
	}
	return s.visitSessionMentions(ctx, id, visit)
}

func (s *Store) visitSessionMentions(ctx context.Context, id string, visit func(string)) error {
	root, err := os.OpenRoot(filepath.Join(filepath.Dir(s.path), "sessions"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	if id != "" {
		return visitConversationLogs(ctx, root, id, visit)
	}
	conversations, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, conversation := range conversations {
		if conversation.IsDir() {
			if err := visitConversationLogs(ctx, root, conversation.Name(), visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func visitConversationLogs(ctx context.Context, root *os.Root, conversation string, visit func(string)) error {
	info, err := root.Lstat(conversation)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	for _, folder := range []string{"stages", "wire", "handoffs"} {
		dir := path.Join(conversation, folder)
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
			continue
		}
		if err != nil {
			return err
		}
		err = walkAttachmentFiles(ctx, root.FS(), dir, func(name string, _ fs.DirEntry) error {
			file, err := root.Open(name)
			if err != nil {
				return err
			}
			defer file.Close()
			return readAttachmentMentions(ctx, file, visit)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func readAttachmentMentions(ctx context.Context, file io.Reader, visit func(string)) error {
	// Keep one possible partial ID across reads. A wire log can contain very large lines.
	const overlap = len("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.webp") - 1
	var buffer [32*1024 + overlap]byte
	retained := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		read, err := file.Read(buffer[retained : retained+32*1024])
		current := buffer[:retained+read]
		for _, match := range imageMention.FindAll(current, -1) {
			visit(string(match))
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		retained = copy(buffer[:], current[max(0, len(current)-overlap):])
	}
}
