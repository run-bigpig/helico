package pets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"helico/internal/privatejson"
)

func (l *Library) refresh() {
	if l.repository == "" && l.directory == "" {
		return
	}
	l.mu.Lock()
	if l.ctx.Err() != nil {
		l.mu.Unlock()
		return
	}
	if l.refreshing != nil {
		done := l.refreshing
		l.mu.Unlock()
		<-done
		return
	}
	l.refreshing = make(chan struct{})
	l.work.Add(1)
	l.mu.Unlock()
	defer l.work.Done()

	ctx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
	defer cancel()
	address := "https://raw.githubusercontent.com/" + l.repository + "/main/catalog-v2.json"
	data, err := l.fetch(ctx, "catalog.json", address, maxCatalog, nil)
	catalog, decodeErr := parseCatalog(data, l.repository, l.directory != "")
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil && decodeErr == nil && ctx.Err() == nil {
		if err := privatejson.Write(filepath.Join(l.root.Name(), "catalog.json"), catalog); err == nil {
			l.catalog = catalog
			l.publish()
		}
	}
	close(l.refreshing)
	l.refreshing = nil
}

func (l *Library) install(ctx context.Context, entry catalogEntry, op *download) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var previous time.Time
	progress := func(received int) {
		l.mu.Lock()
		defer l.mu.Unlock()
		op.progress.Received = received
		if now := time.Now(); now.Sub(previous) >= 100*time.Millisecond {
			previous = now
			l.publish()
		}
	}
	data, err := l.fetch(ctx, entry.ID+"-"+entry.Version+".zip", entry.URL, entry.Size, progress)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m, files, err := unpack(data, entry)
	if err != nil {
		return err
	}
	return l.installPackage(ctx, m, files)
}

func (l *Library) fetch(ctx context.Context, name, url string, limit int, progress func(int)) ([]byte, error) {
	if l.directory != "" {
		root, err := os.OpenRoot(l.directory)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		data, err := readFile(root, name, int64(limit))
		if err == nil && progress != nil {
			progress(len(data))
		}
		return data, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "helico")
	response, err := l.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	if response.ContentLength > int64(limit) {
		return nil, errors.New("pet download is too large")
	}
	if progress == nil {
		return readLimited(response.Body, int64(limit))
	}
	return readDownload(ctx, response.Body, limit, progress)
}

func readDownload(ctx context.Context, source io.Reader, limit int, progress func(int)) ([]byte, error) {
	var data bytes.Buffer
	block := make([]byte, 32<<10)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := source.Read(block)
		if data.Len()+n > limit {
			return nil, errors.New("pet download is too large")
		}
		if n != 0 {
			_, _ = data.Write(block[:n])
			progress(data.Len())
		}
		if errors.Is(err, io.EOF) {
			return data.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
	}
}
