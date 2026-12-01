package browser

import (
	"context"
	"encoding/json"
	"math"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	js "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

type actionInput struct {
	Ref       string
	Button    string
	Double    bool
	Modifiers []string
	Text      string
	Submit    bool
	Replace   bool
	Key       string
	Direction string
	Amount    *int
	Values    []string
	TextGone  string
	Seconds   *float64
}

func invalidAction() *HostError {
	return &HostError{Reason: "invalid-params", Message: "invalid browser action"}
}

func actionModifiers(names []string) (int64, error) {
	var mask int64
	if len(names) > 4 {
		return 0, invalidAction()
	}
	for _, name := range names {
		switch name {
		case "Alt":
			mask |= 1
		case "Control":
			mask |= 2
		case "Meta":
			mask |= 4
		case "Shift":
			mask |= 8
		default:
			return 0, invalidAction()
		}
	}
	return mask, nil
}

func (tab *Tab) perform(ctx context.Context, method string, args actionInput) error {
	if len(args.Ref) > 50 || utf8.RuneCountInString(args.Text) > 10_000 {
		return invalidAction()
	}
	switch method {
	case "click", "hover", "scroll":
		return tab.pointAction(ctx, method, args)
	case "type":
		if err := tab.focusNode(ctx, args.Ref); err != nil {
			return err
		}
		if args.Replace {
			mask := int64(2)
			if runtime.GOOS == "darwin" {
				mask = 4
			}
			if err := tab.press(ctx, "a", mask); err != nil {
				return err
			}
			if err := tab.press(ctx, "Backspace", 0); err != nil {
				return err
			}
		}
		if args.Text != "" {
			if err := tab.InsertText(ctx, args.Text); err != nil {
				return err
			}
		}
		if args.Submit {
			return tab.press(ctx, "Enter", 0)
		}
		return nil
	case "press":
		if args.Key == "" || utf8.RuneCountInString(args.Key) > 40 {
			return invalidAction()
		}
		parts := strings.Split(args.Key, "+")
		mask, err := actionModifiers(parts[:len(parts)-1])
		if err != nil {
			return err
		}
		return tab.press(ctx, parts[len(parts)-1], mask)
	case "select":
		return tab.selectValues(ctx, args.Ref, args.Values)
	case "wait":
		return tab.waitFor(ctx, args)
	}
	return invalidAction()
}

func (tab *Tab) focusNode(ctx context.Context, ref string) error {
	_, err := runTab(ctx, tab, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		id, err := tab.node(ctx, target, ref)
		if err != nil {
			return err
		}
		_, err = cdp.Call(ctx, target, dom.Focus, dom.FocusParams{BackendNodeID: id})
		return err
	}))
	return err
}

type point struct{ x, y float64 }

func (tab *Tab) pointFor(ctx context.Context, ref string) (point, error) {
	return runTab(ctx, tab, func(ctx context.Context, target *chromedp.Target) (point, error) {
		if ref == "" {
			layout, err := cdp.Call(ctx, target, page.GetLayoutMetrics, cdp.Empty{})
			if err != nil {
				return point{}, err
			}
			return point{float64(layout.CSSLayoutViewport.ClientWidth) / 2, float64(layout.CSSLayoutViewport.ClientHeight) / 2}, nil
		}
		id, err := tab.node(ctx, target, ref)
		if err != nil {
			return point{}, err
		}
		if _, err := cdp.Call(ctx, target, dom.ScrollIntoViewIfNeeded, dom.ScrollIntoViewIfNeededParams{BackendNodeID: id}); err != nil {
			return point{}, err
		}
		content, err := cdp.Call(ctx, target, dom.GetContentQuads, dom.GetContentQuadsParams{BackendNodeID: id})
		if err != nil {
			return point{}, err
		}
		if len(content.Quads) == 0 || len(content.Quads[0]) != 8 {
			return point{}, &HostError{Reason: "browser-element-hidden", Message: "the element is not visible"}
		}
		quad := content.Quads[0]
		return point{x: (quad[0] + quad[2] + quad[4] + quad[6]) / 4, y: (quad[1] + quad[3] + quad[5] + quad[7]) / 4}, nil
	})
}

func (tab *Tab) pointAction(ctx context.Context, method string, args actionInput) error {
	if args.Ref == "" && method != "scroll" {
		return invalidAction()
	}
	position, err := tab.pointFor(ctx, args.Ref)
	if err != nil {
		return err
	}
	event := UserInput{X: position.x, Y: position.y}
	switch method {
	case "hover":
		event.Kind = "move"
	case "scroll":
		amount := 100.0
		if args.Amount != nil {
			if *args.Amount < 1 || *args.Amount > 20 {
				return invalidAction()
			}
			amount *= float64(*args.Amount)
		}
		event.Kind = "wheel"
		switch args.Direction {
		case "up":
			event.DeltaY = -amount
		case "down":
			event.DeltaY = amount
		case "left":
			event.DeltaX = -amount
		case "right":
			event.DeltaX = amount
		default:
			return invalidAction()
		}
	case "click":
		return tab.clickPoint(ctx, event, args)
	}
	return tab.pointer(ctx, event)
}

func (tab *Tab) clickPoint(ctx context.Context, event UserInput, args actionInput) error {
	switch args.Button {
	case "", "left":
		event.Button, event.Buttons = 0, 1
	case "middle":
		event.Button, event.Buttons = 1, 4
	case "right":
		event.Button, event.Buttons = 2, 2
	default:
		return invalidAction()
	}
	modifiers, err := actionModifiers(args.Modifiers)
	if err != nil {
		return err
	}
	event.Modifiers = modifiers
	for count := int64(1); count <= 2; count++ {
		event.Clicks, event.Kind = count, "down"
		if err := tab.pointer(ctx, event); err != nil {
			return err
		}
		released := event
		released.Kind, released.Buttons = "up", 0
		if err := tab.pointer(ctx, released); err != nil || !args.Double {
			return err
		}
	}
	return nil
}

func (tab *Tab) selectValues(ctx context.Context, ref string, values []string) error {
	if len(values) == 0 || len(values) > 50 {
		return invalidAction()
	}
	for _, value := range values {
		if utf8.RuneCountInString(value) > 500 {
			return invalidAction()
		}
	}
	args, err := json.Marshal(values)
	if err != nil {
		return err
	}
	_, err = runTab(ctx, tab, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		id, err := tab.node(ctx, target, ref)
		if err != nil {
			return err
		}
		resolved, err := cdp.Call(ctx, target, dom.ResolveNode, dom.ResolveNodeParams{BackendNodeID: id})
		if err != nil {
			return err
		}
		object := resolved.Object.ObjectID
		defer cdp.Call(ctx, target, js.ReleaseObject, js.ReleaseObjectParams{ObjectID: object})
		result, err := cdp.Call(ctx, target, js.CallFunctionOn, js.CallFunctionOnParams{
			ObjectID: object, ReturnByValue: new(true), Arguments: []*js.CallArgument{{Value: args}},
			FunctionDeclaration: `function (values) {
				if (!(this instanceof HTMLSelectElement) || this.disabled) return false;
				const matches = values.map(value => [...this.options].find(option => !option.disabled && (option.value === value || option.label === value)));
				if (matches.some(option => !option) || !this.multiple && matches.length > 1) return false;
				for (const option of this.options) option.selected = matches.includes(option);
				this.dispatchEvent(new Event('input', { bubbles: true }));
				this.dispatchEvent(new Event('change', { bubbles: true }));
				return true;
			}`,
		})
		if err == nil && (result.ExceptionDetails != nil || result.Result == nil || string(result.Result.Value) != "true") {
			err = &HostError{Reason: "browser-select-failed", Message: "matching enabled options were not found"}
		}
		return err
	}))
	return err
}

func (tab *Tab) waitFor(ctx context.Context, args actionInput) error {
	if utf8.RuneCountInString(args.Text) > 500 || utf8.RuneCountInString(args.TextGone) > 500 {
		return invalidAction()
	}
	duration := 30 * time.Second
	if args.Seconds != nil {
		if *args.Seconds < 0 || *args.Seconds > 30 || math.IsNaN(*args.Seconds) {
			return invalidAction()
		}
		duration = time.Duration(*args.Seconds * float64(time.Second))
	}
	if args.Text == "" && args.TextGone == "" {
		if args.Seconds == nil {
			return invalidAction()
		}
		timer := time.NewTimer(duration)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-tab.ctx.Done():
			return tab.ctx.Err()
		}
	}
	_, err := runTab(ctx, tab, chromedp.PollFunction[bool](`(text, gone) => {
		const page = document.body?.innerText ?? '';
		return (!text || page.includes(text)) && (!gone || !page.includes(gone));
	}`, chromedp.WithPollingArgs(args.Text, args.TextGone), chromedp.WithPollingTimeout(max(duration, time.Millisecond))))
	return err
}
