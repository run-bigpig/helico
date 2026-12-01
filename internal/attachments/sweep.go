package attachments

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"time"
)

const (
	draftGrace = 7 * 24 * time.Hour
	freedGrace = time.Hour
)

type SweepResult struct {
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

type Usage struct {
	SweepResult
	UnusedFiles int   `json:"unusedFiles"`
	UnusedBytes int64 `json:"unusedBytes"`
}

type referenceStore interface {
	VisitAttachmentTexts(context.Context, func(string)) error
	AttachmentConversationIDs(context.Context) (map[string]struct{}, error)
}

type sweepCandidate struct {
	name    string
	bytes   int64
	touched time.Time
	paste   bool
}

func (s *Store) Usage(ctx context.Context, db referenceStore) (Usage, error) {
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	root, err := os.OpenRoot(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return Usage{}, nil
	}
	if err != nil {
		return Usage{}, err
	}
	defer root.Close()
	usage, _, err := s.sweepCandidates(ctx, root, db, nil)
	return usage, err
}

// Sweep with a nil selection uses the draft grace period and includes orphaned pasted text.
// Automatic sweeps provide the set of images mentioned by the task or conversation just removed.
func (s *Store) Sweep(ctx context.Context, db referenceStore, only map[string]struct{}) (SweepResult, error) {
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	root, err := os.OpenRoot(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return SweepResult{}, nil
	}
	if err != nil {
		return SweepResult{}, err
	}
	defer root.Close()
	_, unused, err := s.sweepCandidates(ctx, root, db, only)
	var removed SweepResult
	if err != nil || len(unused) == 0 {
		return removed, err
	}
	lock, err := s.lockFiles(ctx)
	if err != nil {
		return removed, err
	}
	defer lock.Close()
	for _, file := range unused {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		// Another process may have removed this file or stored the attachment again.
		info, err := root.Lstat(file.name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, err
		}
		if !info.ModTime().Equal(file.touched) || file.paste && !info.IsDir() || !file.paste && !info.Mode().IsRegular() {
			continue
		}
		if file.paste {
			err = root.RemoveAll(file.name)
		} else {
			err = root.Remove(file.name)
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, err
		}
		removed.Files++
		removed.Bytes += file.bytes
	}
	return removed, nil
}

func (s *Store) sweepCandidates(ctx context.Context, root *os.Root, db referenceStore, only map[string]struct{}) (Usage, []sweepCandidate, error) {
	var usage Usage
	grace := draftGrace
	if only != nil {
		grace = freedGrace
	}
	deadline := time.Now().Add(-grace)
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return usage, nil, err
	}
	var older []sweepCandidate
	unreferenced := make(map[string]struct{})
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return usage, nil, err
		}
		name := entry.Name()
		if !entry.Type().IsRegular() || !ID.MatchString(name) {
			continue
		}
		if _, included := only[name]; only != nil && !included {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return usage, nil, err
		}
		usage.Files++
		usage.Bytes += info.Size()
		if !info.ModTime().After(deadline) {
			unreferenced[name] = struct{}{}
			older = append(older, sweepCandidate{name: name, bytes: info.Size(), touched: info.ModTime()})
		}
	}
	if len(unreferenced) != 0 {
		err := db.VisitAttachmentTexts(ctx, func(value string) {
			if len(unreferenced) == 0 {
				return
			}
			for _, id := range imageMention.FindAllString(value, -1) {
				delete(unreferenced, id)
			}
		})
		if err != nil {
			return usage, nil, err
		}
		if len(unreferenced) != 0 {
			err = s.visitSessionMentions(ctx, "", func(id string) { delete(unreferenced, id) })
			if err != nil {
				return usage, nil, err
			}
		}
	}
	var unused []sweepCandidate
	for _, file := range older {
		if _, found := unreferenced[file.name]; found {
			unused = append(unused, file)
		}
	}
	if only == nil {
		pastes, err := orphanedPastes(ctx, root, db, deadline)
		if err != nil {
			return usage, nil, err
		}
		unused = append(unused, pastes...)
	}
	usage.UnusedFiles = len(unused)
	for _, file := range unused {
		usage.UnusedBytes += file.bytes
	}
	return usage, unused, nil
}

func orphanedPastes(ctx context.Context, root *os.Root, db referenceStore, deadline time.Time) ([]sweepCandidate, error) {
	info, err := root.Lstat("pasted")
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(root.FS(), "pasted")
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	live, err := db.AttachmentConversationIDs(ctx)
	if err != nil {
		return nil, err
	}
	var unused []sweepCandidate
	for _, entry := range entries {
		if _, found := live[entry.Name()]; found || !entry.IsDir() {
			continue
		}
		folder := path.Join("pasted", entry.Name())
		// Use the same stat operation as Sweep's recheck. On Windows the directory
		// enumeration can still hold an earlier write time for a new directory.
		info, err := root.Lstat(folder)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			continue
		}
		var bytes int64
		var newest time.Time
		err = walkAttachmentFiles(ctx, root.FS(), folder, func(_ string, entry fs.DirEntry) error {
			info, err := entry.Info()
			if err == nil {
				bytes += info.Size()
				if info.ModTime().After(newest) {
					newest = info.ModTime()
				}
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		if !newest.After(deadline) {
			unused = append(unused, sweepCandidate{name: folder, bytes: bytes, touched: info.ModTime(), paste: true})
		}
	}
	return unused, nil
}

func walkAttachmentFiles(ctx context.Context, filesystem fs.FS, folder string, visit func(string, fs.DirEntry) error) error {
	return fs.WalkDir(filesystem, folder, func(name string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			if err := visit(name, entry); !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	})
}
