//go:build !desktop

// Ohne den Schalter "desktop" entsteht eine Testfassung für den Browser. Sie wird nie ausgeliefert.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
)

type devDesktop struct{}

func (devDesktop) PickFolder(string) (string, error) { return os.Getenv("DEV_PICK"), nil }
func (devDesktop) PickFiles() ([]string, error) {
	return strings.FieldsFunc(os.Getenv("DEV_PICK"), func(r rune) bool { return r == ':' }), nil
}
func (devDesktop) PickJSON() (string, error) { return os.Getenv("DEV_JSON"), nil }
func (devDesktop) OpenURL(url string)        { fmt.Println("öffne", url) }

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	app, err := newApp(ctx, env("DEV_DATA", ".dev"), env("LASER_UPLOAD_SERVER", "http://127.0.0.1:8787"), env("DEV_GOOGLE", googleURL), devDesktop{})
	if err != nil {
		panic(err)
	}
	app.start()
	addr := env("DEV_ADDR", "127.0.0.1:8790")
	fmt.Println("http://" + addr)
	go func() { panic(http.ListenAndServe(addr, app.handler())) }()
	<-ctx.Done()
	app.shutdown()
}
