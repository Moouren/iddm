// IDDM: a standalone download manager for Windows (and macOS for development).
//
//	IDDM.exe                         start the app and open its window
//	IDDM.exe --background            start the app without a window (used by the browser extension)
//	IDDM.exe --uninstall             remove browser registration and autostart
//	IDDM.exe chrome-extension://...  started by the browser: native messaging launcher
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	Version  = "2.0.4"
	HostName = "com.iddm.helper"
	Port     = 47213
)

// The extension's manifest.json carries a fixed "key", so its ID is the same on every computer.
var extensionIDs = []string{"mheldoeeanfklcjmihloojdmakhoeifm"}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && strings.HasPrefix(args[0], "chrome-extension://") {
		setupLogging("[launcher] ", false)
		runNativeHost()
		return
	}
	background := false
	for _, a := range args {
		switch a {
		case "--background", "-background":
			background = true
		case "--uninstall", "-uninstall":
			unregisterHost()
			setAutostart(false)
			infoDialog("IDDM was removed from the browsers and from startup.\n\n" +
				"To remove everything, also delete this folder (tools, settings, download list):\n" + homeDir())
			return
		}
	}

	os.MkdirAll(homeDir(), 0o755)

	// Single instance: if IDDM already runs, just bring its window up.
	if appRunning() {
		if !background {
			post("/api/show", nil)
		}
		return
	}

	setupLogging("", true)
	setupCrashOutput()
	logStartup(background)
	eng := NewEngine()
	logSettings(eng.settingsCopy())
	eng.Pump() // continue downloads that were interrupted last time
	srv := NewServer(eng)
	if err := srv.Listen(); err != nil {
		log.Println("listen:", err)
		fatalDialog(fmt.Sprintf("IDDM could not start: port %d is in use.\n\n%v", Port, err))
		return
	}
	go registerEverything()
	log.Printf("ready on %s", appURL())
	if !background {
		go func() {
			time.Sleep(200 * time.Millisecond)
			openWindow()
		}()
	}
	srv.Serve() // blocks until exit
}

func appURL() string { return fmt.Sprintf("http://127.0.0.1:%d/", Port) }

func appRunning() bool {
	c := http.Client{Timeout: 800 * time.Millisecond}
	resp, err := c.Get(appURL() + "api/ping")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

func post(path string, _ any) {
	c := http.Client{Timeout: 2 * time.Second}
	req, _ := http.NewRequest("POST", strings.TrimSuffix(appURL(), "/")+path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	if resp, err := c.Do(req); err == nil {
		resp.Body.Close()
	}
}

// registerEverything makes the browser extension able to start IDDM.
func registerEverything() {
	self, err := os.Executable()
	if err != nil {
		return
	}
	self, _ = filepath.EvalSymlinks(self)
	origins := make([]string, len(extensionIDs))
	for i, id := range extensionIDs {
		origins[i] = "chrome-extension://" + id + "/"
	}
	manifest, _ := json.MarshalIndent(map[string]any{
		"name":            HostName,
		"description":     "IDDM download manager",
		"path":            self,
		"type":            "stdio",
		"allowed_origins": origins,
	}, "", "  ")
	if _, err := registerHost(manifest, nil); err != nil {
		log.Println("register host:", err)
	}
	createShortcuts(self)
}

func homeDir() string {
	if h := os.Getenv("IDDM_HOME"); h != "" {
		return h
	}
	return platformHome()
}

func binDir() string { return filepath.Join(homeDir(), "bin") }

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
