package browser

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"helico/internal/protocol"
)

type snapshotRefs struct {
	loader cdp.LoaderID
	page   int
	nodes  map[string]cdp.BackendNodeID
	used   map[cdp.BackendNodeID]string
}

func mainLoader(ctx context.Context, target *chromedp.Target) (cdp.LoaderID, error) {
	tree, err := cdp.Call(ctx, target, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return "", err
	}
	return tree.FrameTree.Frame.LoaderID, nil
}

func (refs *snapshotRefs) forDocument(loader cdp.LoaderID) {
	if refs.nodes == nil || refs.loader != loader {
		if refs.nodes != nil {
			refs.page++
		}
		refs.loader = loader
		refs.nodes = make(map[string]cdp.BackendNodeID)
		refs.used = make(map[cdp.BackendNodeID]string)
	}
}

func (refs *snapshotRefs) remember(node cdp.BackendNodeID) string {
	if ref := refs.used[node]; ref != "" {
		return ref
	}
	ref := "e" + strconv.Itoa(len(refs.nodes)+1)
	if refs.page != 0 {
		ref = "f" + strconv.Itoa(refs.page) + ref
	}
	refs.nodes[ref], refs.used[node] = node, ref
	return ref
}

func (tab *Tab) node(ctx context.Context, target *chromedp.Target, ref string) (cdp.BackendNodeID, error) {
	loader, err := mainLoader(ctx, target)
	if err != nil {
		return 0, err
	}
	if node := tab.refs.nodes[ref]; loader == tab.refs.loader && node != 0 {
		return node, nil
	}
	return 0, &HostError{Reason: "browser-ref-not-found", Message: fmt.Sprintf("找不到 ref %s：页面可能变了，先重新 browser_snapshot", ref)}
}

func (tab *Tab) snapshotText(ctx context.Context) (string, error) {
	return runTab(ctx, tab, func(ctx context.Context, target *chromedp.Target) (string, error) {
		loader, err := mainLoader(ctx, target)
		if err != nil {
			return "", err
		}
		snapshot, err := cdp.Call(ctx, target, accessibility.GetFullAXTree, accessibility.GetFullAXTreeParams{})
		if err != nil {
			return "", err
		}
		tab.refs.forDocument(loader)
		return tab.formatSnapshot(snapshot), nil
	})
}

func (tab *Tab) formatSnapshot(snapshot accessibility.GetFullAXTreeResult) string {
	var result strings.Builder
	for _, node := range snapshot.Nodes {
		if node == nil || node.Ignored {
			continue
		}
		role, name := accessibleString(node.Role), accessibleString(node.Name)
		if role == "" || role == "InlineTextBox" || role == "generic" && name == "" {
			continue
		}
		result.WriteString("- " + role)
		if name != "" {
			fmt.Fprintf(&result, " %q", protocol.ClipText(name, 500))
		}
		if value := accessibleString(node.Value); value != "" {
			fmt.Fprintf(&result, ": %q", protocol.ClipText(value, 500))
		}
		if node.BackendDOMNodeID > 0 && role != "RootWebArea" && role != "StaticText" && len(tab.refs.nodes) < 10_000 {
			fmt.Fprintf(&result, " [ref=%s]", tab.refs.remember(node.BackendDOMNodeID))
		}
		result.WriteByte('\n')
		if result.Len() > 28_000 {
			break
		}
	}
	return strings.TrimSuffix(result.String(), "\n")
}
