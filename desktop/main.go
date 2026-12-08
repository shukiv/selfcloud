// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"embed"
	"log"
	"runtime"

	"github.com/shukiv/selfcloud/desktop/internal/app"
	"github.com/shukiv/selfcloud/desktop/internal/engine"
	"github.com/shukiv/selfcloud/desktop/internal/secret"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed frontend/dist/*
var frontend embed.FS

//go:embed icon.png
var iconBytes []byte

var instanceKey = [32]byte{0x7a, 0x11, 0x43, 0x9c, 0x17, 0x23, 0x2e, 0x36, 0x44, 0x53, 0x61, 0x78, 0x85, 0x92, 0xa1, 0xb0, 0x02, 0x13, 0x24, 0x35, 0x46, 0x57, 0x68, 0x79, 0x8a, 0x9b, 0xac, 0xbd, 0xce, 0xdf, 0xe0, 0xf1}

func main() {
	path := app.DefaultConfigPath()
	secrets := secret.New()
	var window *application.WebviewWindow
	services := application.New(application.Options{Name: "Selfcloud", Description: "Selfcloud desktop", Assets: application.AssetOptions{Handler: application.BundledAssetFileServer(frontend)},
		SingleInstance: &application.SingleInstanceOptions{UniqueID: "com.selfcloud.desktop", EncryptionKey: instanceKey, OnSecondInstanceLaunch: func(application.SecondInstanceData) {
			if window != nil {
				window.Show()
				window.Focus()
			}
		}},
		Mac: application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: false}})
	auth := app.NewAuth(services, path, secrets)
	mounts := app.NewMounts(path, engine.Unavailable{}, secrets, auth, services)
	services.RegisterService(application.NewService(auth))
	services.RegisterService(application.NewService(mounts))
	services.RegisterService(application.NewService(app.NewSettings(path)))
	window = services.Window.NewWithOptions(application.WebviewWindowOptions{Title: "Selfcloud", Width: 420, Height: 640, MinWidth: 380, MinHeight: 520, DisableResize: false, URL: "/"})
	window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) { window.Hide(); e.Cancel() })
	tray := services.SystemTray.New()
	tray.SetIcon(iconBytes)
	menu := services.NewMenu()
	menu.Add("Open Selfcloud").OnClick(func(*application.Context) { window.Show(); window.Focus() })
	for _, m := range mounts.List() {
		menu.Add(m.Name + " — not mounted").SetEnabled(false)
	}
	menu.AddSeparator()
	menu.Add("Sign out").OnClick(func(*application.Context) { _ = auth.SignOut() })
	menu.Add("Quit").OnClick(func(*application.Context) { services.Quit() })
	tray.SetMenu(menu)
	tray.OnClick(func() {
		if window.IsVisible() {
			window.Hide()
		} else {
			window.Show()
			window.Focus()
		}
	})
	if e := auth.Restore(); e != nil {
		log.Printf("restore sign-in: %v", e)
	}
	if runtime.GOOS == "darwin" {
		services.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) { window.Show() })
	}
	if e := services.Run(); e != nil {
		log.Fatal(e)
	}
}
