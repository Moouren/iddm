package main

// Logging and diagnostics: what helps when something goes wrong later.
//
// Everything lives in <IDDM home>\logs:
//   iddm.log, iddm.1.log, iddm.2.log   what IDDM did (rotated at 5 MB)
//   crash.log                           Go writes the stack trace here if IDDM crashes
//   crash-<time>.log                    earlier crashes (the last 5 are kept)
// The window's Settings → Troubleshooting shows, saves and copies a report.

import (
	"bufio"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxLogSize = 5 << 20

var (
	crashMu   sync.Mutex
	lastCrash string // file name of a crash report from the previous run, until the user has seen it
	startedAt = time.Now()
)

func logsDir() string { return filepath.Join(homeDir(), "logs") }

// setupLogging sends the log package to logs/iddm.log. Only the main app
// rotates; the short-lived browser launcher just appends with a prefix.
func setupLogging(prefix string, rotate bool) {
	os.MkdirAll(logsDir(), 0o755)
	p := filepath.Join(logsDir(), "iddm.log")
	if rotate {
		if st, err := os.Stat(p); err == nil && st.Size() > maxLogSize {
			os.Remove(filepath.Join(logsDir(), "iddm.2.log"))
			os.Rename(filepath.Join(logsDir(), "iddm.1.log"), filepath.Join(logsDir(), "iddm.2.log"))
			os.Rename(p, filepath.Join(logsDir(), "iddm.1.log"))
		}
		os.Remove(filepath.Join(homeDir(), "iddm.log")) // location used before 2.0.1
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	log.SetOutput(entryWriter{f})
	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds)
	log.SetPrefix(prefix)
}

// setupCrashOutput makes Go write the full crash report (all goroutine stacks)
// to logs/crash.log if IDDM ever dies. A non-empty crash.log at start-up means
// the previous run crashed: it is kept as crash-<time>.log and shown to the user.
func setupCrashOutput() {
	p := filepath.Join(logsDir(), "crash.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 0 {
		name := "crash-" + st.ModTime().Format("2006-01-02_15-04-05") + ".log"
		if os.Rename(p, filepath.Join(logsDir(), name)) == nil {
			crashMu.Lock()
			lastCrash = name
			crashMu.Unlock()
			log.Printf("the previous run crashed; report kept as %s", name)
		}
		pruneCrashes(5)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		log.Println("crash output:", err)
		return
	}
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		log.Println("crash output:", err)
	}
	f.Close() // SetCrashOutput keeps its own duplicate of the file
}

func crashFiles() []string {
	m, _ := filepath.Glob(filepath.Join(logsDir(), "crash-*.log"))
	sort.Strings(m) // names hold the time, so this is oldest first
	return m
}

func pruneCrashes(keep int) {
	m := crashFiles()
	for len(m) > keep {
		os.Remove(m[0])
		m = m[1:]
	}
}

func takeLastCrash() string {
	crashMu.Lock()
	defer crashMu.Unlock()
	return lastCrash
}

func crashSeen() {
	crashMu.Lock()
	lastCrash = ""
	crashMu.Unlock()
}

// recoverRun turns a bug in one download into a failed download instead of a
// crash of the whole app, and logs the stack so the bug can be fixed.
func recoverRun(what string, onPanic func(msg string)) {
	if r := recover(); r != nil {
		log.Printf("PANIC in %s: %v\n%s", what, r, debug.Stack())
		if onPanic != nil {
			onPanic(fmt.Sprint(r))
		}
	}
}

// entryWriter keeps every log entry recognisable: line breaks inside a
// message (from a file name, a link or a server's error text) are indented,
// so they can never pass for a separate entry, which always starts with the
// date. Carriage returns are dropped.
type entryWriter struct{ w *os.File }

func (e entryWriter) Write(p []byte) (int, error) {
	s := strings.TrimSuffix(string(p), "\n")
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "\n  ")
	if _, err := e.w.WriteString(s + "\n"); err != nil {
		return 0, err
	}
	return len(p), nil
}

// safeURL is a link for the log: scheme, host and path only. Query strings
// often carry login tokens and signatures, so they are left out.
func safeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		if len(raw) > 60 {
			raw = raw[:60]
		}
		return "(bad url) " + raw
	}
	p := u.EscapedPath()
	if len(p) > 120 {
		p = p[:60] + "…" + p[len(p)-50:]
	}
	s := u.Scheme + "://" + u.Host + p
	if u.RawQuery != "" {
		s += "?…"
	}
	return s
}

func short(id string) string {
	if len(id) > 6 {
		return id[:6]
	}
	return id
}

func fmtBytes(n int64) string {
	if n < 0 {
		return "unknown size"
	}
	f := float64(n)
	for _, u := range []string{"B", "KB", "MB", "GB"} {
		if f < 1024 {
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1024
	}
	return fmt.Sprintf("%.1f TB", f)
}

// logStartup records what is needed to understand a problem report.
func logStartup(background bool) {
	exe, _ := os.Executable()
	log.Printf("==== IDDM %s starting (background=%v) ====", Version, background)
	log.Printf("system: %s %s/%s, %d CPUs, built with %s", osVersion(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.Version())
	log.Printf("program: %s", exe)
	log.Printf("data folder: %s", homeDir())
	if servers, _ := systemProxy(); len(servers) > 0 {
		log.Printf("proxy from Windows settings: %d entr(y/ies)", len(servers))
	}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
		if os.Getenv(k) != "" {
			log.Printf("proxy from %s is set", k)
		}
	}
}

func logSettings(s Settings) {
	log.Printf("settings: folder=%q at-once=%d connections=%d limit=%dKB/s youtube=%s show-on-add=%v autostart=%v",
		s.Dir, s.MaxConcurrent, s.Connections, s.SpeedLimitKB, s.YtdlpQuality, s.OpenOnAdd, s.StartWithWindows)
}

// tailLines returns the last n lines of a text file.
func tailLines(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > 2<<20 {
		f.Seek(st.Size()-2<<20, 0) // only the end of big files
	}
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return lines
}

// Diagnostics is a plain-text report a user can save or paste somewhere.
// Cookies and link query strings are never included.
func (e *Engine) Diagnostics() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	exe, _ := os.Executable()
	snap := e.Snapshot()

	w("IDDM diagnostic report — %s", time.Now().Format(time.RFC1123))
	w("")
	w("IDDM %s, running since %s (%s)", Version, startedAt.Format("2006-01-02 15:04:05"), time.Since(startedAt).Round(time.Second))
	w("System: %s %s/%s, %d CPUs, %s", osVersion(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.Version())
	w("Program: %s", exe)
	w("Data folder: %s", homeDir())
	if e.uiOpen != nil {
		w("Open windows: %d", e.uiOpen())
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	w("Memory: %s in use, %d goroutines", fmtBytes(int64(ms.Alloc)), runtime.NumGoroutine())
	s := snap.Settings
	w("Settings: folder=%q at-once=%d connections=%d limit=%dKB/s youtube=%s show-on-add=%v autostart=%v",
		s.Dir, s.MaxConcurrent, s.Connections, s.SpeedLimitKB, s.YtdlpQuality, s.OpenOnAdd, s.StartWithWindows)
	t := snap.Tools
	w("YouTube tools: ready=%v installing=%v yt-dlp=%q missing=%v message=%q", t.Ready, t.Installing, t.Ytdlp, missingTools(), t.Message)
	if servers, bypass := systemProxy(); len(servers) > 0 {
		w("Proxy (Windows settings): %v, bypass %v", servers, bypass)
	} else {
		w("Proxy (Windows settings): none")
	}
	if st, err := os.Stat(s.Dir); err != nil {
		w("Download folder problem: %v", err)
	} else if !st.IsDir() {
		w("Download folder problem: not a folder")
	}

	counts := map[string]int{}
	for _, it := range snap.Items {
		counts[it.Status]++
	}
	w("")
	w("Downloads: %d total %v", len(snap.Items), counts)
	for _, it := range snap.Items {
		if it.Status == "completed" {
			continue
		}
		line := fmt.Sprintf("  [%s] %s %s %q %s of %s", short(it.ID), it.Status, it.Kind, it.Name, fmtBytes(it.Done), fmtBytes(it.Size))
		if it.Error != "" {
			line += " — error: " + it.Error
		}
		if it.Phase != "" {
			line += " — " + it.Phase
		}
		w("%s\n      %s", line, safeURL(it.URL))
		if it.Page != "" {
			w("      page: %s", safeURL(it.Page))
		}
	}

	crashes := crashFiles()
	w("")
	w("Crash reports: %d", len(crashes))
	if n := len(crashes); n > 0 {
		latest := crashes[n-1]
		w("---- latest crash: %s ----", filepath.Base(latest))
		for _, l := range tailLines(latest, 150) {
			w("%s", l)
		}
	}

	w("")
	w("---- log (last 400 lines) ----")
	lines := tailLines(filepath.Join(logsDir(), "iddm.log"), 400)
	if len(lines) < 400 {
		lines = append(tailLines(filepath.Join(logsDir(), "iddm.1.log"), 400-len(lines)), lines...)
	}
	for _, l := range lines {
		w("%s", l)
	}
	return b.String()
}
