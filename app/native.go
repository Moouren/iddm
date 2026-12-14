package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
	"log"
	"os"
	"time"
)

// runNativeHost is what the browser starts (Chrome native messaging). Its only
// job is to start the real IDDM app if it is not running, then exit; the
// extension then talks to the app directly over http://127.0.0.1.
func runNativeHost() {
	r := bufio.NewReader(os.Stdin)
	for {
		var n uint32
		if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
			return
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return
		}
		var msg struct {
			Type string `json:"type"`
		}
		json.Unmarshal(buf, &msg)
		ok := appRunning()
		if !ok && msg.Type == "launch" {
			log.Printf("browser asked to start IDDM")
			self, err := os.Executable()
			if err == nil {
				err = startDetached(self, "--background")
			}
			if err != nil {
				log.Printf("could not start IDDM: %v", err)
			} else {
				for i := 0; i < 40 && !ok; i++ {
					time.Sleep(250 * time.Millisecond)
					ok = appRunning()
				}
				log.Printf("IDDM started: %v", ok)
			}
		}
		reply, _ := json.Marshal(map[string]any{"ok": ok, "version": Version})
		binary.Write(os.Stdout, binary.LittleEndian, uint32(len(reply)))
		os.Stdout.Write(reply)
	}
}
