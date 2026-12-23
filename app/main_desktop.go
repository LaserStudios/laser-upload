//go:build desktop

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

type window struct{ ctx context.Context }

func (w *window) PickFolder(title string) (string, error) {
	return runtime.OpenDirectoryDialog(w.ctx, runtime.OpenDialogOptions{Title: title})
}
func (w *window) PickFiles() ([]string, error) {
	return runtime.OpenMultipleFilesDialog(w.ctx, runtime.OpenDialogOptions{Title: "Welche Dateien hochladen?"})
}
func (w *window) PickJSON() (string, error) {
	return runtime.OpenFileDialog(w.ctx, runtime.OpenDialogOptions{Title: "JSON-Datei des Desktop-Clients wählen",
		Filters: []runtime.FileFilter{{DisplayName: "JSON", Pattern: "*.json"}}})
}
func (w *window) OpenURL(url string) { runtime.BrowserOpenURL(w.ctx, url) }

func dataDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "LaserUploadApp")
}

var quit = func() {}

// restart startet die installierte Fassung und beendet diese hier. Die neue wartet, bis das Fenster zu ist.
func restart() error {
	if err := exec.Command(installedExe(), "--wait", strconv.Itoa(os.Getpid())).Start(); err != nil {
		return err
	}
	quit()
	return nil
}

func waitForExit(pid string) {
	n, _ := strconv.Atoi(pid)
	p, err := os.FindProcess(n)
	if err != nil {
		return // schon beendet
	}
	gone := make(chan struct{})
	go func() { _, _ = p.Wait(); close(gone) }()
	select {
	case <-gone:
	case <-time.After(20 * time.Second):
	}
}

func main() {
	arg := ""
	if len(os.Args) > 1 {
		arg = os.Args[1]
	}
	if arg == "--uninstall" {
		uninstall()
		return
	}
	if !isInstalled() && arg != "--portable" {
		if install() == nil && exec.Command(installedExe()).Start() == nil {
			return
		}
	}
	if arg == "--wait" && len(os.Args) > 2 {
		waitForExit(os.Args[2])
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	win := &window{}
	server := serverURL
	if s := os.Getenv("LASER_UPLOAD_SERVER"); s != "" {
		server = s
	}
	app, err := newApp(ctx, dataDir(), server, googleURL, win)
	if err != nil {
		fatal(err)
	}
	forced := false
	err = wails.Run(&options.App{
		Title: "Laser Upload", Width: 860, Height: 760, MinWidth: 480, MinHeight: 480,
		BackgroundColour:         options.NewRGB(245, 245, 242),
		AssetServer:              &assetserver.Options{Handler: app.handler()},
		DragAndDrop:              &options.DragAndDrop{EnableFileDrop: true, DisableWebViewDrop: true},
		Windows:                  &windows.Options{WebviewUserDataPath: filepath.Join(dataDir(), "webview")},
		EnableDefaultContextMenu: true,
		SingleInstanceLock: &options.SingleInstanceLock{UniqueId: "de.laser-studios.upload", OnSecondInstanceLaunch: func(options.SecondInstanceData) {
			runtime.WindowUnminimise(win.ctx)
			runtime.Show(win.ctx)
		}},
		OnStartup: func(c context.Context) {
			win.ctx = c
			quit = func() { forced = true; runtime.Quit(c) }
			app.start()
		},
		OnBeforeClose: func(c context.Context) bool {
			if forced || !app.busy() {
				return false
			}
			const stay, leave = "Yes", "No"
			answer, _ := runtime.MessageDialog(c, runtime.MessageDialogOptions{Type: runtime.QuestionDialog, Title: "Upload läuft noch",
				Message:       "Soll der Upload im Hintergrund weiterlaufen?\n\nJa: Das Fenster wird nur minimiert.\nNein: Die App wird beendet. Beim nächsten Start geht es an derselben Stelle weiter.",
				DefaultButton: stay})
			if answer == leave {
				return false
			}
			runtime.WindowMinimise(c)
			return true
		},
		OnShutdown: func(context.Context) { app.shutdown() },
	})
	if err != nil {
		fatal(err)
	}
}
