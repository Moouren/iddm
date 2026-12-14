package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed ui
var uiFiles embed.FS

type Server struct {
	eng     *Engine
	ln      net.Listener
	mu      sync.Mutex
	clients map[chan []byte]bool
}

func NewServer(e *Engine) *Server {
	s := &Server{eng: e, clients: map[chan []byte]bool{}}
	e.uiOpen = s.windows
	return s
}

func (s *Server) Listen() error {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", Port))
	if err != nil {
		return err
	}
	s.ln = ln
	return nil
}

func (s *Server) Serve() {
	go s.broadcaster()
	go s.eng.AutoUpdate()
	mux := http.NewServeMux()
	ui, _ := fs.Sub(uiFiles, "ui")
	mux.Handle("/", http.FileServer(http.FS(ui)))
	mux.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) {
		writeJSONResp(w, map[string]any{"app": "iddm", "version": Version})
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSONResp(w, s.eng.Snapshot())
	})
	mux.HandleFunc("/api/events", s.events)
	mux.HandleFunc("/api/add", s.post(func(r *http.Request) (any, error) {
		var req AddRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		req.Source = "window"
		if strings.HasPrefix(r.Header.Get("Origin"), "chrome-extension://") {
			req.Source = sourceExtension
		}
		items, err := s.eng.Add(req)
		if err != nil {
			return nil, err
		}
		// Like IDM: show the window when the browser hands over a download.
		if strings.HasPrefix(r.Header.Get("Origin"), "chrome-extension://") && s.eng.settingsCopy().OpenOnAdd && s.windows() == 0 {
			go openWindow()
		}
		ids := make([]string, len(items))
		for i, it := range items {
			ids[i] = it.ID
		}
		return map[string]any{"ok": true, "ids": ids}, nil
	}))
	mux.HandleFunc("/api/action", s.post(func(r *http.Request) (any, error) {
		var req struct{ ID, Action, URL string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		if req.Action == "refresh" {
			return map[string]any{"ok": true}, s.eng.Refresh(req.ID, req.URL)
		}
		return map[string]any{"ok": true}, s.eng.Action(req.ID, req.Action)
	}))
	mux.HandleFunc("/api/bulk", s.post(func(r *http.Request) (any, error) {
		var req struct{ Action string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		s.eng.Bulk(req.Action)
		return map[string]any{"ok": true}, nil
	}))
	mux.HandleFunc("/api/settings", s.post(func(r *http.Request) (any, error) {
		var st Settings
		if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, s.eng.SetSettings(st)
	}))
	mux.HandleFunc("/api/update-ytdlp", s.post(func(r *http.Request) (any, error) {
		out, err := s.eng.UpdateYtdlp()
		return map[string]any{"ok": err == nil, "output": out}, err
	}))
	mux.HandleFunc("/api/pick-folder", s.post(func(r *http.Request) (any, error) {
		var req struct{ Start string }
		json.NewDecoder(r.Body).Decode(&req)
		dir, err := pickFolder(req.Start)
		return map[string]any{"ok": err == nil, "dir": dir}, err
	}))
	mux.HandleFunc("/api/diagnostics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, s.eng.Diagnostics())
	})
	mux.HandleFunc("/api/open-logs", s.post(func(r *http.Request) (any, error) {
		return map[string]any{"ok": true}, showPath(filepath.Join(logsDir(), "iddm.log"))
	}))
	mux.HandleFunc("/api/crash-seen", s.post(func(r *http.Request) (any, error) {
		crashSeen()
		s.eng.mu.Lock()
		s.eng.touch()
		s.eng.mu.Unlock()
		return map[string]any{"ok": true}, nil
	}))
	// Errors in the window's own code end up in the log too.
	mux.HandleFunc("/api/client-log", s.post(func(r *http.Request) (any, error) {
		var req struct{ Message string }
		json.NewDecoder(r.Body).Decode(&req)
		if len(req.Message) > 2000 {
			req.Message = req.Message[:2000]
		}
		log.Printf("[window] %s", req.Message)
		return map[string]any{"ok": true}, nil
	}))
	mux.HandleFunc("/api/show", s.post(func(r *http.Request) (any, error) {
		if s.windows() > 0 {
			s.send([]byte("event: focus\ndata: {}\n\n"))
		} else {
			go openWindow()
		}
		return map[string]any{"ok": true}, nil
	}))
	mux.HandleFunc("/api/exit", s.post(func(r *http.Request) (any, error) {
		go func() {
			time.Sleep(200 * time.Millisecond)
			s.eng.Shutdown()
			log.Println("exit requested")
			os.Exit(0)
		}()
		return map[string]any{"ok": true}, nil
	}))
	srv := &http.Server{Handler: s.guard(mux), ReadHeaderTimeout: 10 * time.Second}
	if err := srv.Serve(s.ln); err != nil {
		log.Println("server:", err)
	}
}

// guard keeps other websites out: only this app's own window and the IDDM
// extension may call the API (browsers always send Origin on these requests).
func (s *Server) guard(next http.Handler) http.Handler {
	self := map[string]bool{
		fmt.Sprintf("127.0.0.1:%d", Port): true,
		fmt.Sprintf("localhost:%d", Port): true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !self[r.Host] { // blocks DNS-rebinding tricks
			log.Printf("blocked request for host %q", r.Host)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !allowedOrigin(origin) {
			log.Printf("blocked %s %s from %s", r.Method, r.URL.Path, origin)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == "POST" && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "json required", http.StatusUnsupportedMediaType)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func allowedOrigin(o string) bool {
	if o == fmt.Sprintf("http://127.0.0.1:%d", Port) || o == fmt.Sprintf("http://localhost:%d", Port) {
		return true
	}
	for _, id := range extensionIDs {
		if o == "chrome-extension://"+id {
			return true
		}
	}
	return false
}

func (s *Server) post(fn func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		res, err := fn(r)
		if err != nil {
			log.Printf("%s failed: %v", r.URL.Path, err)
			w.WriteHeader(http.StatusBadRequest)
			writeJSONResp(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSONResp(w, res)
	}
}

func writeJSONResp(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// events streams state to open windows (Server-Sent Events).
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no streaming", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ch := make(chan []byte, 4)
	s.mu.Lock()
	s.clients[ch] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.clients, ch)
		s.mu.Unlock()
	}()
	data, _ := json.Marshal(s.eng.Snapshot())
	fmt.Fprintf(w, "event: state\ndata: %s\n\n", data)
	fl.Flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case msg := <-ch:
			w.Write(msg)
			fl.Flush()
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) windows() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clients)
}

func (s *Server) send(msg []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.clients {
		select {
		case ch <- msg:
		default: // slow window: it gets the next update
		}
	}
}

func (s *Server) broadcaster() {
	for range s.eng.changed {
		data, err := json.Marshal(s.eng.Snapshot())
		if err == nil {
			s.send([]byte("event: state\ndata: " + string(data) + "\n\n"))
		}
		time.Sleep(400 * time.Millisecond) // at most ~2.5 updates per second
	}
}
