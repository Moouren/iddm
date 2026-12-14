package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type byteRange struct{ Length, Offset int64 }

type hlsKey struct {
	Method, URL, IV, Format string
}

type hlsSeg struct {
	URL   string
	Seq   int64
	Key   *hlsKey
	Map   *hlsMap
	Range *byteRange
}

type hlsMap struct {
	URL   string
	Range *byteRange
}

type hlsVariant struct {
	URL        string
	Bandwidth  int
	Resolution string
	AudioURL   string
}

type hlsMedia struct {
	Segs    []hlsSeg
	EndList bool
	DRM     bool
	FMP4    bool
}

func hlsAttrs(s string) map[string]string {
	out := map[string]string{}
	for len(s) > 0 {
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			break
		}
		k := strings.TrimSpace(s[:eq])
		s = s[eq+1:]
		var v string
		if strings.HasPrefix(s, `"`) {
			end := strings.IndexByte(s[1:], '"')
			if end < 0 {
				v, s = s[1:], ""
			} else {
				v, s = s[1:end+1], s[end+2:]
			}
		} else if c := strings.IndexByte(s, ','); c >= 0 {
			v, s = s[:c], s[c:]
		} else {
			v, s = s, ""
		}
		out[k] = v
		s = strings.TrimPrefix(s, ",")
	}
	return out
}

func resolveURL(ref, base string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return b.ResolveReference(r).String()
}

func parseRange(s string, last int64) *byteRange {
	if s == "" {
		return nil
	}
	parts := strings.SplitN(s, "@", 2)
	l, _ := strconv.ParseInt(parts[0], 10, 64)
	off := last
	if len(parts) == 2 {
		off, _ = strconv.ParseInt(parts[1], 10, 64)
	}
	return &byteRange{Length: l, Offset: off}
}

// parseHLS returns either the variants of a master playlist or a media playlist.
func parseHLS(text, base string) ([]hlsVariant, *hlsMedia, error) {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "#EXTM3U") {
		return nil, nil, errors.New("not an HLS playlist")
	}
	isMaster := false
	for _, l := range lines {
		if strings.HasPrefix(l, "#EXT-X-STREAM-INF") {
			isMaster = true
			break
		}
	}
	if isMaster {
		audio := map[string]string{} // group -> URL (default preferred)
		var vs []hlsVariant
		var groups []string
		for i := 0; i < len(lines); i++ {
			l := lines[i]
			switch {
			case strings.HasPrefix(l, "#EXT-X-MEDIA:"):
				a := hlsAttrs(l[13:])
				if a["TYPE"] == "AUDIO" && a["URI"] != "" {
					if _, ok := audio[a["GROUP-ID"]]; !ok || a["DEFAULT"] == "YES" {
						audio[a["GROUP-ID"]] = resolveURL(a["URI"], base)
					}
				}
			case strings.HasPrefix(l, "#EXT-X-STREAM-INF:"):
				a := hlsAttrs(l[18:])
				j := i + 1
				for j < len(lines) && strings.HasPrefix(lines[j], "#") {
					j++
				}
				if j >= len(lines) {
					break
				}
				bw, _ := strconv.Atoi(a["AVERAGE-BANDWIDTH"])
				if bw == 0 {
					bw, _ = strconv.Atoi(a["BANDWIDTH"])
				}
				vs = append(vs, hlsVariant{URL: resolveURL(lines[j], base), Bandwidth: bw, Resolution: a["RESOLUTION"]})
				groups = append(groups, a["AUDIO"])
				i = j
			}
		}
		for i := range vs {
			vs[i].AudioURL = audio[groups[i]]
		}
		sort.SliceStable(vs, func(a, b int) bool { return vs[a].Bandwidth > vs[b].Bandwidth })
		return vs, nil, nil
	}

	m := &hlsMedia{}
	var seq int64
	var key *hlsKey
	var mp *hlsMap
	var br string
	lastEnd := map[string]int64{}
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "#EXT-X-MEDIA-SEQUENCE:"):
			seq, _ = strconv.ParseInt(l[22:], 10, 64)
		case strings.HasPrefix(l, "#EXT-X-KEY:"):
			a := hlsAttrs(l[11:])
			if a["METHOD"] == "" || a["METHOD"] == "NONE" {
				key = nil
			} else {
				key = &hlsKey{Method: a["METHOD"], IV: a["IV"], Format: a["KEYFORMAT"]}
				if a["URI"] != "" {
					key.URL = resolveURL(a["URI"], base)
				}
				if key.Method != "AES-128" || (key.Format != "" && key.Format != "identity") || key.URL == "" {
					m.DRM = true
				}
			}
		case strings.HasPrefix(l, "#EXT-X-MAP:"):
			a := hlsAttrs(l[11:])
			mp = &hlsMap{URL: resolveURL(a["URI"], base), Range: parseRange(a["BYTERANGE"], 0)}
			m.FMP4 = true
		case strings.HasPrefix(l, "#EXT-X-BYTERANGE:"):
			br = l[17:]
		case l == "#EXT-X-ENDLIST":
			m.EndList = true
		case !strings.HasPrefix(l, "#"):
			u := resolveURL(l, base)
			var r *byteRange
			if br != "" {
				r = parseRange(br, lastEnd[u])
				lastEnd[u] = r.Offset + r.Length
				br = ""
			}
			m.Segs = append(m.Segs, hlsSeg{URL: u, Seq: seq + int64(len(m.Segs)), Key: key, Map: mp, Range: r})
		}
	}
	return nil, m, nil
}

func (e *Engine) fetchBytes(ctx context.Context, it *Item, u string, r *byteRange) ([]byte, error) {
	var last error
	for attempt := 1; attempt <= 5; attempt++ {
		req, err := e.newRequest(ctx, it, u)
		if err != nil {
			return nil, err
		}
		if r != nil {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", r.Offset, r.Offset+r.Length-1))
		}
		resp, err := httpClient.Do(req)
		if err == nil {
			var data []byte
			if resp.StatusCode/100 == 2 {
				data, err = io.ReadAll(resp.Body)
			} else {
				err = statusErr(resp)
			}
			resp.Body.Close()
			if err == nil {
				if werr := e.limiter.Wait(ctx, len(data)); werr != nil {
					return nil, werr
				}
				return data, nil
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		last = netErr(err)
		if !isTemporary(last) {
			return nil, last // retrying cannot help (expired link, not found...)
		}
		select {
		case <-time.After(time.Duration(attempt) * 700 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, last
}

func decryptAES128(data, key []byte, ivHex string, seq int64) ([]byte, error) {
	iv := make([]byte, 16)
	if ivHex != "" {
		h := strings.TrimPrefix(strings.TrimPrefix(ivHex, "0x"), "0X")
		if len(h)%2 == 1 {
			h = "0" + h
		}
		b, err := hex.DecodeString(h)
		if err != nil {
			return nil, errors.New("bad IV in playlist")
		}
		copy(iv[16-min(16, len(b)):], b[max(0, len(b)-16):])
	} else {
		for i := 15; i >= 8; i-- {
			iv[i] = byte(seq)
			seq >>= 8
		}
	}
	if len(key) != 16 {
		return nil, errors.New("bad decryption key")
	}
	if len(data)%16 != 0 || len(data) == 0 {
		return nil, errors.New("encrypted part has a bad size")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, data)
	pad := int(out[len(out)-1])
	if pad < 1 || pad > 16 || !bytes.Equal(out[len(out)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return nil, errors.New("decryption failed (wrong key?)")
	}
	return out[:len(out)-pad], nil
}

// loadMedia reads the playlist (and the chosen quality's playlist) and checks
// that the stream can be downloaded.
func (e *Engine) loadMedia(ctx context.Context, it *Item) (media *hlsMedia, mediaURL, audioURL string, err error) {
	body, err := e.fetchBytes(ctx, it, it.URL, nil)
	if err != nil {
		return nil, "", "", err
	}
	variants, media, err := parseHLS(string(body), it.URL)
	if err != nil {
		return nil, "", "", err
	}
	mediaURL = it.URL
	if variants != nil {
		if len(variants) == 0 {
			return nil, "", "", errors.New("the playlist has no video streams")
		}
		v := pickVariant(variants, it.Variant)
		log.Printf("[%s] HLS: %d qualities, using %s %d bit/s (separate audio=%v)", short(it.ID), len(variants), v.Resolution, v.Bandwidth, v.AudioURL != "")
		mediaURL, audioURL = v.URL, v.AudioURL
		if body, err = e.fetchBytes(ctx, it, mediaURL, nil); err != nil {
			return nil, "", "", err
		}
		if _, media, err = parseHLS(string(body), mediaURL); err != nil {
			return nil, "", "", err
		}
	}
	if media == nil || len(media.Segs) == 0 {
		return nil, "", "", errors.New("no video parts found in the playlist")
	}
	if media.DRM {
		return nil, "", "", errors.New("this stream is DRM-protected and cannot be downloaded")
	}
	if !media.EndList {
		return nil, "", "", errors.New("this is a live stream; only finished videos can be downloaded")
	}
	return media, mediaURL, audioURL, nil
}

// pickVariant finds the chosen quality. Links with a fresh token (after
// "Refresh download address") differ only in the query, so the path is
// compared too; otherwise the first (best) quality is used.
func pickVariant(variants []hlsVariant, want string) hlsVariant {
	for _, x := range variants {
		if x.URL == want {
			return x
		}
	}
	if want != "" {
		path := func(u string) string { return strings.SplitN(u, "?", 2)[0] }
		for _, x := range variants {
			if path(x.URL) == path(want) {
				return x
			}
		}
	}
	return variants[0]
}

func (e *Engine) runHLS(ctx context.Context, it *Item) error {
	e.setPhase(it, "reading playlist")
	media, mediaURL, audioURL, err := e.loadMedia(ctx, it)
	if err != nil {
		return err
	}
	if audioURL != "" {
		e.queueSeparateAudio(it, audioURL)
	}
	e.mu.Lock()
	parts := it.Parts
	e.mu.Unlock()
	if parts > 0 && parts != len(media.Segs) && hasParts(it) {
		// A new link that leads to another video: never mix its pieces with ours.
		return fmt.Errorf("the link now leads to a different video (%d pieces instead of %d); the downloaded part was kept. "+
			"Use Refresh download address with the right video, or Restart", len(media.Segs), parts)
	}

	ext := ".ts"
	if media.FMP4 {
		ext = ".mp4"
	}
	e.mu.Lock()
	if it.Parts == 0 || it.Name == "" { // first start: pick the file name
		name := it.Name
		if name == "" {
			name = it.Title
		}
		if name == "" {
			name = strings.TrimSuffix(path.Base(mediaURL), path.Ext(mediaURL))
		}
		name = stripExt(sanitizeName(name)) + ext
		it.Name = filepath.Base(e.uniquePath(it.Dir, name, it))
	}
	it.Parts, it.Phase = len(media.Segs), ""
	conns := e.settings.Connections
	e.touch()
	e.mu.Unlock()

	partsDir := filepath.Join(it.Dir, it.Name+".iddm-parts")
	if err := os.MkdirAll(partsDir, 0o755); err != nil {
		return err
	}
	partPath := func(i int) string { return filepath.Join(partsDir, fmt.Sprintf("%06d", i)) }

	// Parts already on disk (from before a pause) count as done.
	var todo []int
	var have int
	var haveBytes int64
	for i := range media.Segs {
		if st, err := os.Stat(partPath(i)); err == nil && (st.Size() > 0 || media.Segs[i].Range != nil) {
			have++
			haveBytes += st.Size()
		} else {
			todo = append(todo, i)
		}
	}
	e.mu.Lock()
	it.PartsOK, it.Done, it.lastDone = have, haveBytes, haveBytes
	encrypted := len(media.Segs) > 0 && media.Segs[0].Key != nil
	log.Printf("[%s] HLS: %d parts (%d already on disk), encrypted=%v, fmp4=%v, %d connections", short(it.ID), len(media.Segs), have, encrypted, media.FMP4, conns)
	e.mu.Unlock()

	keys := map[string][]byte{}
	var keyMu sync.Mutex
	getKey := func(u string) ([]byte, error) {
		keyMu.Lock()
		defer keyMu.Unlock()
		if k, ok := keys[u]; ok {
			return k, nil
		}
		k, err := e.fetchBytes(ctx, it, u, nil)
		if err == nil {
			keys[u] = k
		}
		return k, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan int)
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	for w := 0; w < conns; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				s := media.Segs[i]
				data, err := e.fetchBytes(ctx, it, s.URL, s.Range)
				if err == nil && s.Key != nil {
					var k []byte
					if k, err = getKey(s.Key.URL); err == nil {
						data, err = decryptAES128(data, k, s.Key.IV, s.Seq)
					}
				}
				if err == nil {
					err = writeFileSynced(partPath(i), data)
				}
				if err != nil {
					if ctx.Err() == nil {
						errOnce.Do(func() { firstErr = err; cancel() })
					}
					continue
				}
				e.mu.Lock()
				it.PartsOK++
				it.Done += int64(len(data))
				it.Size = it.Done / int64(it.PartsOK) * int64(it.Parts) // estimate
				e.dirty = true
				e.mu.Unlock()
			}
		}()
	}
	e.mu.Lock()
	it.Conns = conns
	e.mu.Unlock()
feed:
	for _, i := range todo {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Join everything into one file.
	e.setPhase(it, "joining parts")
	temp := filepath.Join(it.Dir, it.Name+".iddm")
	out, err := os.Create(temp)
	if err != nil {
		return err
	}
	var lastMap string
	for i, s := range media.Segs {
		if s.Map != nil {
			id := s.Map.URL
			if s.Map.Range != nil {
				id += "@" + strconv.FormatInt(s.Map.Range.Offset, 10)
			}
			if id != lastMap {
				init, err := e.fetchBytes(ctx, it, s.Map.URL, s.Map.Range)
				if err != nil {
					out.Close()
					return err
				}
				out.Write(init)
				lastMap = id
			}
		}
		in, err := os.Open(partPath(i))
		if err != nil {
			out.Close()
			return err
		}
		_, err = io.Copy(out, in)
		in.Close()
		if err != nil {
			out.Close()
			return fmt.Errorf("cannot write to disk: %w", err)
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	os.RemoveAll(partsDir)
	if st, err := os.Stat(temp); err == nil {
		e.mu.Lock()
		it.Size, it.Done = st.Size(), st.Size()
		e.mu.Unlock()
	}
	return e.finish(it, temp)
}

// Some sites send audio as its own stream: download it next to the video.
// hasParts reports whether pieces of this stream are already on disk.
func hasParts(it *Item) bool {
	ents, err := os.ReadDir(filepath.Join(it.Dir, it.Name+".iddm-parts"))
	return err == nil && len(ents) > 0
}

func (e *Engine) queueSeparateAudio(it *Item, audioURL string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if it.Extra {
		return
	}
	it.Extra = true
	name := it.Name
	if name == "" {
		name = it.Title
	}
	name = strings.TrimSuffix(name, filepath.Ext(name))
	if name == "" {
		name = "video"
	}
	h := map[string]string{}
	for k, v := range it.Headers {
		h[k] = v
	}
	audio := &Item{
		ID: newID(), Kind: "hls", URL: audioURL, Name: name + " (audio).ts", Title: it.Title,
		Dir: it.Dir, Size: -1, Status: "queued", Added: time.Now(), Headers: h,
	}
	for i, x := range e.items {
		if x == it {
			e.items = append(e.items[:i+1], append([]*Item{audio}, e.items[i+1:]...)...)
			break
		}
	}
	e.touch()
}

// writeFileSynced writes a finished part so that it survives a power cut:
// flushed to disk first, then renamed into place.
func writeFileSynced(p string, data []byte) error {
	tmp := p + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("cannot write to disk: %w", err)
	}
	return os.Rename(tmp, p)
}
