package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
)

type PageAsset struct {
	Path string `json:"path"`
	Data []byte `json:"base64"`
}

type PageFiles struct {
	Version string      `json:"version"`
	Entry   string      `json:"entry"`
	Files   []PageAsset `json:"files"`
}

func (r *Registry) page(id, pageName string) (packagedPlugin, string, error) {
	var empty packagedPlugin
	if !pluginID.MatchString(id) || !contributionID.MatchString(pageName) {
		return empty, "", errors.New("插件或页面标识无效")
	}
	saved, err := r.read()
	if err != nil {
		return empty, "", err
	}
	index, record, active := findPlugin(saved, id)
	if index < 0 || !record.Enabled {
		return empty, "", errors.New("插件不可用或已停用")
	}
	pkg, err := r.loadPackage(id, active.Version, record)
	if err != nil {
		return empty, "", err
	}
	for _, raw := range pkg.manifest.Contributes.Pages {
		var page struct{ ID, Entry string }
		if json.Unmarshal(raw, &page) == nil && page.ID == pageName {
			return pkg, page.Entry, nil
		}
	}
	return empty, "", errors.New("插件未声明这个页面")
}

func (r *Registry) PageFiles(id, pageName string) (PageFiles, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pkg, entry, err := r.page(id, pageName)
	if err != nil {
		return PageFiles{}, err
	}
	dir := filepath.Join(r.root, id, pkg.manifest.Version, filepath.FromSlash(path.Dir(entry)))
	root, err := os.OpenRoot(dir)
	if err != nil {
		return PageFiles{}, err
	}
	defer root.Close()
	const maxPageSize = 8 * 1024 * 1024
	bytesLeft := int64(maxPageSize)
	page := PageFiles{Version: pkg.manifest.Version, Entry: path.Base(entry), Files: []PageAsset{}}
	err = fs.WalkDir(root.FS(), ".", func(name string, record fs.DirEntry, err error) error {
		if err != nil || record.IsDir() {
			return err
		}
		if !record.Type().IsRegular() || !packageAsset(name) || len(name) > 240 {
			return errors.New("插件页面包含无效文件")
		}
		if len(page.Files) == 256 {
			return errors.New("插件页面文件超过 256 个")
		}
		file, err := root.Open(filepath.FromSlash(name))
		if err != nil {
			return err
		}
		body, err := io.ReadAll(io.LimitReader(file, bytesLeft+1))
		if err = errors.Join(err, file.Close()); err != nil {
			return err
		}
		bytesLeft -= int64(len(body))
		if bytesLeft < 0 {
			return errors.New("插件页面文件超过 8 MiB")
		}
		page.Files = append(page.Files, PageAsset{Path: name, Data: body})
		return nil
	})
	return page, err
}

func (r *Registry) PageCall(ctx context.Context, id, pageName, method string, params json.RawMessage, browser BrowserSession) (json.RawMessage, error) {
	if method == "" || len([]rune(method)) > 64 || len(params) > 3*1024*1024 || !json.Valid(params) {
		return nil, errors.New("插件页面参数必须是 JSON，且不超过 3 MiB")
	}
	r.mu.Lock()
	count := 0
	for _, operation := range r.operations[id] {
		if operation.page {
			count++
		}
	}
	if count >= 4 {
		r.mu.Unlock()
		return nil, errors.New("插件页面同时调用不能超过 4 个，请稍后重试")
	}
	pkg, _, err := r.page(id, pageName)
	if err != nil {
		r.mu.Unlock()
		return nil, err
	}
	ctx, finish := r.trackOperation(ctx, id, true)
	r.mu.Unlock()
	defer finish()
	input, err := json.Marshal(map[string]any{"page": pageName, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	var callbacks plugin.Host
	if len(pkg.manifest.BrowserSites) != 0 {
		callbacks = pageBrowser{pkg.manifest, r.root, browser}
	}
	response, err := pkg.program.Run(ctx, pluginv1.Operation_OPERATION_PAGE, input, callbacks)
	if err != nil {
		return nil, err
	}
	var payload struct{ Result json.RawMessage }
	if json.Unmarshal(response, &payload) != nil || len(payload.Result) == 0 {
		return nil, errors.New("插件页面返回值无效")
	}
	return response, nil
}
