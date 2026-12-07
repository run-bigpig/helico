package windows

import (
	"context"
	"encoding/json"
	"log"
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"helico/internal/privatejson"
	"helico/internal/protocol"
)

const (
	desktopPetName  = "desktop-pet"
	petDisplayEvent = "helico:desktop-pet-display"
	petStateEvent   = "helico:desktop-pet-state"
	petGestureEvent = "helico:desktop-pet-gesture"
	petGazeEvent    = "helico:desktop-pet-gaze"
	petMaskSize     = 64
	petBubbleTail   = 8
)

type DesktopPetActivity struct {
	Mood     string            `json:"mood"`
	Signal   string            `json:"signal"`
	Title    string            `json:"title"`
	Revision string            `json:"revision"`
	Target   *DesktopPetTarget `json:"target"`
}

type DesktopPetPreferences struct {
	Enabled bool   `json:"enabled"`
	Style   string `json:"style"`
	Size    int    `json:"size"`
	Level   string `json:"level"`
}

type DesktopPetState struct {
	Activity    DesktopPetActivity    `json:"activity"`
	Preferences DesktopPetPreferences `json:"preferences"`
	Paused      bool                  `json:"paused"`
	Gaze        *PetGaze              `json:"gaze"`
	Bubble      *PetBubbleLayout      `json:"bubble"`
}

type PetBubbleLayout struct {
	X       int  `json:"x"`
	Y       int  `json:"y"`
	Width   int  `json:"width"`
	Height  int  `json:"height"`
	TailX   int  `json:"tailX"`
	Below   bool `json:"below"`
	SpriteX int  `json:"spriteX"`
	SpriteY int  `json:"spriteY"`
}

type DesktopPetTarget struct {
	Kind           string `json:"kind"`
	ID             string `json:"id"`
	ConversationID string `json:"conversationId,omitempty"`
}

type PetHitRun struct {
	Y    int `json:"y"`
	From int `json:"from"`
	To   int `json:"to"`
}

type PetTravelArea struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Left   int `json:"left"`
	Top    int `json:"top"`
	Right  int `json:"right"`
	Bottom int `json:"bottom"`
}

type PetTravelPoint struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Offset float64 `json:"offset"`
}

type petPosition struct {
	Screen string  `json:"screen"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
}

type PetGaze struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type petDrag struct {
	cursor   application.Point
	grab     application.Point
	moved    bool
	bubble   bool
	activity DesktopPetActivity
}

type petMotion struct {
	start    time.Time
	duration time.Duration
	points   []PetTravelPoint
}

// DesktopPet owns the window and its timers on the Wails application thread.
type DesktopPet struct {
	startupTimer                                     *time.Timer
	pauseItems                                       []*application.MenuItem
	app                                              *application.App
	main, window                                     *application.WebviewWindow
	reveal                                           func(json.RawMessage)
	positionPath                                     string
	position                                         petPosition
	positionDirty                                    bool
	screen                                           application.Screen
	bounds                                           application.Rect
	windowBounds                                     application.Rect
	bubble                                           PetBubbleLayout
	size, foot                                       int
	mask                                             []PetHitRun
	maskWidth, maskHeight                            int
	drag                                             *petDrag
	gaze                                             *PetGaze
	lastClick                                        time.Time
	lastClickAt                                      application.Point
	motion                                           *petMotion
	stopMotion, stopDisplays                         chan struct{}
	hidden, sleeping, locked, ready, paused, closing bool
	activity                                         DesktopPetActivity
	preferences                                      DesktopPetPreferences
	openEnglish, openChinese                         *application.MenuItem
}

func NewDesktopPet(home string, reveal func(json.RawMessage)) *DesktopPet {
	p := &DesktopPet{reveal: reveal, positionPath: filepath.Join(home, "desktop-pet-position.json")}
	_ = json.Unmarshal(privatejson.Read(p.positionPath), &p.position)
	return p
}

func BindDesktopPet(app *application.App, p *DesktopPet) {
	p.app = app
	if runtime.GOOS != "windows" {
		return
	}
	p.openEnglish = p.bindMenu("desktop-pet-en", "Pause movement", "Hide until reopened", "Open Helico")
	p.openChinese = p.bindMenu("desktop-pet-zh", "暂停活动", "暂时隐藏", "打开袖蝶")
	app.Window.OnCreate(func(created application.Window) {
		main, ok := created.(*application.WebviewWindow)
		if !ok || main.Name() != "main" {
			return
		}
		p.main = main
		main.RegisterHook(events.Common.WindowClosing, func(*application.WindowEvent) {
			application.InvokeSync(func() {
				p.closing = true
				p.close()
			})
		})
	})
	app.Event.OnApplicationEvent(events.Common.SystemWillSleep, func(*application.ApplicationEvent) {
		application.InvokeSync(func() { p.suspend(true, p.locked) })
	})
	app.Event.OnApplicationEvent(events.Common.SystemDidWake, func(*application.ApplicationEvent) {
		application.InvokeSync(func() { p.suspend(false, p.locked) })
	})
}

func (p *DesktopPet) bindMenu(name, pauseLabel, hideLabel, openLabel string) *application.MenuItem {
	menu := p.app.ContextMenu.New()
	open := menu.Add(openLabel)
	open.OnClick(func(*application.Context) { application.InvokeSync(p.openTarget) })
	menu.AddSeparator()
	pause := menu.AddCheckbox(pauseLabel, false)
	p.pauseItems = append(p.pauseItems, pause)
	pause.OnClick(func(*application.Context) {
		application.InvokeSync(func() {
			if p.ready && !p.hidden {
				p.setPaused(!p.paused)
			}
		})
	})
	menu.Add(hideLabel).OnClick(func(*application.Context) {
		application.InvokeSync(func() {
			if p.ready {
				p.hidden = true
				p.hide()
			}
		})
	})
	p.app.ContextMenu.Add(name, menu)
	return open
}

func (p *DesktopPet) setPaused(paused bool) {
	p.paused = paused
	for _, item := range p.pauseItems {
		item.SetChecked(paused)
	}
	if paused {
		p.cancelMotion()
		p.setGaze(nil)
	}
	p.sendState()
}

func (p *DesktopPet) SetPreferences(ctx context.Context, preferences DesktopPetPreferences) string {
	if runtime.GOOS != "windows" || !mainCaller(ctx) || preferences.Size < 60 || preferences.Size > 192 ||
		len(preferences.Style) == 0 || len(preferences.Style) > 64 {
		return "inactive"
	}
	switch preferences.Level {
	case "off", "quiet", "medium", "lively":
	default:
		return "inactive"
	}
	return application.InvokeSyncWithResult(func() string {
		if p.closing {
			return "inactive"
		}
		enabled := p.preferences.Enabled
		preferences.Enabled = preferences.Enabled && preferences.Level != "off"
		p.preferences = preferences
		if enabled != preferences.Enabled {
			p.hidden = false
			p.setPaused(false)
			if preferences.Enabled {
				p.open()
			} else {
				p.close()
			}
		} else {
			p.sendState()
		}
		return p.display()
	})
}

func (p *DesktopPet) Show(ctx context.Context) string {
	if runtime.GOOS != "windows" || !mainCaller(ctx) {
		return "inactive"
	}
	return application.InvokeSyncWithResult(func() string {
		if p.preferences.Enabled && !p.closing {
			p.hidden = false
			p.open()
			p.show()
		}
		return p.display()
	})
}

func (p *DesktopPet) SetActivity(ctx context.Context, activity DesktopPetActivity) {
	if runtime.GOOS != "windows" || !mainCaller(ctx) {
		return
	}
	switch activity.Mood {
	case "idle", "running", "waiting", "review", "failed":
	default:
		return
	}
	if target := activity.Target; target != nil && ((target.Kind != "task" && target.Kind != "conversation") || target.ID == "" || len(target.ID) > 256) {
		return
	}
	if target := activity.Target; target != nil && target.ConversationID != "" && (target.Kind != "task" || len(target.ConversationID) > 256) {
		return
	}
	if activity.Signal == "" {
		switch activity.Mood {
		case "waiting":
			activity.Signal = "approval"
		default:
			activity.Signal = activity.Mood
		}
	}
	if expected := desktopPetSignalMood[activity.Signal]; expected != activity.Mood || len(activity.Title) > 2048 || len(activity.Revision) > 512 {
		return
	}
	activity.Title = strings.Join(strings.Fields(activity.Title), " ")
	application.InvokeSync(func() {
		p.activity = activity
		if activity.Mood != "idle" {
			p.cancelMotion()
		}
		p.updateActivityMenu()
		p.placeWindow()
		if p.ready && !p.applyMask() {
			p.fail()
			return
		}
		p.sendState()
	})
}

var desktopPetSignalMood = map[string]string{
	"idle": "idle", "running": "running", "approval": "waiting", "question": "waiting",
	"reply": "review", "review": "review", "failed": "failed",
}

func (p *DesktopPet) updateActivityMenu() {
	en, zh := "Open Helico", "打开袖蝶"
	if p.activity.Target != nil {
		switch p.activity.Signal {
		case "approval":
			en, zh = "Review approval", "查看待确认操作"
		case "question":
			en, zh = "Answer question", "查看待回复问题"
		case "reply":
			en, zh = "Read reply", "查看新回复"
		case "review":
			en, zh = "Review result", "查看待验收结果"
		case "failed":
			en, zh = "View error", "查看失败原因"
		case "running":
			en, zh = "View running work", "查看运行中的 Agent"
		}
		runes := []rune(p.activity.Title)
		if len(runes) > 48 {
			runes = append(runes[:48], '…')
		}
		if len(runes) > 0 {
			title := strings.ReplaceAll(string(runes), "&", "&&")
			en, zh = en+" · "+title, zh+" · "+title
		}
	}
	p.openEnglish.SetLabel(en)
	p.openChinese.SetLabel(zh)
}

func (p *DesktopPet) State(ctx context.Context) *DesktopPetState {
	var state *DesktopPetState
	p.fromPet(ctx, func() { state = new(p.snapshot()) })
	return state
}

// Present supplies both the first drawable frame and subsequent pose/size changes.
func (p *DesktopPet) Present(ctx context.Context, size, foot int, mask []PetHitRun) {
	if size < 60 || size > 192 || foot < 1 || foot > size || len(mask) == 0 || len(mask) > petMaskSize*petMaskSize/2 {
		return
	}
	for _, run := range mask {
		if run.Y < 0 || run.Y >= petMaskSize || run.From < 0 || run.From >= run.To || run.To > petMaskSize {
			return
		}
	}
	p.fromPet(ctx, func() {
		if p.size != size || p.foot != foot || !p.ready {
			p.stopTravel()
			if p.drag != nil {
				p.drag = nil
				p.emit(petGestureEvent, "released")
			}
			p.rememberPosition()
			p.size, p.foot = size, foot
			p.restorePosition()
		}
		p.mask = mask
		p.maskWidth, p.maskHeight = 0, 0
		if !p.applyMask() {
			p.fail()
			return
		}
		if !p.ready {
			p.ready = true
			p.stopStartupTimer()
			p.show()
		}
	})
}

func (p *DesktopPet) Area(ctx context.Context) *PetTravelArea {
	var area *PetTravelArea
	p.fromPet(ctx, func() {
		if p.canRoam() {
			limits := p.limits(&p.screen)
			area = &PetTravelArea{
				X: p.bounds.X, Y: p.bounds.Y, Left: limits.X, Top: limits.Y,
				Right: limits.X + limits.Width, Bottom: limits.Y + limits.Height,
			}
		}
	})
	return area
}

func (p *DesktopPet) Move(ctx context.Context, points []PetTravelPoint, duration int) bool {
	if len(points) < 2 || len(points) > 64 || duration < 100 || duration > 5000 {
		return false
	}
	started := false
	p.fromPet(ctx, func() {
		p.updateGaze()
		if !p.canRoam() || (p.activity.Mood != "" && p.activity.Mood != "idle") || p.gaze != nil ||
			points[0].Offset != 0 || points[len(points)-1].Offset != 1 {
			return
		}
		limits := p.limits(&p.screen)
		last := -1.0
		for _, at := range points {
			if math.IsNaN(at.X) || math.IsNaN(at.Y) || math.IsNaN(at.Offset) || at.Offset <= last || at.Offset > 1 ||
				at.X < float64(limits.X) || at.X > float64(limits.X+limits.Width) ||
				at.Y < float64(limits.Y) || at.Y > float64(limits.Y+limits.Height) {
				return
			}
			last = at.Offset
		}
		if math.Abs(points[0].X-float64(p.bounds.X)) > 1 || math.Abs(points[0].Y-float64(p.bounds.Y)) > 1 {
			return
		}
		p.motion = &petMotion{start: time.Now(), duration: time.Duration(duration) * time.Millisecond, points: points}
		p.startTravel()
		started = true
	})
	return started
}

func (p *DesktopPet) Stop(ctx context.Context) {
	p.fromPet(ctx, p.cancelMotion)
}

func (p *DesktopPet) cancelMotion() {
	if p.motion != nil {
		p.motion = nil
		p.rememberPosition()
	}
}

func (p *DesktopPet) grab(x, y int) {
	if !p.ready || p.hidden || p.suspended() || p.drag != nil {
		return
	}
	bubble := p.bubble.Width > 0 && x >= p.bubble.X && x < p.bubble.X+p.bubble.Width &&
		y >= p.bubble.Y && y < p.bubble.Y+p.bubble.Height
	x, y = x-p.bubble.SpriteX, y-p.bubble.SpriteY
	if !bubble && (x < 0 || y < 0 || x >= p.size || y >= p.size) {
		return
	}
	cursor, _, valid := desktopPetPointer()
	if !valid {
		return
	}
	p.cancelMotion()
	p.drag = &petDrag{cursor: cursor, grab: application.Point{X: x, Y: y}, activity: p.activity, bubble: bubble}
	p.emit(petGestureEvent, "held")
	p.startTravel()
}

func (p *DesktopPet) fromPet(ctx context.Context, run func()) {
	if caller := callingWindow(ctx); caller != nil && caller.Name() == desktopPetName {
		application.InvokeSync(func() {
			if caller == p.window {
				run()
			}
		})
	}
}

func (p *DesktopPet) display() string {
	switch {
	case p.hidden:
		return "hidden"
	case p.ready:
		return "visible"
	case p.window != nil:
		return "loading"
	default:
		return "inactive"
	}
}

func (p *DesktopPet) tellMain() {
	if p.main != nil && !p.closing {
		p.main.DispatchWailsEvent(&application.CustomEvent{Name: petDisplayEvent, Data: p.display()})
	}
}

func (p *DesktopPet) emit(name string, data any) {
	if p.window != nil && p.ready {
		p.window.DispatchWailsEvent(&application.CustomEvent{Name: name, Data: data})
	}
}

func (p *DesktopPet) snapshot() DesktopPetState {
	activity := p.activity
	if activity.Mood == "" {
		activity.Mood, activity.Signal = "idle", "idle"
	}
	state := DesktopPetState{
		Activity: activity, Preferences: p.preferences,
		Paused: p.paused || p.hidden || p.suspended(),
		Gaze:   p.gaze,
	}
	if p.bubble.Width > 0 {
		state.Bubble = new(p.bubble)
	}
	return state
}

func (p *DesktopPet) sendState() {
	p.emit(petStateEvent, p.snapshot())
}

func (p *DesktopPet) openTarget() {
	var raw json.RawMessage
	if p.activity.Target != nil {
		raw, _ = json.Marshal(p.activity.Target)
	}
	p.reveal(raw)
}

func (p *DesktopPet) open() {
	if p.window != nil || p.app.Screen.GetPrimary() == nil {
		return
	}
	p.size = p.preferences.Size
	p.foot = p.size
	p.bounds = p.positionBounds()
	p.windowBounds, p.bubble = p.bounds, PetBubbleLayout{}
	window := newDesktopPetWindow(application.WebviewWindowOptions{
		Name: desktopPetName, Title: protocol.DesktopName + " Pet", URL: "about:blank",
		X: p.bounds.X, Y: p.bounds.Y, Width: p.size, Height: p.size,
		InitialPosition: application.WindowXY, Hidden: true, Frameless: true,
		DisableResize: true, BackgroundType: application.BackgroundTypeTransparent,
		AlwaysOnTop: true, DefaultContextMenuDisabled: true, ZoomControlEnabled: false,
		Windows: application.WindowsWindow{
			HiddenOnTaskbar:                   true,
			DisableFramelessWindowDecorations: true,
			WebView2CompositionHosting:        true,
		},
	})
	p.window = window
	window.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
		application.InvokeSync(func() {
			if p.window == window {
				p.windowClosed()
				p.tellMain()
			}
		})
	})
	if !prepareDesktopPetWindow(window) {
		p.fail()
		return
	}
	window.SetURL("/#desktop-pet")
	if !p.suspended() {
		showDesktopPetWindow(window)
	}
	p.startupTimer = time.AfterFunc(20*time.Second, func() {
		if p.app.Context().Err() == nil {
			application.InvokeSync(func() {
				if p.window == window && !p.ready {
					p.fail()
				}
			})
		}
	})
}

func (p *DesktopPet) show() {
	if !p.ready || p.hidden || p.suspended() {
		return
	}
	p.placeWindow()
	if !p.applyMask() {
		p.fail()
		return
	}
	if !p.window.IsVisible() {
		showDesktopPetWindow(p.window)
	}
	p.watchDisplays()
	p.updateGaze()
	p.sendState()
	p.tellMain()
}

func (p *DesktopPet) hide() {
	p.stopTravel()
	p.stopDisplayWatch()
	p.setGaze(nil)
	p.lastClick = time.Time{}
	if p.drag != nil {
		p.drag = nil
		p.emit(petGestureEvent, "released")
	}
	p.rememberPosition()
	if p.window != nil && p.window.IsVisible() {
		p.window.Hide()
	}
	p.sendState()
	p.tellMain()
}

func (p *DesktopPet) suspended() bool { return p.sleeping || p.locked }

func (p *DesktopPet) suspend(sleeping, locked bool) {
	wasSuspended := p.suspended()
	p.sleeping, p.locked = sleeping, locked
	if wasSuspended == p.suspended() {
		return
	}
	if p.suspended() {
		p.hide()
	} else if p.ready {
		p.restorePosition()
		p.show()
	} else if p.window != nil {
		showDesktopPetWindow(p.window)
	}
}

func (p *DesktopPet) stopStartupTimer() {
	if p.startupTimer != nil {
		p.startupTimer.Stop()
		p.startupTimer = nil
	}
}

func (p *DesktopPet) windowClosed() {
	p.stopStartupTimer()
	p.stopTravel()
	p.stopDisplayWatch()
	p.drag = nil
	p.gaze = nil
	p.lastClick = time.Time{}
	p.window, p.ready, p.mask = nil, false, nil
}

func (p *DesktopPet) close() {
	window := p.window
	p.rememberPosition()
	p.windowClosed()
	if window != nil {
		window.Close()
	}
	p.tellMain()
}

func (p *DesktopPet) fail() {
	log.Print("Desktop pet window unavailable; using the in-app pet")
	p.close()
}

func (p *DesktopPet) canRoam() bool {
	return p.ready && !p.hidden && !p.suspended() && !p.paused && p.drag == nil
}

func (p *DesktopPet) limits(screen *application.Screen) application.Rect {
	area := screen.WorkArea
	const margin = 6
	return application.Rect{
		X: area.X + margin, Y: area.Y + margin,
		Width: max(0, area.Width-p.size-margin*2), Height: max(0, area.Height-p.size-margin*2),
	}
}

func (p *DesktopPet) positionBounds() application.Rect {
	screen := p.app.Screen.GetPrimary()
	for _, candidate := range p.app.Screen.GetAll() {
		if p.position.Screen == candidate.Name || p.position.Screen == candidate.ID {
			screen = candidate
			break
		}
	}
	if screen != nil {
		p.screen = *screen
	}
	limits := p.limits(&p.screen)
	// Keep the first perch clear of the taskbar corner and other desktop status widgets.
	x, y := limits.X+max(0, limits.Width-18), limits.Y+max(0, limits.Height-p.size)
	if p.position.Screen != "" {
		area := p.screen.WorkArea
		x = area.X + int(math.Round(float64(area.Width)*max(0, min(1, p.position.X)))) - p.size/2
		y = area.Y + int(math.Round(float64(area.Height)*max(0, min(1, p.position.Y)))) - p.foot
	}
	return application.Rect{
		X:     max(limits.X, min(limits.X+limits.Width, x)),
		Y:     max(limits.Y, min(limits.Y+limits.Height, y)),
		Width: p.size, Height: p.size,
	}
}

func (p *DesktopPet) restorePosition() {
	p.bounds = p.positionBounds()
	if p.placeWindow() {
		p.sendState()
	}
}

// The sprite keeps its desktop position as the speech bubble appears and disappears.
func desktopPetBubble(sprite, workArea application.Rect) (application.Rect, PetBubbleLayout) {
	const width, height, margin = 224, 54, 6
	if workArea.Width < 136 || workArea.Height < height+petBubbleTail+2*margin {
		return sprite, PetBubbleLayout{}
	}
	bodyWidth := min(width, workArea.Width-2*margin)
	center := sprite.X + sprite.Width/2
	x := max(workArea.X+margin, min(center-bodyWidth/2, workArea.X+workArea.Width-bodyWidth-margin))
	y := sprite.Y - height - petBubbleTail
	below := y < workArea.Y+margin
	if below {
		y = min(sprite.Y+sprite.Height+petBubbleTail, workArea.Y+workArea.Height-height-margin)
	}
	top, bottom := min(sprite.Y, y), max(sprite.Y+sprite.Height, y+height)
	left := min(sprite.X, x)
	bounds := application.Rect{X: left, Y: top, Width: max(sprite.X+sprite.Width, x+bodyWidth) - left, Height: bottom - top}
	return bounds, PetBubbleLayout{
		X: x - left, Y: y - top, Width: bodyWidth, Height: height, Below: below,
		TailX: max(16, min(center-x, bodyWidth-16)), SpriteX: sprite.X - left, SpriteY: sprite.Y - top,
	}
}

func (p *DesktopPet) placeWindow() bool {
	if p.window == nil {
		return false
	}
	bounds, bubble := p.bounds, PetBubbleLayout{}
	if p.activity.Signal != "" && p.activity.Signal != "idle" && !(p.drag != nil && p.drag.moved && !p.drag.bubble) {
		bounds, bubble = desktopPetBubble(p.bounds, p.screen.WorkArea)
	}
	changed := p.bubble != bubble
	p.bubble = bubble
	if changed || p.windowBounds.Width != bounds.Width || p.windowBounds.Height != bounds.Height {
		p.window.SetBounds(bounds)
		p.maskWidth, p.maskHeight = 0, 0
	} else if p.windowBounds.X != bounds.X || p.windowBounds.Y != bounds.Y {
		p.window.SetPosition(bounds.X, bounds.Y)
	}
	p.windowBounds = bounds
	return changed
}

func (p *DesktopPet) rememberPosition() {
	if !p.ready {
		return
	}
	area := p.screen.WorkArea
	screenName := p.screen.Name
	if screenName == "" {
		screenName = p.screen.ID
	}
	position := petPosition{
		Screen: screenName,
		X:      float64(p.bounds.X+p.size/2-area.X) / float64(max(1, area.Width)),
		Y:      float64(p.bounds.Y+p.foot-area.Y) / float64(max(1, area.Height)),
	}
	if p.position == position && !p.positionDirty {
		return
	}
	p.position = position
	err := privatejson.Write(p.positionPath, position)
	p.positionDirty = err != nil
	if err != nil {
		log.Printf("Save desktop pet position: %v", err)
	}
}

func (p *DesktopPet) applyMask() bool {
	width, height := desktopPetNativeSize(p.window)
	if width == p.maskWidth && height == p.maskHeight && width > 0 && height > 0 {
		return true
	}
	if !setDesktopPetMask(p.window, width, height, p.windowBounds, p.size, p.bubble, p.mask) {
		return false
	}
	p.maskWidth, p.maskHeight = width, height
	return true
}

func (p *DesktopPet) watchDisplays() {
	if p.stopDisplays != nil {
		return
	}
	stop := make(chan struct{})
	p.stopDisplays = stop
	nextDisplayCheck := time.Time{}
	p.tick(125*time.Millisecond, stop, func() {
		p.updateGaze()
		now := time.Now()
		if now.Before(nextDisplayCheck) {
			return
		}
		nextDisplayCheck = now.Add(time.Second)
		screen := p.app.Screen.GetByID(p.screen.ID)
		if screen == nil || p.screen != *screen {
			p.motion, p.drag = nil, nil
			p.emit(petGestureEvent, "released")
			p.restorePosition()
		}
		if !p.applyMask() {
			p.fail()
		}
	})
}

func (p *DesktopPet) updateGaze() {
	if !p.canRoam() {
		p.setGaze(nil)
		return
	}
	cursor, _, valid := desktopPetPointer()
	if !valid {
		p.setGaze(nil)
		return
	}
	p.setGaze(desktopPetGaze(p.bounds, application.PhysicalToDipPoint(cursor), p.gaze != nil))
}

func desktopPetGaze(bounds application.Rect, pointer application.Point, following bool) *PetGaze {
	reach := float64(max(bounds.Width, bounds.Height))
	if reach <= 0 {
		return nil
	}
	x := float64(pointer.X-bounds.X) - float64(bounds.Width)*.5
	y := float64(bounds.Y-pointer.Y) + float64(bounds.Height)*.43
	radius := max(112, reach*1.65)
	if following {
		radius *= 1.12
	}
	if math.Hypot(x, y) > radius {
		return nil
	}
	return &PetGaze{
		X: math.Round(math.Tanh(x/reach)*4) / 4,
		Y: math.Round(math.Tanh(y/reach)*4) / 4,
	}
}

func (p *DesktopPet) setGaze(gaze *PetGaze) {
	if p.gaze == nil && gaze == nil || p.gaze != nil && gaze != nil && *p.gaze == *gaze {
		return
	}
	p.gaze = gaze
	p.emit(petGazeEvent, gaze)
}

func (p *DesktopPet) stopDisplayWatch() {
	if p.stopDisplays != nil {
		close(p.stopDisplays)
		p.stopDisplays = nil
	}
}

func (p *DesktopPet) startTravel() {
	if p.stopMotion == nil {
		stop := make(chan struct{})
		p.stopMotion = stop
		p.tick(time.Second/60, stop, p.advanceTravel)
	}
}

func (p *DesktopPet) stopTravel() {
	if p.stopMotion != nil {
		close(p.stopMotion)
		p.stopMotion = nil
	}
	p.motion = nil
}

func (p *DesktopPet) tick(interval time.Duration, stop <-chan struct{}, run func()) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-p.app.Context().Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				application.InvokeSync(func() {
					select {
					case <-stop:
					default:
						run()
					}
				})
			}
		}
	}()
}

func (p *DesktopPet) advanceTravel() {
	if p.drag != nil {
		p.advanceDrag()
	} else if p.motion != nil {
		if !p.canRoam() {
			p.motion = nil
		} else {
			p.advanceMotion()
		}
	}
	if p.drag == nil && p.motion == nil {
		p.stopTravel()
	}
}

func (p *DesktopPet) advanceDrag() {
	cursor, down, valid := desktopPetPointer()
	drag := p.drag
	if !valid {
		p.drag = nil
		p.emit(petGestureEvent, "released")
		p.refreshAfterDrag()
		return
	}
	if !drag.moved && (petAbs(cursor.X-drag.cursor.X) > 4 || petAbs(cursor.Y-drag.cursor.Y) > 4) {
		drag.moved = true
		if !drag.bubble {
			p.emit(petGestureEvent, "grabbed")
			p.refreshAfterDrag()
			if p.window == nil {
				return
			}
		}
	}
	if drag.moved && !drag.bubble {
		screen := application.ScreenNearestPhysicalPoint(cursor)
		at := application.PhysicalToDipPoint(cursor)
		limits := p.limits(screen)
		p.screen = *screen
		p.moveTo(max(limits.X, min(limits.X+limits.Width, at.X-drag.grab.X)),
			max(limits.Y, min(limits.Y+limits.Height, at.Y-drag.grab.Y)))
		if p.window == nil {
			return
		}
	}
	if !down {
		p.drag = nil
		if drag.bubble {
			p.lastClick = time.Time{}
			p.emit(petGestureEvent, "released")
			if !drag.moved && drag.activity.sameTarget(p.activity) {
				p.openTarget()
			}
		} else if drag.moved {
			p.lastClick = time.Time{}
			p.rememberPosition()
			p.emit(petGestureEvent, "released")
			p.refreshAfterDrag()
		} else if drag.activity.opensOnClick(p.activity) {
			p.lastClick = time.Time{}
			p.emit(petGestureEvent, "released")
			p.openTarget()
		} else if desktopPetDoubleClick(time.Since(p.lastClick), p.lastClickAt, cursor) {
			p.lastClick = time.Time{}
			p.emit(petGestureEvent, "released")
			p.openTarget()
		} else {
			p.lastClick, p.lastClickAt = time.Now(), cursor
			p.emit(petGestureEvent, "greet")
		}
	}
}

func (p *DesktopPet) refreshAfterDrag() {
	if p.placeWindow() {
		if !p.applyMask() {
			p.fail()
			return
		}
		p.sendState()
	}
}

func (activity DesktopPetActivity) sameTarget(current DesktopPetActivity) bool {
	return activity.Target != nil && current.Target != nil && *activity.Target == *current.Target &&
		activity.Signal == current.Signal && activity.Revision == current.Revision
}

func (activity DesktopPetActivity) opensOnClick(current DesktopPetActivity) bool {
	if !activity.sameTarget(current) {
		return false
	}
	switch activity.Signal {
	case "approval", "question", "reply", "review", "failed":
		return true
	default:
		return false
	}
}

func petAbs(n int) int { return max(n, -n) }

func (p *DesktopPet) advanceMotion() {
	motion := p.motion
	progress := min(1, float64(time.Since(motion.start))/float64(motion.duration))
	for i, to := range motion.points[1:] {
		if to.Offset >= progress {
			from := motion.points[i]
			t := (progress - from.Offset) / (to.Offset - from.Offset)
			p.moveTo(int(math.Round(from.X+(to.X-from.X)*t)), int(math.Round(from.Y+(to.Y-from.Y)*t)))
			break
		}
	}
	if progress == 1 {
		p.motion = nil
		p.rememberPosition()
	}
}

func (p *DesktopPet) moveTo(x, y int) {
	if p.bounds.X == x && p.bounds.Y == y {
		return
	}
	p.bounds.X, p.bounds.Y = x, y
	p.placeWindow()
	if !p.applyMask() {
		p.fail()
	}
}
