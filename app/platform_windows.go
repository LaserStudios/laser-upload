package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// ---------------------------------------------------------------- Anmeldung schützen (DPAPI, an das Windows-Konto gebunden)

func dpapi(b []byte, fn func(in, out *windows.DataBlob) error) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("leer")
	}
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
	var out windows.DataBlob
	if err := fn(&in, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}

func protect(b []byte) ([]byte, error) {
	return dpapi(b, func(in, out *windows.DataBlob) error {
		return windows.CryptProtectData(in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, out)
	})
}

func unprotect(b []byte) ([]byte, error) {
	return dpapi(b, func(in, out *windows.DataBlob) error {
		return windows.CryptUnprotectData(in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, out)
	})
}

// ---------------------------------------------------------------- Kein Standby während eines Uploads

var (
	awake     = make(chan bool, 8)
	awakeOnce sync.Once
	setState  = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")
)

func setKeepAwake(on bool) {
	awakeOnce.Do(func() {
		go func() {
			runtime.LockOSThread() // Windows merkt sich den Wunsch pro Thread
			for on := range awake {
				flags := uintptr(0x80000000) // ES_CONTINUOUS
				if on {
					flags |= 1 // ES_SYSTEM_REQUIRED
				}
				setState.Call(flags)
			}
		}()
	})
	awake <- on
}

// ---------------------------------------------------------------- Installation

const uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\LaserUploadApp`

func installDir() string { return filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "LaserUpload") }
func installedExe() string {
	return filepath.Join(installDir(), "LaserUpload.exe")
}

func isInstalled() bool {
	exe, err := os.Executable()
	return err == nil && strings.EqualFold(filepath.Clean(exe), installedExe())
}

func canUpdate() bool { return isInstalled() && version != "0.0.0" }

// place kopiert ein Programm an seinen Platz. Eine laufende .exe lässt sich umbenennen, aber nicht überschreiben.
func place(from string) error {
	if err := os.MkdirAll(installDir(), 0o755); err != nil {
		return err
	}
	tmp, old := installedExe()+".neu", installedExe()+".alt"
	if err := copyFile(from, tmp); err != nil {
		return err
	}
	_ = os.Remove(old)
	if err := os.Rename(installedExe(), old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmp, installedExe()); err != nil {
		_ = os.Rename(old, installedExe())
		return err
	}
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func hidden(name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return c
}

// install macht aus dem Download eine installierte App: ohne Administrator, mit Symbol auf Desktop und im Startmenü.
func install() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := place(exe); err != nil {
		return err
	}
	shortcuts := `$w=New-Object -ComObject WScript.Shell
foreach($d in 'Desktop','Programs'){$l=$w.CreateShortcut((Join-Path ([Environment]::GetFolderPath($d)) 'Laser Upload.lnk'));$l.TargetPath=$env:LU_EXE;$l.Save()}`
	c := hidden("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", shortcuts)
	c.Env = append(os.Environ(), "LU_EXE="+installedExe())
	_ = c.Run() // ohne Verknüpfung läuft die App trotzdem
	k, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallKey, registry.SET_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	_ = k.SetStringValue("DisplayName", "Laser Upload")
	_ = k.SetStringValue("DisplayVersion", version)
	_ = k.SetStringValue("Publisher", "Laser Studios")
	_ = k.SetStringValue("DisplayIcon", installedExe())
	_ = k.SetStringValue("UninstallString", `"`+installedExe()+`" --uninstall`)
	return nil
}

func uninstall() {
	script := `foreach($d in 'Desktop','Programs'){Remove-Item -LiteralPath (Join-Path ([Environment]::GetFolderPath($d)) 'Laser Upload.lnk') -ErrorAction SilentlyContinue}
Start-Sleep 2;Remove-Item -LiteralPath $env:LU_DIR,$env:LU_DATA -Recurse -Force -ErrorAction SilentlyContinue`
	_ = registry.DeleteKey(registry.CURRENT_USER, uninstallKey)
	c := hidden("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	c.Env = append(os.Environ(), "LU_DIR="+installDir(), "LU_DATA="+dataDir())
	_ = c.Start()
}

func installAndRestart(file string) error {
	if err := place(file); err != nil {
		return err
	}
	_ = os.Remove(file)
	return restart()
}

func fatal(err error) {
	text, _ := windows.UTF16PtrFromString("Laser Upload kann nicht starten:\n\n" + err.Error())
	title, _ := windows.UTF16PtrFromString("Laser Upload")
	_, _ = windows.MessageBox(0, text, title, windows.MB_ICONERROR)
	os.Exit(1)
}
