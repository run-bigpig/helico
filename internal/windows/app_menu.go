package windows

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

type windowMenu struct {
	menu    *application.Menu
	visible bool
}

// AppMenu keeps native menu changes on the UI thread.
type AppMenu struct {
	locale  string
	macMenu *application.Menu
	windows map[*application.WebviewWindow]*windowMenu
}

func BindAppMenu(app *application.App, menus *AppMenu) {
	menus.locale = "zh-CN"
	if runtime.GOOS == "darwin" {
		menus.macMenu = desktopMenu(menus.locale)
		app.Menu.Set(menus.macMenu)
		return
	}
	menus.windows = make(map[*application.WebviewWindow]*windowMenu)
	app.Window.OnCreate(func(window application.Window) {
		webview, ok := window.(*application.WebviewWindow)
		if !ok || (window.Name() != "main" && !strings.HasPrefix(window.Name(), "panel-")) {
			return
		}
		webview.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) {
			application.InvokeSync(func() {
				if webview.NativeWindow() == nil || menus.windows[webview] != nil {
					return
				}
				state := &windowMenu{menu: desktopMenu(menus.locale)}
				menus.windows[webview] = state
				webview.SetMenu(state.menu)
				showNativeMenu(webview, false)
			})
		})
		for _, event := range []events.WindowEventType{events.Common.WindowLostFocus, events.Common.WindowFullscreen, events.Common.WindowUnFullscreen} {
			webview.OnWindowEvent(event, func(*application.WindowEvent) {
				application.InvokeSync(func() { menus.setVisible(webview, false) })
			})
		}
		webview.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
			application.InvokeSync(func() {
				if state := menus.windows[webview]; state != nil {
					delete(menus.windows, webview)
					state.menu.Destroy()
				}
			})
		})
	})
}

func (m *AppMenu) SetLanguage(ctx context.Context, locale string) {
	window := callingWindow(ctx)
	if window == nil || (window.Name() != "main" && window.Name() != requestPopupName) ||
		(locale != "en" && locale != "zh-CN") {
		return
	}
	application.InvokeSync(func() {
		if m.locale == locale {
			return
		}
		m.locale = locale
		if runtime.GOOS == "darwin" {
			previous := m.macMenu
			m.macMenu = desktopMenu(locale)
			application.Get().Menu.Set(m.macMenu)
			previous.Destroy()
			return
		}
		for window, state := range m.windows {
			if window.NativeWindow() == nil {
				continue
			}
			previous := state.menu
			state.menu = desktopMenu(locale)
			window.SetMenu(state.menu)
			showNativeMenu(window, state.visible && !window.IsFullscreen())
			previous.Destroy()
		}
	})
}

func (m *AppMenu) SetVisible(ctx context.Context, visible *bool) bool {
	window := callingWindow(ctx)
	if window == nil || runtime.GOOS == "darwin" {
		return false
	}
	return application.InvokeSyncWithResult(func() bool {
		if state := m.windows[window]; state != nil {
			show := !state.visible
			if visible != nil {
				show = *visible
			}
			m.setVisible(window, show)
			return state.visible
		}
		return false
	})
}

func (m *AppMenu) setVisible(window *application.WebviewWindow, visible bool) {
	state := m.windows[window]
	if state == nil || window.NativeWindow() == nil || visible && window.IsFullscreen() {
		return
	}
	state.visible = visible
	showNativeMenu(window, visible)
}

func desktopMenu(locale string) *application.Menu {
	label := func(en, zh string) string {
		if locale == "en" {
			return en
		}
		return zh
	}
	role := func(menu *application.Menu, action application.Role, en, zh string) *application.MenuItem {
		item := application.NewRole(action)
		if item != nil {
			item.SetLabel(label(en, zh))
			menu.Append(application.NewMenuFromItems(item))
		}
		return item
	}
	menu := application.NewMenu()
	mac := runtime.GOOS == "darwin"
	if mac {
		app := menu.AddSubmenu(label("Helico", "袖蝶"))
		role(app, application.About, "About Helico", "关于袖蝶")
		app.AddSeparator()
		role(app, application.ServicesMenu, "Services", "服务")
		app.AddSeparator()
		role(app, application.Hide, "Hide Helico", "隐藏袖蝶")
		role(app, application.HideOthers, "Hide Others", "隐藏其他")
		role(app, application.ShowAll, "Show All", "显示全部")
		app.AddSeparator()
		role(app, application.Quit, "Quit Helico", "退出袖蝶")
	}
	file := menu.AddSubmenu(label("File", "文件"))
	role(file, application.CloseWindow, "Close Window", "关闭窗口")
	if !mac {
		role(file, application.Quit, "Quit", "退出")
	}
	edit := menu.AddSubmenu(label("Edit", "编辑"))
	role(edit, application.Undo, "Undo", "撤销")
	role(edit, application.Redo, "Redo", "重做")
	edit.AddSeparator()
	role(edit, application.Cut, "Cut", "剪切")
	role(edit, application.Copy, "Copy", "复制")
	paste := role(edit, application.Paste, "Paste", "粘贴")
	plainPaste := role(edit, application.PasteAndMatchStyle, "Paste and Match Style", "粘贴并匹配样式").OnClick(pasteMenuPlainText)
	if runtime.GOOS == "windows" {
		// WebView2 handles these shortcuts and emits paste events. Binding them
		// in the window menu as well inserts the clipboard contents twice.
		paste.RemoveAccelerator()
		plainPaste.RemoveAccelerator()
	} else if !mac {
		plainPaste.SetAccelerator("Ctrl+Shift+V")
	}
	role(edit, application.Delete, "Delete", "删除").RemoveAccelerator()
	edit.AddSeparator()
	role(edit, application.SelectAll, "Select All", "全选")
	view := menu.AddSubmenu(label("View", "视图"))
	role(view, application.Reload, "Reload", "重新加载")
	role(view, application.ForceReload, "Force Reload", "强制重新加载")
	if devTools := role(view, application.OpenDevTools, "Toggle Developer Tools", "切换开发者工具"); devTools != nil && !mac {
		devTools.SetAccelerator("Ctrl+Shift+I")
	}
	view.AddSeparator()
	role(view, application.ResetZoom, "Actual Size", "实际大小")
	role(view, application.ZoomIn, "Zoom In", "放大")
	role(view, application.ZoomOut, "Zoom Out", "缩小")
	view.AddSeparator()
	role(view, application.ToggleFullscreen, "Toggle Full Screen", "切换全屏")
	window := application.NewMenu()
	role(window, application.Minimise, "Minimize", "最小化")
	role(window, application.Zoom, "Zoom", "缩放")
	if mac {
		window.AddSeparator()
		role(window, application.BringAllToFront, "Bring All to Front", "全部前置")
	}
	menu.Append(application.NewMenuFromItems(application.NewSubmenu(label("Window", "窗口"), window).SetRole(application.WindowMenu)))
	return menu
}

func pasteMenuPlainText(*application.Context) {
	app := application.Get()
	window, ok := app.Window.Current().(*application.WebviewWindow)
	if !ok {
		return
	}
	if text, ok := app.Clipboard.Text(); ok {
		value, _ := json.Marshal(text)
		window.ExecJS("document.execCommand('insertText', false, " + string(value) + ")")
	}
}
