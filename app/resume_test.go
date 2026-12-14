package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// dropConn closes the client's connection abruptly, like a network failure.
// Anything already written is sent first.
func dropConn(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if c, _, err := hj.Hijack(); err == nil {
			c.Close()
		}
	}
}

// cutWriter lets `left` bytes through, then drops the connection.
type cutWriter struct {
	http.ResponseWriter
	left int
	cut  bool
}

func (c *cutWriter) Write(p []byte) (int, error) {
	if c.cut {
		return 0, http.ErrHandlerTimeout
	}
	if len(p) > c.left {
		c.ResponseWriter.Write(p[:c.left])
		c.cut = true
		c.ResponseWriter.(http.Flusher).Flush()
		dropConn(c.ResponseWriter)
		return c.left, http.ErrHandlerTimeout
	}
	c.left -= len(p)
	return c.ResponseWriter.Write(p)
}

// countWriter counts the body bytes sent.
type countWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (c countWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// watchForFailure notes if the download is ever shown as failed.
func watchForFailure(e *Engine, id string, stop chan struct{}) *atomic.Bool {
	failed := &atomic.Bool{}
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
				if item(e, id).Status == "failed" {
					failed.Store(true)
				}
			}
		}
	}()
	return failed
}

// killWriter drops the connection mid-transfer as soon as kill() is true,
// like a cable being pulled during the download.
type killWriter struct {
	http.ResponseWriter
	kill func() bool
}

func (k killWriter) Write(p []byte) (int, error) {
	if k.kill() {
		dropConn(k.ResponseWriter)
		return 0, http.ErrHandlerTimeout
	}
	time.Sleep(30 * time.Millisecond) // about 1 MB/s per connection, so the server is the slow side
	return k.ResponseWriter.Write(p)
}

func noLimit(e *Engine) {
	s := e.settingsCopy()
	s.SpeedLimitKB = 0
	e.SetSettings(s)
}

func TestReconnectsWhenConnectionsAreCut(t *testing.T) {
	data := randomBytes(4 << 20)
	var reqs atomic.Int32
	srv := newRangeServer(t, "", nil, func(w http.ResponseWriter, r *http.Request) {
		n := reqs.Add(1)
		var out http.ResponseWriter = w
		if n > 1 && n <= 9 { // eight transfers break after 200 KB
			out = &cutWriter{ResponseWriter: w, left: 200 << 10}
		}
		http.ServeContent(out, r, "cut.bin", time.Unix(1700000000, 0), bytes.NewReader(data))
	})
	e := newTestEngine(t, func(s *Settings) { s.Connections = 4 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/cut.bin"})
	stop := make(chan struct{})
	failed := watchForFailure(e, id, stop)
	it := waitFor(t, e, id, "completion", completed)
	close(stop)
	checkFile(t, it, data)
	if failed.Load() {
		t.Fatal("the download showed as failed instead of reconnecting")
	}
	if reqs.Load() < 10 {
		t.Fatalf("expected the cut connections to be retried, only %d requests", reqs.Load())
	}
}

func TestWaitsThroughAnOutageAndContinues(t *testing.T) {
	data := randomBytes(6 << 20)
	var down atomic.Bool
	var reqs atomic.Int32
	srv := newRangeServer(t, "", nil, func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			if reqs.Add(1)%2 == 0 {
				// a network login / firewall page answers instead of the server
				w.Header().Set("Content-Type", "text/html")
				w.Write([]byte("<html>Please log in to the Wi-Fi</html>"))
				return
			}
			dropConn(w) // no network
			return
		}
		http.ServeContent(killWriter{w, down.Load}, r, "big.bin", time.Unix(1700000000, 0), bytes.NewReader(data))
	})
	e := newTestEngine(t, func(s *Settings) { s.SpeedLimitKB = 2048; s.Connections = 4 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/big.bin"})
	waitFor(t, e, id, "progress", func(it Item) bool { return it.Done > 1<<20 })

	down.Store(true)
	w := waitFor(t, e, id, "waiting to reconnect", func(it Item) bool { return it.Waiting })
	if w.Status != "downloading" || !strings.Contains(w.Phase, "Reconnecting in") {
		t.Fatalf("while offline: status=%s phase=%q", w.Status, w.Phase)
	}
	time.Sleep(3 * time.Second) // several failed reconnects
	if st := item(e, id); st.Status != "downloading" {
		t.Fatalf("gave up during the outage: %s %s", st.Status, st.Error)
	}
	before := len(srv.seen())

	down.Store(false)
	noLimit(e)
	e.Action(id, "resume") // "Resume" while waiting = reconnect now
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, data)
	for _, r := range srv.seen()[before:] {
		if r == "bytes=0-" {
			t.Fatalf("started over after the outage instead of continuing: %v", srv.seen()[before:])
		}
	}
}

func TestServerThatLimitsConnections(t *testing.T) {
	data := randomBytes(8 << 20)
	var active atomic.Int32
	srv := newRangeServer(t, "", nil, func(w http.ResponseWriter, r *http.Request) {
		if active.Add(1) > 2 {
			active.Add(-1)
			http.Error(w, "too many connections", http.StatusServiceUnavailable)
			return
		}
		defer active.Add(-1)
		http.ServeContent(w, r, "lim.bin", time.Unix(1700000000, 0), bytes.NewReader(data))
	})
	e := newTestEngine(t, func(s *Settings) { s.Connections = 8; s.SpeedLimitKB = 8192 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/lim.bin"})
	stop := make(chan struct{})
	failed := watchForFailure(e, id, stop)
	it := waitFor(t, e, id, "completion", completed)
	close(stop)
	checkFile(t, it, data)
	if failed.Load() {
		t.Fatal("refused extra connections must not fail the download")
	}
}

func TestExpiredLinkContinuesWhenAddedAgain(t *testing.T) {
	data := randomBytes(6 << 20)
	var expired atomic.Bool
	var servedB atomic.Int64
	srv := newRangeServer(t, "", nil, func(w http.ResponseWriter, r *http.Request) {
		token := r.URL.Query().Get("token")
		if token == "A" && expired.Load() {
			http.Error(w, "link expired", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="movie.mkv"`)
		var out http.ResponseWriter = w
		if token == "A" {
			out = killWriter{w, expired.Load}
		}
		if token == "B" {
			out = countWriter{w, &servedB}
		}
		http.ServeContent(out, r, "", time.Unix(1700000000, 0), bytes.NewReader(data))
	})
	e := newTestEngine(t, func(s *Settings) { s.SpeedLimitKB = 2048; s.Connections = 2 })
	oldID := addOne(t, e, AddRequest{URL: srv.URL + "/get?token=A"})
	waitFor(t, e, oldID, "progress", func(it Item) bool { return it.Done > 2<<20 })
	expired.Store(true)
	old := waitFor(t, e, oldID, "failure", func(it Item) bool { return it.Status == "failed" })
	if !strings.Contains(old.Error, "expired") {
		t.Fatalf("error should say the link expired: %q", old.Error)
	}

	// The user clicks the download on the website again: a new link for the same file.
	noLimit(e)
	newID := addOne(t, e, AddRequest{URL: srv.URL + "/get?token=B"})
	it := waitFor(t, e, newID, "completion", completed)
	checkFile(t, it, data)
	if it.Name != "movie.mkv" {
		t.Fatalf("name %q", it.Name)
	}
	if item(e, oldID).ID != "" {
		t.Fatal("the old entry should have been merged into the new one")
	}
	if got := servedB.Load(); got >= int64(len(data)) {
		t.Fatalf("the new link downloaded everything again (%d bytes)", got)
	}
}

func TestRefreshAddress(t *testing.T) {
	data := randomBytes(5 << 20)
	other := randomBytes(1 << 20)
	var expired atomic.Bool
	srv := newRangeServer(t, "", nil, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/old") && expired.Load():
			http.Error(w, "gone", http.StatusGone)
		case strings.HasPrefix(r.URL.Path, "/other"):
			http.ServeContent(w, r, "", time.Unix(1700000000, 0), bytes.NewReader(other))
		case strings.HasPrefix(r.URL.Path, "/old"):
			http.ServeContent(killWriter{w, expired.Load}, r, "", time.Unix(1700000000, 0), bytes.NewReader(data))
		default:
			http.ServeContent(w, r, "", time.Unix(1700000000, 0), bytes.NewReader(data))
		}
	})
	e := newTestEngine(t, func(s *Settings) { s.SpeedLimitKB = 2048 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/old/file.iso"})
	waitFor(t, e, id, "progress", func(it Item) bool { return it.Done > 1<<20 })
	expired.Store(true)
	waitFor(t, e, id, "failure", func(it Item) bool { return it.Status == "failed" })
	done := item(e, id).Done

	if err := e.Refresh(id, srv.URL+"/other/x.iso"); err == nil || !strings.Contains(err.Error(), "different file") {
		t.Fatalf("a link to a different file must be refused: %v", err)
	}
	if got := item(e, id); got.Done != done || got.Status != "failed" {
		t.Fatalf("refusing must keep the downloaded part: %+v", got)
	}
	noLimit(e)
	if err := e.Refresh(id, srv.URL+"/new/file.iso?sig=123"); err != nil {
		t.Fatal(err)
	}
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, data)
}

func TestContinuesAfterIDDMRestarts(t *testing.T) {
	data := randomBytes(6 << 20)
	srv := newRangeServer(t, "restart.bin", data, nil)
	e1 := newTestEngine(t, func(s *Settings) { s.SpeedLimitKB = 1024; s.Connections = 3 })
	id := addOne(t, e1, AddRequest{URL: srv.URL + "/restart.bin"})
	// wait until some progress is flushed to disk (every 3 s)
	waitFor(t, e1, id, "data on disk", func(it Item) bool {
		for _, s := range it.Segments {
			if s.Synced > s.Start {
				return true
			}
		}
		return false
	})
	e1.Shutdown() // like closing IDDM (or the PC shutting down)
	before := len(srv.seen())

	e2 := NewEngine() // IDDM starts again
	if st := item(e2, id).Status; st != "queued" {
		t.Fatalf("interrupted download should continue by itself, status %s", st)
	}
	noLimit(e2)
	e2.Pump()
	it := waitFor(t, e2, id, "completion", completed)
	checkFile(t, it, data)
	for _, r := range srv.seen()[before:] {
		if r == "bytes=0-" {
			t.Fatal("started over after the restart")
		}
	}
}

func TestPositionsAfterCrashOnlyTrustFlushedData(t *testing.T) {
	it := &Item{Kind: "file", Segments: []*Segment{
		{Start: 0, End: 100, Pos: 80, Synced: 50},
		{Start: 100, End: 200, Pos: 150, Synced: 0}, // never flushed (or saved by an older version)
		{Start: 200, End: 300, Pos: 300, Synced: 300},
	}}
	trustSynced(it)
	if it.Segments[0].Pos != 50 || it.Segments[1].Pos != 100 || it.Segments[2].Pos != 300 || it.Done != 150 {
		t.Fatalf("positions after crash: %+v %+v %+v done=%d", *it.Segments[0], *it.Segments[1], *it.Segments[2], it.Done)
	}
}

func TestServerThatOnlyRangesOnRequest(t *testing.T) {
	data := randomBytes(4 << 20)
	srv := newRangeServer(t, "", nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Header.Get("Range") == "bytes=0-" { // answers the first request with the whole file
			w.Header().Set("Content-Length", "4194304")
			w.Write(data)
			return
		}
		http.ServeContent(w, r, "", time.Unix(1700000000, 0), bytes.NewReader(data))
	})
	e := newTestEngine(t, nil)
	id := addOne(t, e, AddRequest{URL: srv.URL + "/f.bin"})
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, data)
	if !it.Resume {
		t.Fatal("should have found out the server can resume")
	}
}

func TestNonResumableServerStartsOverAfterADrop(t *testing.T) {
	data := randomBytes(2 << 20)
	var reqs atomic.Int32
	srv := newRangeServer(t, "", nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "2097152")
		if reqs.Add(1) == 1 {
			(&cutWriter{ResponseWriter: w, left: 300 << 10}).Write(data)
			return
		}
		w.Write(data)
	})
	e := newTestEngine(t, nil)
	id := addOne(t, e, AddRequest{URL: srv.URL + "/norange.bin"})
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, data)
}

func TestYtdlpNetworkErrorsAreTemporary(t *testing.T) {
	if !ytdlpTemporary([]string{"ERROR: [youtube] abc: Unable to download webpage: <urlopen error [Errno 11001] getaddrinfo failed>"}) {
		t.Error("DNS failure should be temporary")
	}
	if !ytdlpTemporary([]string{"ERROR: unable to download video data: HTTP Error 503: Service Unavailable"}) {
		t.Error("503 should be temporary")
	}
	if ytdlpTemporary([]string{"ERROR: [youtube] abc: Video unavailable. This video is private"}) {
		t.Error("a private video is not a network problem")
	}
	if ytdlpTemporary([]string{"ERROR: Unable to download webpage: HTTP Error 404: Not Found"}) {
		t.Error("404 is not a network problem")
	}
}

// noBrowser records pages IDDM would open instead of opening them.
func noBrowser(t *testing.T) *[]string {
	var opened []string
	old := openBrowser
	openBrowser = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openBrowser = old })
	return &opened
}

func TestNewLinkFromThePageContinuesTheDownload(t *testing.T) {
	opened := noBrowser(t)
	data := randomBytes(6 << 20)
	var expired atomic.Bool
	var servedB atomic.Int64
	srv := newRangeServer(t, "", nil, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("token") {
		case "A":
			if expired.Load() {
				http.Error(w, "expired", http.StatusForbidden)
				return
			}
			http.ServeContent(killWriter{w, expired.Load}, r, "", time.Unix(1700000000, 0), bytes.NewReader(data))
		case "B": // a different-looking link (other name), so only the page flow can match it
			http.ServeContent(countWriter{w, &servedB}, r, "", time.Unix(1700000000, 0), bytes.NewReader(data))
		default:
			http.ServeContent(w, r, "", time.Unix(1700000000, 0), bytes.NewReader(randomBytes(1000)))
		}
	})
	page := srv.URL + "/movies/42?lang=en"
	e := newTestEngine(t, func(s *Settings) { s.SpeedLimitKB = 2048; s.Connections = 2 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/dl/abc?token=A", Page: page, Source: sourceExtension})
	if got := item(e, id).Page; got != page {
		t.Fatalf("page not stored: %q", got)
	}
	waitFor(t, e, id, "progress", func(it Item) bool { return it.Done > 2<<20 })
	expired.Store(true)
	waitFor(t, e, id, "failure", func(it Item) bool { return it.Status == "failed" })

	if err := e.Action(id, "getlink"); err != nil {
		t.Fatal(err)
	}
	if len(*opened) != 1 || (*opened)[0] != page {
		t.Fatalf("should have opened the page, opened %v", *opened)
	}
	if !item(e, id).AwaitingLink {
		t.Fatal("should be waiting for the new link")
	}

	// Something else downloaded meanwhile is not taken for it (different size).
	other := addOne(t, e, AddRequest{URL: srv.URL + "/other.bin", Source: sourceExtension})
	if other == id {
		t.Fatal("a different file was taken as the new link")
	}

	// The user clicks the download on the page again.
	noLimit(e)
	got := addOne(t, e, AddRequest{URL: srv.URL + "/dl/xyz?token=B", Page: page, Source: sourceExtension, Cookie: "s=2"})
	if got != id {
		t.Fatal("the new link should continue the old download, not make a new one")
	}
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, data)
	e.mu.Lock()
	cookie := e.find(id).Headers["Cookie"] // the window's copy never shows cookies
	e.mu.Unlock()
	if it.AwaitingLink || cookie != "s=2" {
		t.Fatalf("awaiting=%v cookie=%q", it.AwaitingLink, cookie)
	}
	if servedB.Load() >= int64(len(data)) {
		t.Fatalf("downloaded everything again (%d bytes)", servedB.Load())
	}
}

func TestNewLinkFromThePageContinuesAVideoStream(t *testing.T) {
	noBrowser(t)
	const n = 30
	parts := make([][]byte, n)
	for i := range parts {
		parts[i] = randomBytes(40000 + i)
	}
	var expired atomic.Bool
	var servedA, servedB atomic.Int32
	mux := http.NewServeMux()
	playlist := func(token string, count int) string {
		var b strings.Builder
		b.WriteString("#EXTM3U\n#EXT-X-TARGETDURATION:4\n")
		for i := 0; i < count; i++ {
			fmt.Fprintf(&b, "#EXTINF:4.0,\nseg%d.ts?token=%s\n", i, token)
		}
		b.WriteString("#EXT-X-ENDLIST\n")
		return b.String()
	}
	allowed := func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("token") == "A" && expired.Load() {
			http.Error(w, "expired", http.StatusForbidden)
			return false
		}
		return true
	}
	mux.HandleFunc("/v/index.m3u8", func(w http.ResponseWriter, r *http.Request) {
		if allowed(w, r) {
			fmt.Fprint(w, playlist(r.URL.Query().Get("token"), n))
		}
	})
	mux.HandleFunc("/other/index.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, playlist("C", n-5)) // another video
	})
	for i := range parts {
		p := parts[i]
		mux.HandleFunc(fmt.Sprintf("/v/seg%d.ts", i), func(w http.ResponseWriter, r *http.Request) {
			if !allowed(w, r) {
				return
			}
			if r.URL.Query().Get("token") == "A" {
				if servedA.Add(1) >= 10 {
					expired.Store(true)
				}
			} else {
				servedB.Add(1)
			}
			time.Sleep(20 * time.Millisecond)
			w.Write(p)
		})
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	page := srv.URL + "/watch/7"
	e := newTestEngine(t, func(s *Settings) { s.Connections = 2 })
	id := addOne(t, e, AddRequest{URL: srv.URL + "/v/index.m3u8?token=A", Kind: "hls", Title: "Show", Page: page, Source: sourceExtension})
	old := waitFor(t, e, id, "failure", func(it Item) bool { return it.Status == "failed" })
	if !strings.Contains(old.Error, "expired") {
		t.Fatalf("error: %q", old.Error)
	}
	if err := e.Action(id, "getlink"); err != nil {
		t.Fatal(err)
	}

	// Another video on the page is not mixed in: it becomes its own download.
	otherID := addOne(t, e, AddRequest{URL: srv.URL + "/other/index.m3u8", Kind: "hls", Page: page, Source: sourceExtension, Paused: true})
	if otherID == id || !item(e, id).AwaitingLink {
		t.Fatal("a different video must not continue this download")
	}

	got := addOne(t, e, AddRequest{URL: srv.URL + "/v/index.m3u8?token=B", Kind: "hls", Page: page, Source: sourceExtension})
	if got != id {
		t.Fatal("the new stream link should continue the old download")
	}
	it := waitFor(t, e, id, "completion", completed)
	checkFile(t, it, bytes.Join(parts, nil))
	if servedB.Load() >= n {
		t.Fatalf("all %d pieces were downloaded again", servedB.Load())
	}
}

func TestPickVariantAfterNewToken(t *testing.T) {
	vs := []hlsVariant{{URL: "https://cdn/x/1080.m3u8?sig=new"}, {URL: "https://cdn/x/720.m3u8?sig=new"}}
	if v := pickVariant(vs, "https://cdn/x/720.m3u8?sig=old"); v.URL != vs[1].URL {
		t.Fatalf("picked %s", v.URL)
	}
	if v := pickVariant(vs, ""); v.URL != vs[0].URL {
		t.Fatalf("picked %s", v.URL)
	}
}

func TestGetLinkNeedsAPage(t *testing.T) {
	opened := noBrowser(t)
	e := newTestEngine(t, nil)
	id := addOne(t, e, AddRequest{URL: "http://127.0.0.1:9/file.bin", Paused: true, Page: "javascript:alert(1)"})
	if item(e, id).Page != "" {
		t.Fatal("only web pages may be stored")
	}
	if err := e.Action(id, "getlink"); err == nil || len(*opened) != 0 {
		t.Fatal("without a known page there is nothing to open")
	}
	if err := e.Action(id, "openpage"); err == nil || len(*opened) != 0 {
		t.Fatal("without a known page there is nothing to open")
	}
}

func TestFoldersMustBeFullPaths(t *testing.T) {
	e := newTestEngine(t, nil)
	if _, err := e.Add(AddRequest{URL: "http://127.0.0.1:9/a.bin", Dir: "../../somewhere", Paused: true}); err == nil {
		t.Fatal("a relative folder must be refused")
	}
	s := e.settingsCopy()
	s.Dir = "relative/dir"
	if err := e.SetSettings(s); err == nil {
		t.Fatal("a relative download folder must be refused in Settings")
	}
	// The browser extension never chooses folders: its downloads go to the Settings folder.
	id := addOne(t, e, AddRequest{URL: "http://127.0.0.1:9/b.bin", Dir: t.TempDir(), Paused: true, Source: sourceExtension})
	if got := item(e, id).Dir; got != e.settingsCopy().Dir {
		t.Fatalf("extension download went to %q", got)
	}
}

func TestArchiveEntriesWithDotDotAreSkipped(t *testing.T) {
	for name, want := range map[string]bool{
		"ffmpeg-7.1/bin/ffmpeg.exe": false,
		"../ffmpeg.exe":             true,
		`bin\..\..\ffmpeg.exe`:      true,
		"a..b/ffmpeg.exe":           false,
	} {
		if hasDotDot(name) != want {
			t.Errorf("hasDotDot(%q) = %v", name, !want)
		}
	}
}
