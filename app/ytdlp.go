package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	toolsRW    sync.RWMutex // downloads hold a read lock; installing/updating takes the write lock
	installMu  sync.Mutex
	ytdlpVerMu sync.Mutex
	ytdlpVer   string
)

// installTools downloads yt-dlp, ffmpeg and deno the first time YouTube is used.
func (e *Engine) installTools(status func(string)) error {
	installMu.Lock()
	defer installMu.Unlock()
	if len(missingTools()) == 0 {
		return nil
	}
	toolsRW.Lock()
	defer toolsRW.Unlock()
	e.mu.Lock()
	e.tools.Installing = true
	e.touch()
	e.mu.Unlock()
	log.Printf("installing YouTube tools: missing %v", missingTools())
	started := time.Now()
	err := ensureTools(func(s string) {
		if !strings.Contains(s, "% of") { // skip the progress percentages
			log.Printf("tools: %s", s)
		}
		e.mu.Lock()
		e.tools.Message = s
		e.touch()
		e.mu.Unlock()
		status(s)
	})
	log.Printf("installing YouTube tools finished in %s: err=%v", time.Since(started).Round(time.Second), err)
	e.mu.Lock()
	e.tools.Installing, e.tools.Ready = false, err == nil
	e.tools.Message = ""
	if err != nil {
		e.tools.Message = err.Error()
	}
	e.touch()
	e.mu.Unlock()
	return err
}

func ytdlpVersion() string {
	ytdlpVerMu.Lock()
	defer ytdlpVerMu.Unlock()
	if ytdlpVer == "" && findTool("yt-dlp") != "" {
		if out, err := ytdlpCommand([]string{"--version"}, false).Output(); err == nil {
			ytdlpVer = strings.TrimSpace(string(out))
		}
	}
	return ytdlpVer
}

// UpdateYtdlp runs "yt-dlp -U" (YouTube changes often; staying current matters).
func (e *Engine) UpdateYtdlp() (string, error) {
	if !fileExists(filepath.Join(binDir(), exeName("yt-dlp"))) {
		return "", errors.New("YouTube support is not installed yet (it installs on the first YouTube download)")
	}
	toolsRW.Lock() // waits for running YouTube downloads
	defer toolsRW.Unlock()
	log.Printf("updating yt-dlp (%s)", ytdlpVersion())
	out, err := ytdlpCommand([]string{"-U"}, false).CombinedOutput()
	if err != nil && strings.Contains(string(out), "CERTIFICATE_VERIFY_FAILED") {
		out, err = ytdlpCommand([]string{"-U"}, true).CombinedOutput()
	}
	ytdlpVerMu.Lock()
	ytdlpVer = ""
	ytdlpVerMu.Unlock()
	os.WriteFile(filepath.Join(homeDir(), "last-update"), []byte(time.Now().Format(time.RFC3339)), 0o644)
	v := ytdlpVersion()
	log.Printf("yt-dlp update done: version %s, err=%v", v, err)
	e.mu.Lock()
	e.tools.Ytdlp = v
	e.touch()
	e.mu.Unlock()
	return strings.TrimSpace(string(out)), err
}

// AutoUpdate refreshes yt-dlp every few days.
func (e *Engine) AutoUpdate() {
	e.mu.Lock()
	e.tools.Ytdlp = ytdlpVersion()
	e.touch()
	e.mu.Unlock()
	if st, err := os.Stat(filepath.Join(homeDir(), "last-update")); err == nil && time.Since(st.ModTime()) < 72*time.Hour {
		return
	}
	if fileExists(filepath.Join(binDir(), exeName("yt-dlp"))) {
		if out, err := e.UpdateYtdlp(); err != nil {
			log.Println("yt-dlp update:", err, out)
		}
	}
}

func qualityArgs(q string) []string {
	switch q {
	case "audio":
		return []string{"-f", "ba/b", "-x", "--audio-format", "mp3", "--audio-quality", "0"}
	case "2160", "1440", "1080", "720", "480", "360":
		return []string{"-f", "bv*+ba/b", "-S", "res:" + q + ",ext:mp4:m4a", "--merge-output-format", "mp4"}
	default:
		return []string{"-f", "bv*+ba/b", "-S", "res,ext:mp4:m4a", "--merge-output-format", "mp4"}
	}
}

// ytdlpCommand prepares a yt-dlp run with deno on PATH and UTF-8 output.
// sysCerts makes yt-dlp trust the computer's certificate store (company firewalls).
func ytdlpCommand(args []string, sysCerts bool) *exec.Cmd {
	if sysCerts {
		args = append([]string{"--compat-options", "no-certifi"}, args...)
	}
	cmd := exec.Command(findTool("yt-dlp"), args...)
	cmd.Env = append(os.Environ(),
		"PATH="+binDir()+string(os.PathListSeparator)+os.Getenv("PATH"),
		"PYTHONUTF8=1", "PYTHONIOENCODING=utf-8",
	)
	if sysCerts {
		if pem := systemCertFile(); pem != "" {
			cmd.Env = append(cmd.Env, "SSL_CERT_FILE="+pem)
		}
	}
	setProcAttrs(cmd)
	return cmd
}

func (e *Engine) runYtdlp(ctx context.Context, it *Item) error {
	if len(missingTools()) > 0 {
		e.setPhase(it, "installing YouTube support (first time, about 150 MB)")
		if err := e.installTools(func(s string) { e.setPhase(it, "installing: "+s) }); err != nil {
			return errors.New("could not install YouTube support: " + err.Error())
		}
	}
	toolsRW.RLock()
	defer toolsRW.RUnlock()
	if err := os.MkdirAll(it.Dir, 0o755); err != nil {
		return err
	}
	e.setPhase(it, "starting yt-dlp")
	log.Printf("[%s] yt-dlp %s, quality %s: %s", short(it.ID), ytdlpVersion(), it.Quality, safeURL(it.URL))

	args := []string{
		"--newline", "--no-playlist", "--no-colors", "--progress", "--no-simulate", "--no-mtime",
		// Survive short connection drops inside yt-dlp; longer ones are retried by IDDM,
		// and yt-dlp continues its partial files (--continue is its default).
		"--retries", "15", "--fragment-retries", "15", "--retry-sleep", "exp=1:20", "--retry-sleep", "fragment:exp=1:20",
		"--socket-timeout", "30",
		"-P", it.Dir,
		"-o", "%(title).150B [%(id)s].%(ext)s",
		"--progress-template", "download:IDDM|%(progress.status)s|%(progress.downloaded_bytes)s|%(progress.total_bytes)s|%(progress.total_bytes_estimate)s|%(progress.speed)s|%(progress.eta)s|%(info.format_id)s",
		"--print", "before_dl:IDDMINFO|%(title)s|%(filename)s",
		"--print", "after_move:IDDMFILE|%(filepath)s",
	}
	if ff := findTool("ffmpeg"); ff != "" {
		args = append(args, "--ffmpeg-location", filepath.Dir(ff))
	}
	if kb := e.settingsCopy().SpeedLimitKB; kb > 0 {
		args = append(args, "--limit-rate", strconv.Itoa(kb)+"K")
	}
	args = append(args, qualityArgs(it.Quality)...)
	args = append(args, "--", it.URL)

	for attempt := 0; attempt < 2; attempt++ {
		errLines, err := e.ytdlpOnce(ctx, it, args, attempt == 1)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			return nil
		}
		joined := strings.Join(errLines, "\n")
		tail := errLines
		if len(tail) > 15 {
			tail = tail[len(tail)-15:]
		}
		log.Printf("[%s] yt-dlp exited with %v (system certificates=%v); last output:\n      %s", short(it.ID), err, attempt == 1, strings.Join(tail, "\n      "))
		if attempt == 0 && strings.Contains(joined, "CERTIFICATE_VERIFY_FAILED") {
			log.Printf("[%s] certificate problem: retrying with the computer's certificates", short(it.ID))
			continue // company firewall: retry trusting the computer's certificates
		}
		msg := "yt-dlp failed: " + err.Error()
		if n := len(errLines); n > 0 {
			msg = errLines[n-1]
		}
		for i := len(errLines) - 1; i >= 0; i-- {
			if strings.HasPrefix(errLines[i], "ERROR:") {
				msg = strings.TrimSpace(strings.TrimPrefix(errLines[i], "ERROR:"))
				break
			}
		}
		if strings.Contains(msg, "CERTIFICATE_VERIFY_FAILED") {
			msg = "secure connection failed (certificate not trusted). A company firewall may be blocking this site"
			return errors.New(msg)
		}
		if ytdlpTemporary(errLines) {
			return temporary("connection problem: " + msg)
		}
		return errors.New(msg)
	}
	return errors.New("yt-dlp failed")
}

func (e *Engine) ytdlpOnce(ctx context.Context, it *Item, args []string, sysCerts bool) ([]string, error) {
	cmd := ytdlpCommand(args, sysCerts)
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killTree(cmd)
		case <-stop:
		}
	}()
	defer close(stop)

	var mu sync.Mutex
	var errLines []string
	part, formatID := 0, ""
	handle := func(r io.Reader, isErr bool) {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r")
			switch {
			case strings.HasPrefix(line, "IDDM|"):
				f := strings.Split(line, "|")
				if len(f) < 8 {
					continue
				}
				mu.Lock()
				if f[7] != formatID {
					formatID = f[7]
					part++
				}
				p := part
				mu.Unlock()
				total := num(f[3])
				if total == 0 {
					total = num(f[4])
				}
				e.mu.Lock()
				it.Done, it.Size, it.Speed, it.Conns = int64(num(f[2])), int64(total), num(f[5]), 1
				it.Phase = ""
				if p > 1 {
					it.Phase = "part " + strconv.Itoa(p) // video, then audio
				}
				if f[1] == "finished" {
					it.Phase, it.Speed = "processing", 0
				}
				e.dirty = true
				e.mu.Unlock()
			case strings.HasPrefix(line, "IDDMINFO|"):
				parts := strings.SplitN(line, "|", 3)
				if len(parts) == 3 {
					e.mu.Lock()
					it.Title, it.Name = parts[1], filepath.Base(parts[2])
					e.touch()
					e.mu.Unlock()
				}
			case strings.HasPrefix(line, "IDDMFILE|"):
				p := strings.TrimPrefix(line, "IDDMFILE|")
				e.mu.Lock()
				it.Path, it.Name = p, filepath.Base(p)
				if st, err := os.Stat(p); err == nil {
					it.Size, it.Done = st.Size(), st.Size()
				}
				e.touch()
				e.mu.Unlock()
			case isErr && line != "":
				mu.Lock()
				errLines = append(errLines, line)
				if len(errLines) > 40 {
					errLines = errLines[1:]
				}
				mu.Unlock()
			}
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); handle(stdout, false) }()
	go func() { defer wg.Done(); handle(stderr, true) }()
	wg.Wait()
	err := cmd.Wait()
	mu.Lock()
	defer mu.Unlock()
	return errLines, err
}

func num(s string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0
	}
	return f
}

var fragmentRe = regexp.MustCompile(`\.(part|ytdl|temp)$|\.part-Frag\d+|\.f\d+[^.]*\.\w+$`)

// cleanupYtdlpPartials removes the unfinished pieces of a deleted yt-dlp download.
func cleanupYtdlpPartials(dir, name string) {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if stem == "" {
		return
	}
	time.Sleep(time.Second) // let the stopped process release its files
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, en := range entries {
		if n := en.Name(); strings.HasPrefix(n, stem) && fragmentRe.MatchString(n) {
			os.Remove(filepath.Join(dir, n))
		}
	}
}
