package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	minSplit    = 1 << 20 // never split pieces smaller than 1 MB
	readBuf     = 64 << 10
	stallAfter  = 30 * time.Second
	maxAttempts = 3 // per connection; after that the whole download reconnects (see resume.go)
	defaultUA   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"
)

// errChanged means the server's copy changed (its size is different now): start over.
var errChanged = errors.New("the file changed on the server")

// HTTP/1.1 only: with HTTP/2 all "connections" would share one TCP connection,
// which defeats multi-connection downloading.
var httpClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 proxyFunc(),
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 45 * time.Second,
		TLSHandshakeTimeout:   20 * time.Second,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
	},
}

func (e *Engine) newRequest(ctx context.Context, it *Item, u string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", defaultUA)
	req.Header.Set("Accept", "*/*")
	e.mu.Lock()
	for k, v := range it.Headers {
		if k == "Cookie" && !sameSite(u, it.URL) {
			continue // the browser's cookies belong to the page's site only
		}
		req.Header.Set(k, v)
	}
	e.mu.Unlock()
	return req, nil
}

// sameSite reports whether u is on the host of base, or a subdomain of it.
func sameSite(u, base string) bool {
	a, err1 := url.Parse(u)
	b, err2 := url.Parse(base)
	if err1 != nil || err2 != nil {
		return false
	}
	h, bh := strings.ToLower(a.Hostname()), strings.ToLower(b.Hostname())
	return h == bh || strings.HasSuffix(h, "."+bh)
}

func (e *Engine) runFile(ctx context.Context, it *Item) error {
	for attempt := 0; attempt < 3; attempt++ {
		err := e.fileOnce(ctx, it)
		if !errors.Is(err, errChanged) {
			return err
		}
		log.Printf("[%s] the file changed on the server: starting over", short(it.ID))
		e.mu.Lock()
		os.Remove(filepath.Join(it.Dir, it.Name+".iddm"))
		it.Segments, it.Done, it.Size = nil, 0, -1
		e.touch()
		e.mu.Unlock()
	}
	return errChanged
}

func (e *Engine) fileOnce(ctx context.Context, it *Item) error {
	e.mu.Lock()
	resuming := it.Resume && len(it.Segments) > 0 && it.Name != ""
	if resuming {
		if st, err := os.Stat(filepath.Join(it.Dir, it.Name+".iddm")); err != nil || st.Size() != it.Size {
			resuming = false // partial file is gone: start over
			log.Printf("[%s] partial file missing or wrong size (%v): starting over", short(it.ID), err)
			it.Segments, it.Done = nil, 0
		}
	}
	e.mu.Unlock()
	if resuming {
		log.Printf("[%s] resuming at %s of %s, %d pieces", short(it.ID), fmtBytes(it.Done), fmtBytes(it.Size), len(it.Segments))
		return e.segmented(ctx, it)
	}

	e.setPhase(it, "connecting")
	if err := os.MkdirAll(it.Dir, 0o755); err != nil {
		return err
	}
	req, err := e.newRequest(ctx, it, it.URL)
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes=0-")
	resp, err := httpClient.Do(req)
	if err != nil {
		return netErr(err)
	}
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		log.Printf("[%s] server answered %s %s", short(it.ID), resp.Status, resp.Header.Get("Server"))
		resp.Body.Close()
		return statusErr(resp)
	}
	size := resp.ContentLength
	resumable := false
	if resp.StatusCode == 206 {
		if total := contentRangeTotal(resp.Header.Get("Content-Range")); total > 0 {
			size, resumable = total, true
		}
	} else if size > 0 && strings.Contains(strings.ToLower(resp.Header.Get("Accept-Ranges")), "bytes") {
		// Some servers answer "bytes=0-" with the whole file but do support
		// ranges; check with a one-byte request so pausing and reconnecting work.
		resumable = e.rangeWorks(ctx, it, size)
	}

	e.mu.Lock()
	if it.Name == "" {
		it.Name = filenameFor(resp, it.Title)
	}
	orig := sanitizeName(it.Name)
	it.OrigName = orig
	if resumable && e.adoptPartial(it, orig, size) {
		e.touch()
		e.mu.Unlock()
		resp.Body.Close()
		return e.segmented(ctx, it)
	}
	it.Name = filepath.Base(e.uniquePath(it.Dir, orig, it))
	it.Size, it.Resume, it.Done, it.Phase = size, resumable, 0, ""
	log.Printf("[%s] %q: %s, resumable=%v, type=%s, final host %s", short(it.ID), it.Name, fmtBytes(size), resumable,
		resp.Header.Get("Content-Type"), resp.Request.URL.Host)
	e.touch()
	e.mu.Unlock()

	if !resumable || size < 0 {
		return e.single(ctx, it, resp)
	}
	resp.Body.Close()

	// Split the file between connections.
	e.mu.Lock()
	n := int64(e.settings.Connections)
	if size < 2*minSplit {
		n = 1
	} else if size/n < minSplit {
		n = size / minSplit
	}
	part := size / n
	it.Segments = nil
	for i := int64(0); i < n; i++ {
		s := &Segment{Start: i * part, End: (i + 1) * part}
		if i == n-1 {
			s.End = size
		}
		s.Pos, s.Synced = s.Start, s.Start
		it.Segments = append(it.Segments, s)
	}
	e.touch()
	e.mu.Unlock()

	f, err := os.OpenFile(filepath.Join(it.Dir, it.Name+".iddm"), os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		return fmt.Errorf("not enough disk space? %w", err)
	}
	f.Close()
	return e.segmented(ctx, it)
}

// segmented downloads all unfinished segments in parallel. When a connection
// finishes its piece it takes over half of the biggest remaining piece, so all
// connections stay busy until the end (like IDM's dynamic segmentation).
func (e *Engine) segmented(ctx context.Context, it *Item) error {
	temp := filepath.Join(it.Dir, it.Name+".iddm")
	f, err := os.OpenFile(temp, os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	flush := e.syncLoop(ctx, it, f)
	var wg sync.WaitGroup
	var firstErr, lastDrop error
	busy := map[*Segment]bool{}

	e.mu.Lock()
	maxConns := e.settings.Connections
	var done int64
	for _, s := range it.Segments {
		done += s.Pos - s.Start
	}
	it.Done = done
	it.lastDone = done

	var start func(s *Segment) // call with e.mu held
	start = func(s *Segment) {
		busy[s] = true
		it.Conns = len(busy)
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := e.fetchSegment(ctx, it, f, s)
			e.mu.Lock()
			defer e.mu.Unlock()
			delete(busy, s)
			it.Conns = len(busy)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				if isTemporary(err) && len(busy) > 0 {
					// The other connections carry on; this piece waits for a free one.
					lastDrop = err
					if isBusy(err) && maxConns > len(busy) {
						maxConns = len(busy)
						log.Printf("[%s] the server allows fewer connections: continuing with %d", short(it.ID), maxConns)
					} else {
						log.Printf("[%s] one connection lost (%v); %d still running", short(it.ID), err, len(busy))
					}
					return
				}
				if firstErr == nil {
					firstErr = err
				}
				cancel()
				return
			}
			// Take up to the allowed number of connections again: idle
			// unfinished pieces first, then halves of the largest busy one.
			for len(busy) < maxConns {
				var next *Segment
				for _, o := range it.Segments {
					if !busy[o] && o.Pos < o.End {
						next = o
						break
					}
				}
				if next == nil {
					next = splitLargest(it, busy)
				}
				if next == nil {
					break
				}
				start(next)
			}
		}()
	}
	for _, s := range it.Segments {
		if len(busy) >= maxConns {
			break
		}
		if s.Pos < s.End {
			start(s)
		}
	}
	// Resumed with fewer pieces than connections: split to use them all.
	for len(busy) < maxConns {
		ns := splitLargest(it, busy)
		if ns == nil {
			break
		}
		start(ns)
	}
	e.mu.Unlock()

	wg.Wait()
	flush() // positions are now safe on disk, whatever happens next
	if ctx.Err() != nil && firstErr == nil {
		return context.Canceled
	}
	if firstErr != nil {
		return firstErr
	}
	e.mu.Lock()
	for _, s := range it.Segments {
		if s.Pos < s.End {
			e.mu.Unlock()
			if lastDrop != nil {
				return lastDrop // every connection was lost: reconnect
			}
			return temporary("the download stopped early")
		}
	}
	e.mu.Unlock()
	f.Close()
	return e.finish(it, temp)
}

// splitLargest halves the biggest remaining busy piece (call with e.mu held).
func splitLargest(it *Item, busy map[*Segment]bool) *Segment {
	var best *Segment
	var bestLeft int64
	for _, s := range it.Segments {
		if left := s.End - s.Pos; busy[s] && left > bestLeft {
			best, bestLeft = s, left
		}
	}
	if best == nil || bestLeft < 2*minSplit {
		return nil
	}
	mid := best.Pos + bestLeft/2
	ns := &Segment{Start: mid, End: best.End, Pos: mid, Synced: mid}
	best.End = mid
	it.Segments = append(it.Segments, ns)
	return ns
}

func (e *Engine) fetchSegment(ctx context.Context, it *Item, f *os.File, s *Segment) error {
	for attempt := 1; ; attempt++ {
		e.mu.Lock()
		pos, end := s.Pos, s.End
		e.mu.Unlock()
		if pos >= end {
			return nil
		}
		err := e.fetchRange(ctx, it, f, s, pos, end)
		if err == nil {
			continue // loop re-checks whether the piece is complete
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.Printf("[%s] connection error at %s (try %d of %d): %v", short(it.ID), fmtBytes(pos), attempt, maxAttempts, err)
		if !isTemporary(err) || attempt >= maxAttempts {
			return err
		}
		select {
		case <-time.After(time.Duration(attempt*attempt) * 500 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (e *Engine) fetchRange(ctx context.Context, it *Item, f *os.File, s *Segment, pos, end int64) error {
	rctx, rcancel := context.WithCancel(ctx)
	defer rcancel()
	var stalled atomic.Bool
	watchdog := time.AfterFunc(stallAfter, func() { stalled.Store(true); rcancel() })
	defer watchdog.Stop()

	req, err := e.newRequest(rctx, it, it.URL)
	if err != nil {
		return err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", pos, end-1))
	resp, err := httpClient.Do(req)
	if err != nil {
		if stalled.Load() {
			return temporary("the server stopped sending data")
		}
		return netErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		// Not a continuation. Usually something in between answered (a network
		// login page, a firewall/proxy block page, an overloaded server), so keep
		// the downloaded part and try again later. If the server really stopped
		// supporting resume, the user can choose Restart.
		ct := resp.Header.Get("Content-Type")
		log.Printf("[%s] asked for %s but got the whole response (200, %s, %d bytes)", short(it.ID),
			fmtBytes(pos), ct, resp.ContentLength)
		if strings.Contains(strings.ToLower(ct), "text/html") {
			return temporary("got a web page instead of the file (a network login or firewall page?)")
		}
		return temporary("the server did not continue the download")
	}
	if resp.StatusCode != 206 {
		return statusErr(resp)
	}
	if total := contentRangeTotal(resp.Header.Get("Content-Range")); total > 0 && total != it.Size {
		return errChanged
	}

	buf := make([]byte, readBuf)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			watchdog.Reset(stallAfter)
			if err := e.limiter.Wait(ctx, n); err != nil {
				return err
			}
			e.mu.Lock()
			left := s.End - s.Pos
			off := s.Pos
			e.mu.Unlock()
			if left <= 0 {
				return nil // another connection took over the rest
			}
			if int64(n) > left {
				n = int(left)
			}
			if _, err := f.WriteAt(buf[:n], off); err != nil {
				return fmt.Errorf("cannot write to disk: %w", err)
			}
			e.mu.Lock()
			s.Pos += int64(n)
			it.Done += int64(n)
			e.dirty = true
			e.mu.Unlock()
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if stalled.Load() {
				return temporary("the server stopped sending data")
			}
			return netErr(rerr)
		}
	}
}

// single downloads over one connection (servers without range support).
func (e *Engine) single(ctx context.Context, it *Item, resp *http.Response) error {
	defer resp.Body.Close()
	temp := filepath.Join(it.Dir, it.Name+".iddm")
	f, err := os.Create(temp)
	if err != nil {
		return err
	}
	e.mu.Lock()
	it.Conns, it.Segments = 1, nil
	e.mu.Unlock()
	buf := make([]byte, readBuf)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if err := e.limiter.Wait(ctx, n); err != nil {
				f.Close()
				return err
			}
			if _, err := f.Write(buf[:n]); err != nil {
				f.Close()
				return fmt.Errorf("cannot write to disk: %w", err)
			}
			e.mu.Lock()
			it.Done += int64(n)
			e.dirty = true
			e.mu.Unlock()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// This server cannot resume: reconnecting downloads the file again.
			return temporary("connection lost (this server cannot resume, so the file starts again): " + friendlyNetErr(rerr).Error())
		}
	}
	f.Close()
	if it.Size > 0 && it.Done < it.Size {
		return temporary("the server closed the connection early")
	}
	e.mu.Lock()
	it.Size = it.Done
	e.mu.Unlock()
	return e.finish(it, temp)
}

func (e *Engine) finish(it *Item, temp string) error {
	e.mu.Lock()
	final := filepath.Join(it.Dir, it.Name)
	if _, err := os.Stat(final); err == nil {
		final = e.uniquePath(it.Dir, it.Name, it)
	}
	e.mu.Unlock()
	if err := os.Rename(temp, final); err != nil {
		return err
	}
	e.mu.Lock()
	it.Path, it.Name, it.Segments = final, filepath.Base(final), nil
	e.mu.Unlock()
	return nil
}

func contentRangeTotal(cr string) int64 {
	i := strings.LastIndex(cr, "/")
	if i < 0 {
		return -1
	}
	n, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64)
	if err != nil {
		return -1
	}
	return n
}

var typeExt = map[string]string{
	"video/mp4": ".mp4", "video/webm": ".webm", "video/x-matroska": ".mkv", "audio/mpeg": ".mp3",
	"audio/mp4": ".m4a", "application/pdf": ".pdf", "application/zip": ".zip",
	"application/x-msdownload": ".exe", "application/x-rar-compressed": ".rar", "application/x-7z-compressed": ".7z",
}

func filenameFor(resp *http.Response, title string) string {
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		if n := sanitizeName(filepath.Base(strings.ReplaceAll(params["filename"], `\`, "/"))); n != "" {
			return n
		}
	}
	name := ""
	if u := resp.Request.URL; u != nil {
		if p, err := url.PathUnescape(path.Base(u.Path)); err == nil && p != "/" && p != "." {
			name = sanitizeName(p)
		}
	}
	if filepath.Ext(name) == "" {
		ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if ext := typeExt[ct]; ext != "" {
			if title != "" {
				return sanitizeName(title) + ext
			}
			name += ext
		}
	}
	if name == "" {
		name = "download"
	}
	return name
}

func friendlyNetErr(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "x509") || strings.Contains(msg, "certificate"):
		return errors.New("secure connection failed (certificate not trusted). A company firewall may be blocking this site")
	case strings.Contains(msg, "no such host"):
		return errors.New("site not found (check the link or your internet connection)")
	case strings.Contains(msg, "connection refused"):
		return errors.New("the server refused the connection")
	}
	return err
}

// RateLimiter is a token bucket shared by all downloads (global speed limit).
type RateLimiter struct {
	mu     sync.Mutex
	rate   float64 // bytes per second; 0 = unlimited
	tokens float64
	last   time.Time
}

func NewRateLimiter(kb int) *RateLimiter {
	r := &RateLimiter{last: time.Now()}
	r.SetLimit(kb)
	return r
}

func (r *RateLimiter) SetLimit(kb int) {
	r.mu.Lock()
	r.rate = float64(kb) * 1024
	r.tokens = 0
	r.last = time.Now()
	r.mu.Unlock()
}

func (r *RateLimiter) Wait(ctx context.Context, n int) error {
	r.mu.Lock()
	if r.rate <= 0 {
		r.mu.Unlock()
		return nil
	}
	now := time.Now()
	r.tokens += now.Sub(r.last).Seconds() * r.rate
	if r.tokens > r.rate {
		r.tokens = r.rate // at most one second of burst
	}
	r.last = now
	r.tokens -= float64(n)
	var wait time.Duration
	if r.tokens < 0 {
		wait = time.Duration(-r.tokens / r.rate * float64(time.Second))
	}
	r.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	select {
	case <-time.After(wait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// proxyFunc uses HTTP(S)_PROXY if set, otherwise the computer's proxy
// setting (Windows: Internet Options / company policy).
func proxyFunc() func(*http.Request) (*url.URL, error) {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if os.Getenv(k) != "" {
			return http.ProxyFromEnvironment
		}
	}
	servers, bypass := systemProxy()
	if len(servers) == 0 {
		return nil
	}
	return func(r *http.Request) (*url.URL, error) {
		host := strings.ToLower(r.URL.Hostname())
		if host == "localhost" || host == "127.0.0.1" || host == "::1" {
			return nil, nil
		}
		for _, b := range bypass {
			b = strings.ToLower(strings.TrimSpace(b))
			if b == "<local>" && !strings.Contains(host, ".") {
				return nil, nil
			}
			if ok, _ := path.Match(b, host); ok && b != "" {
				return nil, nil
			}
		}
		p := servers[r.URL.Scheme]
		if p == "" {
			p = servers[""]
		}
		if p == "" {
			return nil, nil
		}
		if !strings.Contains(p, "://") {
			p = "http://" + p
		}
		return url.Parse(p)
	}
}

// parseProxyServer reads the Windows format: "host:port" or "http=h:p;https=h:p".
func parseProxyServer(v string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(v, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if k, val, ok := strings.Cut(part, "="); ok {
			out[strings.ToLower(k)] = val
		} else {
			out[""] = part
		}
	}
	return out
}

// rangeWorks checks with a one-byte request that the server sends parts of the file.
func (e *Engine) rangeWorks(ctx context.Context, it *Item, size int64) bool {
	req, err := e.newRequest(ctx, it, it.URL)
	if err != nil {
		return false
	}
	req.Header.Set("Range", "bytes=1-1")
	resp, err := httpClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	ok := resp.StatusCode == 206 && contentRangeTotal(resp.Header.Get("Content-Range")) == size
	log.Printf("[%s] server sent the whole file for bytes=0-; range check: %v", short(it.ID), ok)
	return ok
}
