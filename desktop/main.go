// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"embed"
	"log"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/shukiv/selfcloud/desktop/internal/app"
	"github.com/shukiv/selfcloud/desktop/internal/config"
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
	autostart := slices.Contains(os.Args[1:], "--autostart")
	path, pathErr := app.DefaultConfigPath()
	if pathErr != nil {
		log.Printf("find settings path: %v", pathErr)
		path = ""
	}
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
	if pathErr != nil {
		auth.SetStartupError(pathErr.Error())
	}
	mounts := app.NewMounts(path, engine.ForThisOS(log.Default()), secrets, auth, services)
	settings := app.NewSettings(path, services)
	updates := app.NewUpdates(path, settings, services)
	updates.UseAuth(auth)
	services.RegisterService(application.NewService(auth))
	services.RegisterService(application.NewService(mounts))
	services.RegisterService(application.NewService(settings))
	services.RegisterService(application.NewService(updates))
	window = services.Window.NewWithOptions(application.WebviewWindowOptions{Title: "Selfcloud", Width: 420, Height: 640, MinWidth: 380, MinHeight: 520, DisableResize: false, URL: "/", Hidden: autostart})
	window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) { window.Hide(); e.Cancel() })
	tray := services.SystemTray.New()
	tray.SetIcon(iconBytes)
	var rebuildMenu func()
	rebuildMenu = func() {
		menu := services.NewMenu()
		language := "en"
		if file, err := config.Load(path); err == nil {
			language = file.Language
		}
		labels := trayLabels(language)
		menu.Add(labels["open"]).OnClick(func(*application.Context) { window.Show(); window.Focus() })
		states := mounts.States()
		for _, m := range mounts.List() {
			if st := states[m.ID]; st.Mounted {
				mount := m
				title := labels["openMount"] + " " + mount.Name
				if st.Pending > 0 {
					title += " — " + strings.ReplaceAll(labels["waiting"], "{n}", strconv.Itoa(st.Pending))
				}
				if st.Blocked > 0 {
					title += " — " + labels["attention"]
				}
				item := menu.Add(title)
				item.OnClick(func(*application.Context) {
					if mount.Path != "" {
						cmd := exec.Command("xdg-open", mount.Path)
						if err := cmd.Start(); err != nil {
							log.Printf("open mount %s: %v", mount.Name, err)
							return
						}
						go func() {
							if err := cmd.Wait(); err != nil {
								log.Printf("wait for mount opener %s: %v", mount.Name, err)
							}
						}()
					}
				})
			} else {
				menu.Add(m.Name + " — " + labels["unmounted"]).SetEnabled(false)
			}
		}
		menu.AddSeparator()
		if auth.Status().SignedIn {
			menu.Add(labels["signOut"]).OnClick(func(*application.Context) {
				if total := mounts.PendingTotal(); total > 0 {
					window.Show()
					window.Focus()
					services.Event.Emit("confirmSignOut", total)
					return
				}
				if err := auth.SignOut(); err != nil {
					window.Show()
					services.Event.Emit("authError", err.Error())
				}
			})
		}
		menu.Add(labels["quit"]).OnClick(func(*application.Context) {
			if total := mounts.PendingTotal(); total > 0 {
				window.Show()
				window.Focus()
				services.Event.Emit("confirmQuit", total)
				return
			}
			if err := unmountMounts(mounts); err != nil {
				window.Show()
				services.Event.Emit("authError", err.Error())
				return
			}
			services.Quit()
		})
		tray.SetMenu(menu)
	}
	rebuildMenu()
	services.Event.On("auth", func(*application.CustomEvent) { rebuildMenu() })
	services.Event.On("mountsChanged", func(*application.CustomEvent) { rebuildMenu() })
	services.Event.On("mounts", func(*application.CustomEvent) { rebuildMenu() })
	services.Event.On("settingsChanged", func(*application.CustomEvent) { rebuildMenu() })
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
	services.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		updates.Start()
		if !autostart {
			window.Show()
		}
	})
	runErr := services.Run()
	updates.Stop()
	if err := unmountMounts(mounts); err != nil {
		log.Printf("unmount on quit: %v", err)
	}
	auth.Shutdown()
	if runErr != nil {
		log.Printf("application run: %v", runErr)
	}
}

func unmountMounts(mounts *app.MountService) error {
	for id := range mounts.States() {
		if err := mounts.Unmount(id); err != nil {
			return err
		}
	}
	return nil
}

func trayLabels(language string) map[string]string {
	labels := map[string]map[string]string{
		"en": {"open": "Open Selfcloud", "openMount": "Open", "unmounted": "not mounted", "signOut": "Sign out", "quit": "Quit", "waiting": "{n} waiting", "attention": "needs attention"},
		"he": {"open": "פתיחת Selfcloud", "openMount": "פתיחת", "unmounted": "לא מחובר", "signOut": "יציאה", "quit": "סגירה", "waiting": "{n} ממתינים", "attention": "דורש תשומת לב"},
		"ar": {"open": "فتح Selfcloud", "openMount": "فتح", "unmounted": "غير موصول", "signOut": "تسجيل الخروج", "quit": "إنهاء", "waiting": "{n} في الانتظار", "attention": "يحتاج إلى انتباه"},
		"es": {"open": "Abrir Selfcloud", "openMount": "Abrir", "unmounted": "sin montar", "signOut": "Cerrar sesión", "quit": "Salir", "waiting": "{n} en espera", "attention": "requiere atención"},
		"fr": {"open": "Ouvrir Selfcloud", "openMount": "Ouvrir", "unmounted": "non monté", "signOut": "Se déconnecter", "quit": "Quitter", "waiting": "{n} en attente", "attention": "à vérifier"},
		"pt": {"open": "Abrir Selfcloud", "openMount": "Abrir", "unmounted": "não montado", "signOut": "Sair", "quit": "Fechar", "waiting": "{n} em espera", "attention": "precisa de atenção"},
		"ru": {"open": "Открыть Selfcloud", "openMount": "Открыть", "unmounted": "не подключено", "signOut": "Выйти", "quit": "Закрыть", "waiting": "{n} ожидают", "attention": "нужно внимание"},
	}
	if selected, ok := labels[language]; ok {
		return selected
	}
	return labels["en"]
}
