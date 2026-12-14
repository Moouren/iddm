//go:build windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	createNoWindow         = 0x08000000
	createNewProcessGroup  = 0x00000200
	createBreakawayFromJob = 0x01000000
)

func platformHome() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
	}
	return filepath.Join(base, "IDDM")
}

// Per-user registration (no admin rights needed).
var registryKeys = map[string]string{
	"Chrome":   `HKCU\Software\Google\Chrome\NativeMessagingHosts\` + HostName,
	"Edge":     `HKCU\Software\Microsoft\Edge\NativeMessagingHosts\` + HostName,
	"Brave":    `HKCU\Software\BraveSoftware\Brave-Browser\NativeMessagingHosts\` + HostName,
	"Chromium": `HKCU\Software\Chromium\NativeMessagingHosts\` + HostName,
}

const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

func hidden(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return cmd
}

func registerHost(manifest []byte, extraDirs []string) ([]string, error) {
	manifestPath := filepath.Join(homeDir(), HostName+".json")
	if err := os.WriteFile(manifestPath, manifest, 0o644); err != nil {
		return nil, err
	}
	var done []string
	for _, name := range []string{"Chrome", "Edge", "Brave", "Chromium"} {
		if out, err := hidden(exec.Command("reg", "add", registryKeys[name], "/ve", "/t", "REG_SZ", "/d", manifestPath, "/f")).CombinedOutput(); err != nil {
			return done, fmt.Errorf("registry (%s): %v %s", name, err, out)
		}
		done = append(done, name)
	}
	return done, nil
}

func unregisterHost() {
	for _, key := range registryKeys {
		hidden(exec.Command("reg", "delete", key, "/f")).Run()
	}
	os.Remove(filepath.Join(homeDir(), HostName+".json"))
}

func setAutostart(on bool) {
	if !on {
		hidden(exec.Command("reg", "delete", runKey, "/v", "IDDM", "/f")).Run()
		return
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	hidden(exec.Command("reg", "add", runKey, "/v", "IDDM", "/t", "REG_SZ", "/d", `"`+self+`" --background`, "/f")).Run()
}

// createShortcuts adds IDDM to the Start menu (and once to the desktop).
func createShortcuts(self string) {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	mk := func(lnk string) {
		script := fmt.Sprintf(`$s=(New-Object -ComObject WScript.Shell).CreateShortcut(%s);$s.TargetPath=%s;$s.WorkingDirectory=%s;$s.Description='IDDM Download Manager';$s.Save()`,
			q(lnk), q(self), q(filepath.Dir(self)))
		hidden(exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)).Run()
	}
	if appdata := os.Getenv("APPDATA"); appdata != "" {
		mk(filepath.Join(appdata, `Microsoft\Windows\Start Menu\Programs\IDDM.lnk`))
	}
	marker := filepath.Join(homeDir(), "desktop-shortcut")
	if _, err := os.Stat(marker); err != nil {
		if desk := filepath.Join(os.Getenv("USERPROFILE"), "Desktop"); desk != "" {
			mk(filepath.Join(desk, "IDDM.lnk"))
		}
		os.WriteFile(marker, []byte("created"), 0o644)
	}
}

// openWindow shows the app in its own window, using Edge's (or Chrome's)
// app mode with a private profile, so it looks and behaves like a program.
func openWindow() {
	if os.Getenv("IDDM_NO_WINDOW") != "" {
		return
	}
	var candidates []string
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		if base := os.Getenv(env); base != "" {
			candidates = append(candidates,
				filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`),
				filepath.Join(base, `Google\Chrome\Application\chrome.exe`))
		}
	}
	for _, exe := range candidates {
		if fileExists(exe) {
			err := exec.Command(exe, "--app="+appURL(), "--user-data-dir="+filepath.Join(homeDir(), "window"),
				"--no-first-run", "--no-default-browser-check", "--disable-extensions", "--window-size=1180,720").Start()
			if err == nil {
				return
			}
		}
	}
	exec.Command("rundll32", "url.dll,FileProtocolHandler", appURL()).Start()
}

// startDetached starts IDDM so it keeps running after the browser closes.
func startDetached(exe string, args ...string) error {
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup | createBreakawayFromJob}
	if err := cmd.Start(); err != nil {
		cmd = exec.Command(exe, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup}
		if err := cmd.Start(); err != nil {
			return err
		}
	}
	return cmd.Process.Release()
}

func messageBox(msg string, flags uintptr) {
	user32 := syscall.NewLazyDLL("user32.dll")
	text, _ := syscall.UTF16PtrFromString(msg)
	title, _ := syscall.UTF16PtrFromString("IDDM")
	user32.NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), flags)
}

func fatalDialog(msg string) { messageBox(msg, 0x10) } // MB_ICONERROR
func infoDialog(msg string)  { messageBox(msg, 0x40) } // MB_ICONINFORMATION

// systemProxy reads the proxy from Internet Options (what Edge and Chrome use too).
// Automatic configuration scripts (PAC) are not supported.
func systemProxy() (map[string]string, []string) {
	out, err := hidden(exec.Command("reg", "query", `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`)).Output()
	if err != nil {
		return nil, nil
	}
	vals := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && strings.HasPrefix(f[1], "REG_") {
			vals[f[0]] = strings.Join(f[2:], " ")
		}
	}
	if v := vals["ProxyEnable"]; v != "0x1" || vals["ProxyServer"] == "" {
		return nil, nil
	}
	return parseProxyServer(vals["ProxyServer"]), strings.Split(vals["ProxyOverride"], ";")
}

var envVarRe = regexp.MustCompile(`%([^%]+)%`)

func downloadsDir() string {
	// The user may have moved Downloads; Explorer records the real location here.
	out, err := hidden(exec.Command("reg", "query",
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders`,
		"/v", "{374DE290-123F-4565-9164-39C4925E467B}")).Output()
	if err == nil {
		sc := bufio.NewScanner(strings.NewReader(string(out)))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if i := strings.Index(line, "REG_"); i >= 0 && strings.HasPrefix(line, "{374DE290") {
				val := strings.TrimSpace(line[i:])
				if sp := strings.IndexAny(val, " \t"); sp >= 0 {
					val = envVarRe.ReplaceAllStringFunc(strings.TrimSpace(val[sp:]), func(v string) string {
						return os.Getenv(strings.Trim(v, "%"))
					})
					if st, err := os.Stat(val); err == nil && st.IsDir() {
						return val
					}
				}
			}
		}
	}
	return filepath.Join(os.Getenv("USERPROFILE"), "Downloads")
}

func setProcAttrs(cmd *exec.Cmd) { hidden(cmd) }

// killTree stops yt-dlp and everything it started (its Python child, ffmpeg).
func killTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	hidden(exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))).Run()
	cmd.Process.Kill()
}

func openPath(p string) error {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", p).Start()
}

func showPath(p string) error {
	cmd := exec.Command("explorer")
	if fileExists(p) {
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer /select,"` + p + `"`}
	} else {
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer "` + filepath.Dir(p) + `"`}
	}
	return cmd.Start()
}

func toolSpecs() []toolSpec {
	return []toolSpec{
		{Label: "yt-dlp", URL: "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp.exe", Files: []string{"yt-dlp.exe"}},
		{Label: "ffmpeg", URL: "https://github.com/yt-dlp/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-win64-gpl.zip", Zip: true, Files: []string{"ffmpeg.exe", "ffprobe.exe"}},
		{Label: "deno", URL: "https://github.com/denoland/deno/releases/latest/download/deno-x86_64-pc-windows-msvc.zip", Zip: true, Files: []string{"deno.exe"}},
	}
}

// With "--compat-options no-certifi" yt-dlp reads the Windows certificate store itself.
func systemCertFile() string { return "" }

// pickFolder shows the Windows folder picker on top of other windows.
func pickFolder(start string) (string, error) {
	q := "'" + strings.ReplaceAll(start, "'", "''") + "'"
	script := `[Console]::OutputEncoding=[Text.Encoding]::UTF8;Add-Type -AssemblyName System.Windows.Forms;` +
		`$o=New-Object System.Windows.Forms.Form -Property @{TopMost=$true;ShowInTaskbar=$false};` +
		`$f=New-Object System.Windows.Forms.FolderBrowserDialog;$f.Description='Save downloads to';$f.SelectedPath=` + q + `;` +
		`if($f.ShowDialog($o) -eq 'OK'){$f.SelectedPath}`
	out, err := hidden(exec.Command("powershell", "-NoProfile", "-NonInteractive", "-STA", "-ExecutionPolicy", "Bypass", "-Command", script)).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(strings.TrimPrefix(string(out), "\ufeff")), nil
}

// osVersion is e.g. "Windows 11 Pro 23H2 (build 22631.4602)".
func osVersion() string {
	out, err := hidden(exec.Command("reg", "query", `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion`)).Output()
	if err != nil {
		return "Windows"
	}
	v := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && strings.HasPrefix(f[1], "REG_") {
			v[f[0]] = strings.Join(f[2:], " ")
		}
	}
	name := v["ProductName"]
	if b, _ := strconv.Atoi(v["CurrentBuild"]); b >= 22000 {
		name = strings.Replace(name, "Windows 10", "Windows 11", 1) // Windows 11 still says 10 here
	}
	build := v["CurrentBuild"]
	if ubr, err := strconv.ParseInt(strings.TrimPrefix(v["UBR"], "0x"), 16, 64); err == nil {
		build += "." + strconv.FormatInt(ubr, 10)
	}
	return strings.TrimSpace(name + " " + v["DisplayVersion"] + " (build " + build + ")")
}

// exampleDir is shown when a folder is not a full path.
const exampleDir = `C:\Users\you\Downloads`
