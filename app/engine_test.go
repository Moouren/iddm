package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("IDDM_CRASH_CHILD") == "1" {
		os.Exit(m.Run()) // keeps the IDDM_HOME the parent test chose
	}
	home, _ := os.MkdirTemp("", "iddm-test-home")
	os.Setenv("IDDM_HOME", home)
	os.Setenv("IDDM_NO_WINDOW", "1")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

// rangeServer serves data with Range support and records the ranges asked for.
type rangeServer struct {
	*httptest.Server
	mu     sync.Mutex
	ranges []string
}

func newRangeServer(t *testing.T, name string, data []byte, h func(w http.ResponseWriter, r *http.Request)) *rangeServer {
	rs := &rangeServer{}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs.mu.Lock()
		rs.ranges = append(rs.ranges, r.Header.Get("Range"))
		rs.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		http.ServeContent(w, r, name, time.Unix(1700000000, 0), bytes.NewReader(data))
	}))
	t.Cleanup(rs.Close)
	return rs
}

func (rs *rangeServer) seen() []string {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return append([]string(nil), rs.ranges...)
}

func newTestEngine(t *testing.T, mod func(*Settings)) *Engine {
	t.Helper()
	os.Remove(filepath.Join(homeDir(), "downloads.json"))
	e := NewEngine()
	s := defaultSettings()
	s.Dir = t.TempDir()
	if mod != nil {
		mod(&s)
	}
	if err := e.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	return e
}

func addOne(t *testing.T, e *Engine, req AddRequest) string {
	t.Helper()
	items, err := e.Add(req)
	if err != nil {
		t.Fatal(err)
	}
	return items[0].ID
}

func item(e *Engine, id string) Item {
	for _, it := range e.Snapshot().Items {
		if it.ID == id {
			return it
		}
	}
	return Item{}
}

func waitFor(t *testing.T, e *Engine, id string, what string, ok func(Item) bool) Item {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		it := item(e, id)
		if ok(it) {
			return it
		}
		if it.Status == "failed" && !strings.Contains(what, "fail") {
			t.Fatalf("download failed while waiting for %s: %s", what, it.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; item: %+v", what, item(e, id))
	return Item{}
}

func completed(it Item) bool { return it.Status == "completed" }

func checkFile(t *testing.T, it Item, want []byte) {
	t.Helper()
	got, err := os.ReadFile(it.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: content differs (got %d bytes, want %d)", it.Path, len(got), len(want))
	}
	if _, err := os.Stat(it.Path + ".iddm"); err == nil {
		t.Fatalf("temporary file left behind")
	}
}

func TestMultiConnectionDownload(t *testing.T) {
	data := randomBytes(6<<20 + 12345)
	srv := newRangeServer(t, "big.bin", data, nil)
	e := newTestEngine(t, func(s *Settings) { s.Connections = 6 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/files/big.bin"})
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, data)
	if it.Name != "big.bin" || !it.Resume || it.Size != int64(len(data)) {
		t.Fatalf("unexpected item: name=%q resumable=%v size=%d", it.Name, it.Resume, it.Size)
	}
	parallel := 0
	for _, r := range srv.seen() {
		if r != "" && r != "bytes=0-" {
			parallel++
		}
	}
	if parallel < 5 {
		t.Fatalf("expected at least 5 ranged connections, got %d: %v", parallel, srv.seen())
	}
}

func TestServerWithoutRangeSupport(t *testing.T) {
	data := randomBytes(3 << 20)
	srv := newRangeServer(t, "", nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		w.Write(data) // ignores Range
	})
	e := newTestEngine(t, nil)
	id := addOne(t, e, AddRequest{URL: srv.URL + "/get?id=7"})
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, data)
	if it.Resume {
		t.Fatal("should not be resumable")
	}
	if it.Name != "get.zip" {
		t.Fatalf("name from content type: got %q", it.Name)
	}
}

func TestPauseAndResume(t *testing.T) {
	data := randomBytes(6 << 20)
	srv := newRangeServer(t, "video.mp4", data, nil)
	e := newTestEngine(t, func(s *Settings) { s.SpeedLimitKB = 2048; s.Connections = 4 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/video.mp4"})
	waitFor(t, e, id, "some progress", func(it Item) bool { return it.Done > 1<<20 })
	if err := e.Action(id, "pause"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	paused := item(e, id)
	if paused.Status != "paused" || paused.Done == 0 || paused.Done >= int64(len(data)) {
		t.Fatalf("bad paused state: %s done=%d", paused.Status, paused.Done)
	}
	before := len(srv.seen())
	s := e.settingsCopy()
	s.SpeedLimitKB = 0
	e.SetSettings(s)
	if err := e.Action(id, "resume"); err != nil {
		t.Fatal(err)
	}
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, data)
	for _, r := range srv.seen()[before:] {
		if r == "bytes=0-" {
			t.Fatalf("resume started over instead of continuing: %v", srv.seen()[before:])
		}
	}
}

func TestQuickResumeAndRestartDoNotCollide(t *testing.T) {
	data := randomBytes(5 << 20)
	srv := newRangeServer(t, "a.bin", data, nil)
	e := newTestEngine(t, func(s *Settings) { s.SpeedLimitKB = 4096 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/a.bin"})
	waitFor(t, e, id, "some progress", func(it Item) bool { return it.Done > 0 })
	// pause + resume, then restart, all while the first run is still stopping
	e.Action(id, "pause")
	e.Action(id, "resume")
	e.Action(id, "restart")
	s := e.settingsCopy()
	s.SpeedLimitKB = 0
	e.SetSettings(s)
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, data)
}

func TestDeleteRemovesPartialFile(t *testing.T) {
	data := randomBytes(4 << 20)
	srv := newRangeServer(t, "del.bin", data, nil)
	e := newTestEngine(t, func(s *Settings) { s.SpeedLimitKB = 512 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/del.bin"})
	it := waitFor(t, e, id, "some progress", func(it Item) bool { return it.Done > 0 })
	temp := filepath.Join(it.Dir, it.Name+".iddm")
	if _, err := os.Stat(temp); err != nil {
		t.Fatal("expected a temporary file while downloading")
	}
	e.Action(id, "delete")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(temp); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("partial file was not removed")
}

func TestFileNames(t *testing.T) {
	cases := []struct {
		disp, path, ctype, title, want string
	}{
		{`attachment; filename="report final.pdf"`, "/x", "", "", "report final.pdf"},
		{`attachment; filename*=UTF-8''%C3%A9t%C3%A9.zip`, "/x", "", "", "été.zip"},
		{`attachment; filename="..\..\evil.exe"`, "/x", "", "", "evil.exe"},
		{"", "/dir/My%20File.mkv", "", "", "My File.mkv"},
		{"", "/watch", "video/mp4", "Holiday", "Holiday.mp4"},
		{"", "/", "", "", "download"},
	}
	for _, c := range cases {
		resp := &http.Response{Header: http.Header{}, Request: &http.Request{}}
		resp.Request.URL, _ = resp.Request.URL.Parse("http://example.com" + c.path)
		resp.Header.Set("Content-Disposition", c.disp)
		resp.Header.Set("Content-Type", c.ctype)
		if got := filenameFor(resp, c.title); got != c.want {
			t.Errorf("filenameFor(%q, %q) = %q, want %q", c.disp, c.path, got, c.want)
		}
	}
	if !sameSite("https://cdn.site.com/a", "https://site.com/x") || sameSite("https://evil.com/a", "https://site.com/x") || sameSite("https://notsite.com/", "https://site.com/") {
		t.Error("sameSite is wrong")
	}
	for in, want := range map[string]string{"clip.mp4": "clip", "Episode 1.5": "Episode 1.5", "a.tar.gz": "a.tar", "noext": "noext"} {
		if got := stripExt(in); got != want {
			t.Errorf("stripExt(%q) = %q, want %q", in, got, want)
		}
	}
}

func encryptAES(plain, key []byte, seq int64) []byte {
	pad := 16 - len(plain)%16
	plain = append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	iv := make([]byte, 16)
	binary.BigEndian.PutUint64(iv[8:], uint64(seq))
	block, _ := aes.NewCipher(key)
	out := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, plain)
	return out
}

func TestHLSWithEncryptionAndMasterPlaylist(t *testing.T) {
	key := randomBytes(16)
	parts := [][]byte{randomBytes(100000), randomBytes(70001), randomBytes(5)}
	mux := http.NewServeMux()
	mux.HandleFunc("/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=500000,RESOLUTION=640x360\nlow/index.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\nhigh/index.m3u8\n")
	})
	mux.HandleFunc("/high/index.m3u8", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:7\n#EXT-X-KEY:METHOD=AES-128,URI=\"/key.bin\"\n")
		for i := range parts {
			fmt.Fprintf(&b, "#EXTINF:4.0,\nseg%d.ts\n", i)
		}
		b.WriteString("#EXT-X-ENDLIST\n")
		fmt.Fprint(w, b.String())
	})
	mux.HandleFunc("/low/index.m3u8", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "wrong variant", 500) })
	mux.HandleFunc("/key.bin", func(w http.ResponseWriter, r *http.Request) { w.Write(key) })
	for i, p := range parts {
		enc := encryptAES(p, key, int64(7+i))
		mux.HandleFunc(fmt.Sprintf("/high/seg%d.ts", i), func(w http.ResponseWriter, r *http.Request) { w.Write(enc) })
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	e := newTestEngine(t, nil)
	id := addOne(t, e, AddRequest{URL: srv.URL + "/master.m3u8", Title: "My Show 1.5"})
	it := waitFor(t, e, id, "completion", completed)
	if it.Kind != "hls" || it.Name != "My Show 1.5.ts" {
		t.Fatalf("kind=%s name=%q", it.Kind, it.Name)
	}
	checkFile(t, it, bytes.Join(parts, nil))
	if _, err := os.Stat(it.Path + ".iddm-parts"); err == nil {
		t.Fatal("parts folder left behind")
	}
}

func TestLiveAndDRMStreamsAreRefused(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/live.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:4,\na.ts\n")
	})
	mux.HandleFunc("/drm.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://x\"\n#EXTINF:4,\na.ts\n#EXT-X-ENDLIST\n")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	e := newTestEngine(t, nil)
	for path, want := range map[string]string{"/live.m3u8": "live", "/drm.m3u8": "DRM"} {
		id := addOne(t, e, AddRequest{URL: srv.URL + path})
		it := waitFor(t, e, id, "failure", func(it Item) bool { return it.Status == "failed" })
		if !strings.Contains(it.Error, want) {
			t.Errorf("%s: error %q should mention %q", path, it.Error, want)
		}
	}
}

func TestGuardBlocksOtherWebsites(t *testing.T) {
	s := NewServer(newTestEngine(t, nil))
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	h := s.guard(ok)
	host := fmt.Sprintf("127.0.0.1:%d", Port)
	cases := []struct {
		name, host, origin, ctype, method string
		want                              int
	}{
		{"own window", host, "http://" + host, "application/json", "POST", 200},
		{"extension", host, "chrome-extension://" + extensionIDs[0], "application/json", "POST", 200},
		{"no origin GET", host, "", "", "GET", 200},
		{"other website", host, "https://evil.example", "application/json", "POST", 403},
		{"other extension", host, "chrome-extension://abcdefghijklmnopabcdefghijklmnop", "application/json", "POST", 403},
		{"dns rebinding", "evil.example:47213", "", "", "GET", 403},
		{"form post", host, "", "text/plain", "POST", 415},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, "/api/add", strings.NewReader("{}"))
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.ctype != "" {
			r.Header.Set("Content-Type", c.ctype)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, w.Code, c.want)
		}
	}
}

func TestWindowsProxySetting(t *testing.T) {
	if p := parseProxyServer("proxy.corp:8080"); p[""] != "proxy.corp:8080" {
		t.Errorf("single proxy: %v", p)
	}
	p := parseProxyServer("http=web:80;https=secure:443;ftp=f:21")
	if p["http"] != "web:80" || p["https"] != "secure:443" {
		t.Errorf("per-protocol proxy: %v", p)
	}
}

// A real crash (a panic nobody catches) must end up in logs/crash.log, and the
// next start must keep it as crash-<time>.log and tell the window about it.
func TestCrashIsRecordedAndReportedNextStart(t *testing.T) {
	if os.Getenv("IDDM_CRASH_CHILD") == "1" {
		setupLogging("", true)
		setupCrashOutput()
		done := make(chan bool)
		go func() { panic("test crash in a download goroutine") }()
		<-done
		return
	}
	home := t.TempDir()
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "-test.run=TestCrashIsRecordedAndReportedNextStart")
	cmd.Env = append(os.Environ(), "IDDM_CRASH_CHILD=1", "IDDM_HOME="+home)
	if err := cmd.Run(); err == nil {
		t.Fatal("the child should have crashed")
	}
	data, _ := os.ReadFile(filepath.Join(home, "logs", "crash.log"))
	if !strings.Contains(string(data), "test crash in a download goroutine") || !strings.Contains(string(data), "goroutine") {
		t.Fatalf("crash.log does not hold the crash: %q", data)
	}

	old := os.Getenv("IDDM_HOME")
	os.Setenv("IDDM_HOME", home)
	defer os.Setenv("IDDM_HOME", old)
	setupCrashOutput() // the next start
	// The app keeps crash.log open on purpose; let go of it so Windows can
	// remove the test folder.
	defer debug.SetCrashOutput(nil, debug.CrashOptions{})
	if c := takeLastCrash(); !strings.HasPrefix(c, "crash-") {
		t.Fatalf("next start did not notice the crash: %q", c)
	}
	if len(crashFiles()) != 1 {
		t.Fatalf("expected one kept crash report, got %v", crashFiles())
	}
	crashSeen()
	if takeLastCrash() != "" {
		t.Fatal("dismissing did not clear the notice")
	}
}

func TestPanicInDownloadFailsOnlyThatDownload(t *testing.T) {
	var got string
	func() {
		defer recoverRun("test", func(msg string) { got = msg })
		var m map[string]int
		m["x"] = 1 // nil map write panics
	}()
	if !strings.Contains(got, "nil map") {
		t.Fatalf("panic not turned into an error: %q", got)
	}
}

func TestReportHasNoSecrets(t *testing.T) {
	e := newTestEngine(t, nil)
	e.Add(AddRequest{URL: "http://127.0.0.1:1/file.zip?token=SECRET123", Cookie: "session=COOKIE456", Paused: true})
	r := e.Diagnostics()
	for _, bad := range []string{"SECRET123", "COOKIE456"} {
		if strings.Contains(r, bad) {
			t.Errorf("report leaks %s", bad)
		}
	}
	if !strings.Contains(r, "http://127.0.0.1:1/file.zip?…") || !strings.Contains(r, "IDDM "+Version) {
		t.Errorf("report misses expected lines:\n%s", r)
	}
	if got := safeURL("https://a.com/x?sig=1#f"); got != "https://a.com/x?…" {
		t.Errorf("safeURL = %q", got)
	}
}

func TestLogEntriesCannotBeFaked(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := entryWriter{f}
	w.Write([]byte("2026/01/01 added \"evil\n2026/01/01 [fake] completed\r\".mp4\n"))
	data, _ := os.ReadFile(f.Name())
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[1], "  ") || strings.Contains(string(data), "\r") {
		t.Fatalf("a line break in a value must not start a new entry: %q", data)
	}
}
