//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// macOS/Linux support exists for development and testing; Windows is the target.

func userHome() string {
	h, _ := os.UserHomeDir()
	return h
}

func platformHome() string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(userHome(), "Library", "Application Support", "IDDM")
	}
	return filepath.Join(userHome(), ".local", "share", "IDDM")
}

func browserRoots() map[string]string {
	if runtime.GOOS == "darwin" {
		base := filepath.Join(userHome(), "Library", "Application Support")
		return map[string]string{
			"Chrome": filepath.Join(base, "Google", "Chrome"),
			"Edge":   filepath.Join(base, "Microsoft Edge"),
			"Brave":  filepath.Join(base, "BraveSoftware", "Brave-Browser"),
		}
	}
	base := filepath.Join(userHome(), ".config")
	return map[string]string{
		"Chrome":   filepath.Join(base, "google-chrome"),
		"Chromium": filepath.Join(base, "chromium"),
	}
}

func registerHost(manifest []byte, extraDirs []string) ([]string, error) {
	var done []string
	dirs := map[string]string{}
	if d := os.Getenv("IDDM_MANIFEST_DIR"); d != "" { // tests: never touch the real browsers
		dirs["test"] = d
	} else {
		for name, root := range browserRoots() {
			if _, err := os.Stat(root); err == nil {
				dirs[name] = filepath.Join(root, "NativeMessagingHosts")
			}
		}
	}
	for _, d := range extraDirs {
		dirs[d] = d
	}
	for name, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return done, err
		}
		if err := os.WriteFile(filepath.Join(dir, HostName+".json"), manifest, 0o644); err != nil {
			return done, err
		}
		done = append(done, name)
	}
	return done, nil
}

func unregisterHost() {
	for _, root := range browserRoots() {
		os.Remove(filepath.Join(root, "NativeMessagingHosts", HostName+".json"))
	}
}

func setAutostart(bool)      {}
func createShortcuts(string) {}

func openWindow() {
	if os.Getenv("IDDM_NO_WINDOW") != "" {
		return
	}
	if runtime.GOOS == "darwin" {
		if exec.Command("open", "-na", "Google Chrome", "--args", "--app="+appURL(),
			"--user-data-dir="+filepath.Join(homeDir(), "window"), "--no-first-run").Run() == nil {
			return
		}
		exec.Command("open", appURL()).Start()
		return
	}
	exec.Command("xdg-open", appURL()).Start()
}

func startDetached(exe string, args ...string) error {
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func fatalDialog(msg string) { fmt.Fprintln(os.Stderr, msg) }
func infoDialog(msg string)  { fmt.Println(msg) }

func systemProxy() (map[string]string, []string) { return nil, nil }

func downloadsDir() string { return filepath.Join(userHome(), "Downloads") }

func setProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	cmd.Process.Kill()
}

func openPath(p string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", p).Start()
	}
	return exec.Command("xdg-open", p).Start()
}

func showPath(p string) error {
	if runtime.GOOS == "darwin" {
		if fileExists(p) {
			return exec.Command("open", "-R", p).Start()
		}
		return exec.Command("open", filepath.Dir(p)).Start()
	}
	return exec.Command("xdg-open", filepath.Dir(p)).Start()
}

func toolSpecs() []toolSpec {
	if runtime.GOOS == "darwin" {
		denoArch, ffArch := "x86_64", "amd64"
		if runtime.GOARCH == "arm64" {
			denoArch, ffArch = "aarch64", "arm64"
		}
		ff := "https://ffmpeg.martin-riedl.de/redirect/latest/macos/" + ffArch + "/release/"
		return []toolSpec{
			{Label: "yt-dlp", URL: "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_macos", Files: []string{"yt-dlp"}},
			{Label: "ffmpeg", URL: ff + "ffmpeg.zip", Zip: true, Files: []string{"ffmpeg"}},
			{Label: "ffprobe", URL: ff + "ffprobe.zip", Zip: true, Files: []string{"ffprobe"}},
			{Label: "deno", URL: "https://github.com/denoland/deno/releases/latest/download/deno-" + denoArch + "-apple-darwin.zip", Zip: true, Files: []string{"deno"}},
		}
	}
	return []toolSpec{
		{Label: "yt-dlp", URL: "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_linux", Files: []string{"yt-dlp"}},
		{Label: "deno", URL: "https://github.com/denoland/deno/releases/latest/download/deno-x86_64-unknown-linux-gnu.zip", Zip: true, Files: []string{"deno"}},
	}
}

func systemCertFile() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	keychains := []string{
		"/System/Library/Keychains/SystemRootCertificates.keychain",
		"/Library/Keychains/System.keychain",
	}
	if login := filepath.Join(userHome(), "Library", "Keychains", "login.keychain-db"); fileExists(login) {
		keychains = append(keychains, login)
	}
	out, err := exec.Command("security", append([]string{"find-certificate", "-a", "-p"}, keychains...)...).Output()
	if err != nil || len(out) == 0 {
		return ""
	}
	p := filepath.Join(homeDir(), "system-certs.pem")
	if os.WriteFile(p, out, 0o644) != nil {
		return ""
	}
	return p
}

func pickFolder(start string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("folder picker not available")
	}
	out, err := exec.Command("osascript", "-e", `POSIX path of (choose folder with prompt "Save downloads to")`).Output()
	if err != nil {
		return "", nil // cancelled
	}
	return strings.TrimSuffix(strings.TrimSpace(string(out)), "/"), nil
}

func osVersion() string {
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
			return "macOS " + strings.TrimSpace(string(out))
		}
	}
	if out, err := exec.Command("uname", "-sr").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return runtime.GOOS
}

// exampleDir is shown when a folder is not a full path.
const exampleDir = "/home/you/Downloads"
