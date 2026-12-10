package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	webview2 "github.com/jchv/go-webview2"
)

//go:embed ui/index.html
var indexHTML string

const appVersion = "1.5.0"

func main() {
	app := NewApp()
	defer func() {
		if r := recover(); r != nil {
			app.Log("err", fmt.Sprintf("crash: %v\n%s", r, debug.Stack()))
			time.Sleep(200 * time.Millisecond)
		}
	}()
	app.Log("info", "RP4 Config "+appVersion+" started")
	if !ensureSingleInstance(app.Log) {
		return
	}

	scale := enableDPI()
	ww, wh := windowSize(scale)
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     os.Getenv("RP4CFG_DEBUG") == "1",
		AutoFocus: true,
		DataPath:  filepath.Join(appDataDir(), "webview"),
		WindowOptions: webview2.WindowOptions{
			Title:  windowTitle,
			Width:  ww,
			Height: wh,
			Center: true,
			IconId: 1,
		},
	})
	if w == nil {
		msgBox("Honeywell RP4 Configurator", "This program needs the Microsoft Edge WebView2 Runtime, which is missing on this PC.\n\nInstall it from https://developer.microsoft.com/microsoft-edge/webview2/ and run the program again.")
		return
	}
	defer w.Destroy()

	app.emit = func(event string, payload interface{}) {
		b, err := json.Marshal(payload)
		if err != nil {
			return
		}
		js := fmt.Sprintf("window.__evt && window.__evt(%q, %s)", event, string(b))
		w.Dispatch(func() { w.Eval(js) })
	}

	// rpc returns immediately; the result arrives later through window.__done so the UI never freezes.
	w.Bind("rpc", func(id int, method string, args json.RawMessage) bool {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					app.Log("err", fmt.Sprintf("panic in %s: %v\n%s", method, r, debug.Stack()))
					b, _ := json.Marshal(fmt.Sprint("internal error: ", r))
					js := fmt.Sprintf("window.__done(%d,false,%s)", id, string(b))
					w.Dispatch(func() { w.Eval(js) })
				}
			}()
			res, err := app.Call(method, args)
			var js string
			if err != nil {
				b, _ := json.Marshal(err.Error())
				js = fmt.Sprintf("window.__done(%d,false,%s)", id, string(b))
			} else {
				b, mErr := json.Marshal(res)
				if mErr != nil {
					b, _ = json.Marshal(mErr.Error())
					js = fmt.Sprintf("window.__done(%d,false,%s)", id, string(b))
				} else {
					js = fmt.Sprintf("window.__done(%d,true,%s)", id, string(b))
				}
			}
			w.Dispatch(func() { w.Eval(js) })
		}()
		return true
	})
	w.Bind("appVersion", func() string { return appVersion })

	w.SetSize(int(float64(900)*scale), int(float64(600)*scale), webview2.HintMin)
	w.SetHtml(indexHTML)
	w.Run()
	// always exit promptly once the window is closed, even if the printer is unresponsive
	done := make(chan struct{})
	go func() { app.disconnect(); close(done) }()
	select {
	case <-done:
	case <-time.After(2500 * time.Millisecond):
	}
	os.Exit(0)
}
