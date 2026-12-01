package browser

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	js "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const MaxUploadBytes = 20 * 1024 * 1024

var snapshotReference = regexp.MustCompile(`^(f[0-9]+)?e[0-9]+$`)

type UploadFile struct {
	Name     string `json:"name"`
	MIMEType string `json:"mimeType"`
	Data     []byte `json:"data"`
}

func ValidRef(ref string) bool { return len(ref) <= 50 && snapshotReference.MatchString(ref) }

func ValidUploadName(name string) bool {
	return name != "" && len(utf16.Encode([]rune(name))) <= 255 && !strings.ContainsAny(name, "/\\\x00")
}

func (tab *Tab) upload(ctx context.Context, ref string, files []UploadFile) error {
	if !ValidRef(ref) || len(files) < 1 || len(files) > 10 {
		return invalidAction()
	}
	total := 0
	for i, file := range files {
		if !ValidUploadName(file.Name) || file.MIMEType == "" || len(utf16.Encode([]rune(file.MIMEType))) > 200 {
			return invalidAction()
		}
		total += len(file.Data)
		if total > MaxUploadBytes {
			return &HostError{Reason: "browser-upload-too-large", Message: "uploads are limited to 20 MiB per request"}
		}
		if file.Data == nil {
			files[i].Data = []byte{}
		}
	}
	listenCtx, stopListening := context.WithCancel(tab.ctx)
	defer stopListening()
	chooser := make(chan cdp.BackendNodeID, 1)
	node, err := runTab(ctx, tab, func(ctx context.Context, target *chromedp.Target) (cdp.BackendNodeID, error) {
		id, err := tab.node(ctx, target, ref)
		if err != nil {
			return 0, err
		}
		described, err := cdp.Call(ctx, target, dom.DescribeNode, dom.DescribeNodeParams{BackendNodeID: id})
		if err != nil {
			return 0, err
		}
		if isFileInput(described.Node) {
			return id, nil
		}
		if err := chromedp.Listen(listenCtx, func(event any) {
			if opened, ok := event.(*page.EventFileChooserOpened); ok {
				select {
				case chooser <- opened.BackendNodeID:
				default:
				}
			}
		}); err != nil {
			return 0, err
		}
		_, err = cdp.Call(ctx, target, page.SetInterceptFileChooserDialog, page.SetInterceptFileChooserDialogParams{Enabled: true})
		return 0, err
	})
	if err != nil {
		return err
	}
	if node == 0 {
		defer func() {
			cleanup, cancel := context.WithTimeout(tab.ctx, 2*time.Second)
			defer cancel()
			_, _ = runTab(cleanup, tab, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
				_, err := cdp.Call(ctx, target, page.SetInterceptFileChooserDialog, page.SetInterceptFileChooserDialogParams{Enabled: false})
				return err
			}))
		}()
		if err := tab.pointAction(ctx, "click", actionInput{Ref: ref}); err != nil {
			return err
		}
		wait, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		select {
		case node = <-chooser:
		case <-wait.Done():
			return &HostError{Reason: "browser-upload-file", Message: "the element did not open a file chooser"}
		case <-tab.ctx.Done():
			return tab.ctx.Err()
		}
	}
	data, err := json.Marshal(files)
	if err != nil {
		return err
	}
	_, err = runTab(ctx, tab, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		if _, err := tab.node(ctx, target, ref); err != nil {
			return err
		}
		resolved, err := cdp.Call(ctx, target, dom.ResolveNode, dom.ResolveNodeParams{BackendNodeID: node})
		if err != nil {
			return err
		}
		object := resolved.Object.ObjectID
		defer cdp.Call(ctx, target, js.ReleaseObject, js.ReleaseObjectParams{ObjectID: object})
		result, err := cdp.Call(ctx, target, js.CallFunctionOn, js.CallFunctionOnParams{
			ObjectID: object, ReturnByValue: new(true), Arguments: []*js.CallArgument{{Value: data}},
			FunctionDeclaration: `function (files) {
				if (!(this instanceof HTMLInputElement) || this.type !== 'file' || this.disabled ||
					this.webkitdirectory || (!this.multiple && files.length > 1)) return false;
				const selected = new DataTransfer();
				for (const {name, mimeType, data} of files) {
					const binary = atob(data);
					const bytes = new Uint8Array(binary.length);
					for (let i = 0; i < bytes.length; i++) bytes[i] = binary.charCodeAt(i);
					selected.items.add(new File([bytes], name, {type: mimeType}));
				}
				this.files = selected.files;
				this.dispatchEvent(new Event('input', {bubbles: true, composed: true}));
				this.dispatchEvent(new Event('change', {bubbles: true}));
				return true;
			}`,
		})
		if err == nil && (result.ExceptionDetails != nil || result.Result == nil || string(result.Result.Value) != "true") {
			err = &HostError{Reason: "browser-upload-file", Message: "the input cannot accept these files"}
		}
		return err
	}))
	return err
}

func isFileInput(node *cdp.Node) bool {
	if node == nil || node.NodeName != "INPUT" {
		return false
	}
	for i := 0; i+1 < len(node.Attributes); i += 2 {
		if node.Attributes[i] == "type" {
			return strings.EqualFold(node.Attributes[i+1], "file")
		}
	}
	return false
}
