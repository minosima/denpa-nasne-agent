package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// 通知 (GET /denpa/events、SSE)。denpa は tuners / channels / card の
// 通知を受けて一覧を読み直す。名前だけの通知は data: {} で送る。
// 機材の異常は fault 通知で送り、denpa が DB に残す (公式エージェントの
// Events と同じ形: 中身は {"at","text","context"}、直近のものは取って
// おいて新しい購読者にも送り直す。受ける側が時刻と文で重ねない)。

const (
	// fault の中身に添える直前の記録の範囲と行数 (公式エージェントと同じ)
	faultContextMs    = 5 * 60 * 1000
	faultContextLines = 200
	// 新しい購読者に送り直す fault の保持数 (公式エージェントと同じ)
	faultRetain = 20
)

type eventHub struct {
	mu       sync.Mutex
	subs     map[chan string]struct{}
	retained []string // fault の SSE ブロック (古い順)
}

func newEventHub() *eventHub { return &eventHub{subs: map[chan string]struct{}{}} }

// emit は名前だけの通知を送る (取っておかない)。
func (h *eventHub) emit(name string) {
	h.send(fmt.Sprintf("event: %s\ndata: {}\n\n", name), false)
}

// emitFault は機材の異常を fault 通知で送る。text は記録に残した行その
// もので、直前の記録を context に添える (faultData)。
func (h *eventHub) emitFault(lg *logger, text string) {
	data, err := json.Marshal(faultData(text, lg.snapshot(), time.Now().UnixMilli()))
	if err != nil {
		return // logLine と文字列だけなので失敗しないはず。送れなければ記録だけが残る
	}
	h.send(fmt.Sprintf("event: fault\ndata: %s\n\n", data), true)
}

func (h *eventHub) send(block string, retain bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if retain {
		h.retained = append(h.retained, block)
		if len(h.retained) > faultRetain {
			h.retained = h.retained[len(h.retained)-faultRetain:]
		}
	}
	for ch := range h.subs {
		select {
		case ch <- block:
		default: // 詰まっている購読者には落とす (denpa は保険の定期読み直しも持つ)
		}
	}
}

// subscribe は購読を登録し、取っておいた fault を先に流し込む。
func (h *eventHub) subscribe() chan string {
	ch := make(chan string, 64)
	h.mu.Lock()
	for _, block := range h.retained {
		ch <- block // 保持数は faultRetain 以下なので詰まらない
	}
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *eventHub) unsubscribe(ch chan string) {
	h.mu.Lock()
	delete(h.subs, ch)
	h.mu.Unlock()
}

func (h *eventHub) serveHTTP(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	ch := h.subscribe()
	defer h.unsubscribe(ch)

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
		case block := <-ch:
			if _, err := fmt.Fprint(w, block); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

// fault の中身 ({"at":ミリ秒,"text":"…","context":[{"at","text"},…]})。
// at は recent (古い順) の中で text と同じ行の時刻で、context はその行
// より前の faultContextMs 以内の記録 (faultContextLines 行まで、古い順)。
// 同じ行が記録に無ければ (溢れて押し出された) now を時刻にして、全部を
// 前の記録として扱う。公式エージェントの Events.FaultData の写し。

type faultPayload struct {
	At      int64     `json:"at"`
	Text    string    `json:"text"`
	Context []logLine `json:"context"`
}

func faultData(text string, recent []logLine, now int64) faultPayload {
	index := -1
	for i := len(recent) - 1; i >= 0; i-- {
		if recent[i].Text == text {
			index = i
			break
		}
	}
	at := now
	before := recent
	if index >= 0 {
		at = recent[index].At
		before = recent[:index]
	}
	context := []logLine{}
	for _, line := range before {
		if line.At >= at-faultContextMs {
			context = append(context, line)
		}
	}
	if len(context) > faultContextLines {
		context = context[len(context)-faultContextLines:]
	}
	return faultPayload{At: at, Text: text, Context: context}
}
