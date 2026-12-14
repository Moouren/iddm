package main

// Resuming "in any case", like IDM:
//
//  - Connection problems never fail a download. IDDM waits and reconnects
//    by itself (forever, until the user pauses or deletes it), and continues
//    where it stopped. "Resume" during the wait retries immediately.
//  - One failing connection does not stop the others; if the server limits
//    connections, IDDM continues with fewer.
//  - Progress on disk is crash-safe: the saved position of each piece only
//    advances after the data is flushed to disk, so a crash or power cut
//    never leaves holes in the file.
//  - Unfinished downloads continue when IDDM starts again (setting).
//  - An expired link can be replaced: click the download on the website
//    again (IDDM recognises the same file by name and size and continues),
//    or use "Refresh address" with a new link.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type errKind int

const (
	errTemporary errKind = iota + 1 // network trouble, server busy: retry
	errExpired                      // link expired or login needed: needs a new address
)

type dlError struct {
	kind errKind
	msg  string
	busy bool // the server refused an extra connection (429/503)
}

func (e *dlError) Error() string { return e.msg }

func temporary(msg string) error { return &dlError{kind: errTemporary, msg: msg} }

func isTemporary(err error) bool {
	var d *dlError
	return errors.As(err, &d) && d.kind == errTemporary
}

func isExpired(err error) bool {
	var d *dlError
	return errors.As(err, &d) && d.kind == errExpired
}

func isBusy(err error) bool {
	var d *dlError
	return errors.As(err, &d) && d.busy
}

// statusErr turns an HTTP error status into a classified error.
func statusErr(resp *http.Response) error {
	c := resp.StatusCode
	switch {
	case c == 401 || c == 403 || c == 410:
		return &dlError{kind: errExpired, msg: fmt.Sprintf("the link has expired or needs a login (%s). "+
			"Click the download on the website again and IDDM continues where it stopped, or use Refresh address", resp.Status)}
	case c == 408 || c == 425 || c == 429 || c >= 500:
		return &dlError{kind: errTemporary, msg: "the server is busy (" + resp.Status + ")", busy: c == 429 || c == 503}
	}
	return fmt.Errorf("the server answered %s", resp.Status)
}

// netErr classifies a failed connection. Everything network-related is
// temporary, including "site not found" (DNS fails while offline), except
// certificate problems, which retrying cannot fix.
func netErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	var d *dlError
	if errors.As(err, &d) {
		return err
	}
	f := friendlyNetErr(err)
	if strings.Contains(f.Error(), "certificate") {
		return f
	}
	return temporary(f.Error())
}

// retryDelay grows from 2 s to at most 20 s between reconnect attempts.
func retryDelay(attempt int) time.Duration {
	steps := []int{2, 3, 5, 10, 15, 20}
	if attempt > len(steps) {
		attempt = len(steps)
	}
	return time.Duration(steps[attempt-1]) * time.Second
}

// withRetries runs a download and keeps reconnecting after temporary errors.
func (e *Engine) withRetries(ctx context.Context, it *Item, once func() error) error {
	err := once()
	attempt := 0
	for err != nil && ctx.Err() == nil && isTemporary(err) {
		e.mu.Lock()
		if it.Done > it.lastTryDone {
			attempt = 0 // it was making progress: start the delays from the beginning
		}
		it.lastTryDone = it.Done
		attempt++
		wake := make(chan struct{}, 1)
		e.wake[it.ID] = wake
		it.Waiting, it.Speed, it.Conns = true, 0, 0
		e.mu.Unlock()

		wait := retryDelay(attempt)
		log.Printf("[%s] connection problem (try %d): %v; reconnecting in %s", short(it.ID), attempt, err, wait)
		woken := false
		for left := wait; left > 0 && ctx.Err() == nil && !woken; left -= time.Second {
			e.setPhase(it, fmt.Sprintf("%s. Reconnecting in %d s", capitalize(err.Error()), int(left.Seconds())))
			select {
			case <-time.After(time.Second):
			case <-wake:
				woken = true
				log.Printf("[%s] user: retry now", short(it.ID))
			case <-ctx.Done():
			}
		}
		e.mu.Lock()
		delete(e.wake, it.ID)
		it.Waiting = false
		e.touch()
		e.mu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		e.setPhase(it, "reconnecting")
		err = once()
	}
	return err
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// trustSynced is used when IDDM starts: a piece's position is only trusted as
// far as the data is known to be on disk (see syncLoop).
func trustSynced(it *Item) {
	if it.Kind != "file" || len(it.Segments) == 0 {
		return
	}
	var done int64
	for _, s := range it.Segments {
		if s.Synced < s.Start || s.Synced > s.End {
			s.Synced = s.Start
		}
		if s.Pos > s.Synced {
			s.Pos = s.Synced
		}
		done += s.Pos - s.Start
	}
	it.Done = done
}

// syncLoop flushes the file to disk every few seconds and only then records
// the positions as safe. It returns a function that does a final flush.
func (e *Engine) syncLoop(ctx context.Context, it *Item, f *os.File) (final func()) {
	flush := func() {
		e.mu.Lock()
		pos := make(map[*Segment]int64, len(it.Segments))
		for _, s := range it.Segments {
			pos[s] = s.Pos
		}
		e.mu.Unlock()
		if err := f.Sync(); err != nil {
			log.Printf("[%s] flushing to disk: %v", short(it.ID), err)
			return
		}
		e.mu.Lock()
		for s, p := range pos {
			if p > s.Synced {
				s.Synced = p
			}
		}
		e.dirty = true
		e.mu.Unlock()
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				flush()
			case <-stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		flush()
	}
}

// adoptPartial lets a new download of the same file continue an older,
// unfinished one (for example after its link expired). The match is by the
// server's file name and exact size. Call with e.mu held.
func (e *Engine) adoptPartial(it *Item, origName string, size int64) bool {
	for i, x := range e.items {
		if x == it || x.Kind != "file" || !x.Resume || x.Size != size || len(x.Segments) == 0 ||
			(x.Status != "paused" && x.Status != "failed") || e.running[x.ID] != nil {
			continue
		}
		name := x.OrigName
		if name == "" {
			name = x.Name
		}
		if !strings.EqualFold(name, origName) {
			continue
		}
		if st, err := os.Stat(filepath.Join(x.Dir, x.Name+".iddm")); err != nil || st.Size() != size {
			continue
		}
		it.Name, it.Dir, it.OrigName, it.Segments, it.Resume, it.Size = x.Name, x.Dir, x.OrigName, x.Segments, true, size
		var done int64
		for _, s := range it.Segments {
			done += s.Pos - s.Start
		}
		it.Done, it.lastDone, it.Phase = done, done, ""
		e.items = append(e.items[:i], e.items[i+1:]...)
		log.Printf("[%s] same file as unfinished download [%s] (%q, %s): continuing it at %s",
			short(it.ID), short(x.ID), name, fmtBytes(size), fmtBytes(done))
		return true
	}
	return false
}

// How long IDDM waits for the user to click the download again on its page.
const awaitLinkFor = 10 * time.Minute

// awaitLink makes the next download the browser hands over continue this
// one. Call with e.mu held.
func (e *Engine) awaitLink(it *Item) {
	if old := e.find(e.awaiting); old != nil {
		old.AwaitingLink = false
	}
	e.awaiting, e.awaitUntil, it.AwaitingLink = it.ID, time.Now().Add(awaitLinkFor), true
	log.Printf("[%s] user: get a new link from the page %s", short(it.ID), safeURL(it.Page))
	id, until := it.ID, e.awaitUntil
	time.AfterFunc(awaitLinkFor+time.Second, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.awaiting == id && e.awaitUntil == until {
			e.awaiting = ""
			if it := e.find(id); it != nil && it.AwaitingLink {
				it.AwaitingLink = false
				log.Printf("[%s] no new link came from the page within %s", short(id), awaitLinkFor)
				e.touch()
			}
		}
	})
}

// continueAwaiting is called for each download the browser hands over. If a
// download is waiting for a new link from its page and this one fits (same
// kind; for files the same size, for streams the same number of pieces), the
// old download continues with the new link instead of a new entry appearing.
func (e *Engine) continueAwaiting(r AddRequest) *Item {
	e.mu.Lock()
	it := e.find(e.awaiting)
	if it == nil || time.Now().After(e.awaitUntil) || it.Kind != kindFor(r.Kind, r.URL) {
		e.mu.Unlock()
		return nil
	}
	id := it.ID
	e.mu.Unlock()

	err := e.refresh(id, refreshReq{URL: r.URL, Variant: r.Variant, Page: r.Page, Headers: requestHeaders(r)})
	if err != nil {
		log.Printf("[%s] the download from the page does not fit (%v): added as a new download", short(id), err)
		return nil
	}
	return it
}

func requestHeaders(r AddRequest) map[string]string {
	h := map[string]string{}
	for k, v := range map[string]string{"Referer": r.Referer, "Cookie": r.Cookie, "User-Agent": r.UserAgent} {
		if v != "" {
			h[k] = v
		}
	}
	return h
}

type refreshReq struct {
	URL, Variant, Page string
	Headers            map[string]string // fresh cookies etc. from the browser
}

// Refresh gives a download a new address (the old link expired). The new
// link is checked first: it must point to a file of the same size, so the
// part already downloaded is never thrown away by mistake.
func (e *Engine) Refresh(id, newURL string) error {
	return e.refresh(id, refreshReq{URL: newURL})
}

func (e *Engine) refresh(id string, nr refreshReq) error {
	newURL := strings.TrimSpace(nr.URL)
	if !isWebURL(newURL) {
		return errors.New("enter a link starting with http:// or https://")
	}
	e.mu.Lock()
	it := e.find(id)
	if it == nil {
		e.mu.Unlock()
		return errors.New("download not found")
	}
	if it.Status == "completed" {
		e.mu.Unlock()
		return errors.New("this download is already complete")
	}
	probe := Item{ID: it.ID, Kind: it.Kind, URL: newURL, Variant: it.Variant, Name: it.Name, Dir: it.Dir, Headers: map[string]string{}}
	for k, v := range it.Headers {
		probe.Headers[k] = v
	}
	for k, v := range nr.Headers {
		probe.Headers[k] = v
	}
	if nr.Variant != "" {
		probe.Variant = nr.Variant
	}
	size, kind, parts := it.Size, it.Kind, it.Parts
	e.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch {
	case kind == "file" && size > 0:
		req, err := e.newRequest(ctx, &probe, newURL)
		if err != nil {
			return err
		}
		req.Header.Set("Range", "bytes=0-0")
		resp, err := httpClient.Do(req)
		if err != nil {
			return fmt.Errorf("could not check the new link: %v", friendlyNetErr(err))
		}
		resp.Body.Close()
		total := int64(-1)
		switch resp.StatusCode {
		case 206:
			total = contentRangeTotal(resp.Header.Get("Content-Range"))
		case 200:
			total = resp.ContentLength
		default:
			return fmt.Errorf("the new link does not work: %v", statusErr(resp))
		}
		if total != size {
			return fmt.Errorf("the new link is a different file (%s instead of %s); the downloaded part was kept", fmtBytes(total), fmtBytes(size))
		}
	case kind == "hls" && parts > 0:
		media, _, _, err := e.loadMedia(ctx, &probe)
		if err != nil {
			return fmt.Errorf("the new link does not work: %v", err)
		}
		if len(media.Segs) != parts {
			return fmt.Errorf("the new link is a different video (%d pieces instead of %d); the downloaded part was kept", len(media.Segs), parts)
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	it = e.find(id)
	if it == nil {
		return errors.New("download not found")
	}
	log.Printf("[%s] new address: %s", short(id), safeURL(newURL))
	if cancel := e.running[id]; cancel != nil {
		cancel() // restarts with the new link once the old run has stopped
	}
	it.URL, it.Variant, it.Headers = newURL, probe.Variant, probe.Headers
	if isWebURL(nr.Page) {
		it.Page = nr.Page
	}
	if e.awaiting == id {
		e.awaiting = ""
	}
	it.AwaitingLink = false
	it.Status, it.Error, it.Phase = "queued", "", ""
	e.touch()
	go e.Pump()
	return nil
}

// ytdlpTemporary tells network trouble apart from real failures in yt-dlp's output.
func ytdlpTemporary(lines []string) bool {
	text := strings.ToLower(strings.Join(lines, "\n"))
	for _, p := range []string{
		"timed out", "timeout", "connection reset", "connection aborted", "connection refused", "remote end closed",
		"getaddrinfo failed", "failed to resolve", "name or service not known", "temporary failure in name resolution",
		"network is unreachable", "no route to host", "incompleteread", "http error 5", "http error 429",
		"errno 10054", "errno 10060", "errno 11001", "max retries exceeded", "connectionerror",
	} {
		if strings.Contains(text, p) {
			return true
		}
	}
	return false
}

// openBrowser opens a web page in the default browser (replaced in tests).
var openBrowser = func(u string) error {
	if os.Getenv("IDDM_NO_WINDOW") != "" { // automated tests: never open real pages
		log.Printf("(test mode) would open the page %s", safeURL(u))
		return nil
	}
	return openPath(u)
}
