package windows

import (
	"fmt"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type popupPointerTracker struct {
	timer      *time.Timer
	epoch      uint64
	previous   application.Point
	positioned bool
}

func (p *RequestPopup) trackPointer() {
	if p.placement == nil || !p.placement.geometry.Island {
		return
	}
	p.pointer.positioned = false
	if p.pointer.timer == nil {
		p.schedulePointer(p.pointer.epoch)
	}
}

func (p *RequestPopup) stopPointer() {
	p.pointer.epoch++
	if p.pointer.timer != nil {
		p.pointer.timer.Stop()
		p.pointer.timer = nil
	}
}

func (p *RequestPopup) pollPointer(epoch uint64) {
	if epoch != p.pointer.epoch {
		return
	}
	if p.window == nil || p.placement == nil || !p.placement.geometry.Island {
		p.pointer.timer = nil
		return
	}
	if point, ok := popupCursorPosition(); ok {
		window := p.window.Bounds()
		relative := application.Point{X: point.X - window.X, Y: point.Y - window.Y}
		if !p.pointer.positioned || relative != p.pointer.previous {
			p.pointer.positioned, p.pointer.previous = true, relative
			// AppKit ignores pointer events with clicks. Forward enter/leave to the
			// actual card, whose size can be smaller than its transparent window.
			p.window.ExecJS(fmt.Sprintf(`(() => {
				const card = document.querySelector('.request-popup-frame > .island')
				if (!card) return
				const inside = card.contains(document.elementFromPoint(%d, %d))
				if (inside === (card.dataset.nativePointerInside === 'true')) return
				card.dataset.nativePointerInside = String(inside)
				card.dispatchEvent(new MouseEvent(inside ? 'mouseenter' : 'mouseleave'))
			})()`, relative.X, relative.Y))
		}
	}
	p.schedulePointer(epoch)
}

func (p *RequestPopup) schedulePointer(epoch uint64) {
	app := application.Get()
	p.pointer.timer = time.AfterFunc(40*time.Millisecond, func() {
		if app.Context().Err() == nil {
			application.InvokeAsync(func() { p.pollPointer(epoch) })
		}
	})
}
