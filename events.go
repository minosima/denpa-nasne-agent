package main

import (
	"fmt"
	"net/http"
	"sync"
	"time"
)

// 通知 (GET /denpa/events、SSE)。denpa は tuners / channels / card の
// 通知を受けて一覧を読み直す。名前だけの通知は data: {} で送る。

type eventHub struct {
	mu   sync.Mutex
	subs map[chan string]struct{}
}

func newEventHub() *eventHub { return &eventHub{subs: map[chan string]struct{}{}} }

func (h *eventHub) emit(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- name:
		default: // 詰まっている購読者には落とす (denpa は保険の定期読み直しも持つ)
		}
	}
}

func (h *eventHub) serveHTTP(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	ch := make(chan string, 16)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}()

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		case name := <-ch:
			if _, err := fmt.Fprintf(w, "event: %s\ndata: {}\n\n", name); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}
