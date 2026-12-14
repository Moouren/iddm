package main

import (
	"archive/zip"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// toolSpec describes one download: a plain file saved as Files[0], or a zip
// archive from which Files are extracted (matched by base name).
type toolSpec struct {
	Label string
	URL   string
	Zip   bool
	Files []string
}

// findTool returns the helper's own copy of a tool, or one on PATH.
func findTool(name string) string {
	p := filepath.Join(binDir(), exeName(name))
	if fileExists(p) {
		return p
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	return ""
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Size() > 0
}

func missingTools() []string {
	var missing []string
	for _, t := range []string{"yt-dlp", "ffmpeg", "deno"} {
		if findTool(t) == "" {
			missing = append(missing, t)
		}
	}
	return missing
}

// ensureTools downloads whatever is missing into binDir.
func ensureTools(log func(string)) error {
	if err := os.MkdirAll(binDir(), 0o755); err != nil {
		return err
	}
	for _, spec := range toolSpecs() {
		have := true
		for _, f := range spec.Files {
			if findTool(strings.TrimSuffix(f, ".exe")) == "" {
				have = false
			}
		}
		if have {
			log(spec.Label + ": already installed")
			continue
		}
		if err := installTool(spec, log); err != nil {
			return fmt.Errorf("%s: %w", spec.Label, err)
		}
	}
	if m := missingTools(); len(m) > 0 {
		return fmt.Errorf("still missing: %s (install them and make sure they are on PATH)", strings.Join(m, ", "))
	}
	return nil
}

func installTool(spec toolSpec, log func(string)) error {
	tmp, err := os.CreateTemp(binDir(), "download-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := download(spec.URL, tmp, func(done, total int64) {
		if total > 0 {
			log(fmt.Sprintf("%s: %d%% of %.0f MB", spec.Label, done*100/total, float64(total)/1e6))
		}
	}); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()

	if !spec.Zip {
		dst := filepath.Join(binDir(), spec.Files[0])
		if err := os.Rename(tmp.Name(), dst); err != nil {
			return err
		}
		os.Chmod(dst, 0o755)
		log(spec.Label + ": installed")
		return nil
	}

	zr, err := zip.OpenReader(tmp.Name())
	if err != nil {
		return err
	}
	defer zr.Close()
	want := map[string]bool{}
	for _, f := range spec.Files {
		want[f] = true
	}
	for _, f := range zr.File {
		if hasDotDot(f.Name) {
			continue // never trust an archive entry that points outside its folder
		}
		base := filepath.Base(f.Name)
		if f.FileInfo().IsDir() || !want[base] {
			continue
		}
		if err := extract(f, filepath.Join(binDir(), base)); err != nil {
			return err
		}
		delete(want, base)
	}
	if len(want) > 0 {
		return fmt.Errorf("archive did not contain the expected files")
	}
	log(spec.Label + ": installed")
	return nil
}

func hasDotDot(name string) bool {
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return true
		}
	}
	return false
}

func extract(f *zip.File, dst string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.OpenFile(dst+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		out.Close()
		return err
	}
	out.Close()
	return os.Rename(dst+".new", dst)
}

func download(url string, w io.Writer, progress func(done, total int64)) error {
	client := &http.Client{Timeout: 30 * time.Minute}
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "iddm-helper/"+Version)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download failed: HTTP %d from %s", resp.StatusCode, url)
	}
	total := resp.ContentLength
	var done int64
	lastPct := int64(-1)
	buf := make([]byte, 256*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return err
			}
			done += int64(n)
			if total > 0 {
				if pct := done * 100 / total; pct/10 != lastPct/10 {
					lastPct = pct
					progress(done, total)
				}
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}
