package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
)

// HTTP の受け口。組んだ denpa しか通さない (証明書の指紋で見分ける)。
// POST /denpa/pair だけは組む前の相手からも受ける。

type agent struct {
	cfg      config
	tls      *tlsState
	log      *logger
	hub      *eventHub
	channels *channelStore
	tuner    *tunerManager
	cardID   string
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (a *agent) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /denpa/pair", a.handlePair)
	mux.Handle("DELETE /denpa/pair", a.gate(http.HandlerFunc(a.handleUnpair)))
	mux.Handle("GET /denpa/about", a.gate(http.HandlerFunc(a.handleAbout)))
	mux.Handle("GET /denpa/tuners", a.gate(http.HandlerFunc(a.handleTuners)))
	mux.Handle("PUT /denpa/tuners", a.gate(http.HandlerFunc(a.handlePutTuners)))
	mux.Handle("GET /denpa/stream", a.gate(http.HandlerFunc(a.tuner.handleStream)))
	mux.Handle("GET /denpa/channels", a.gate(http.HandlerFunc(a.handleGetChannels)))
	mux.Handle("PUT /denpa/channels", a.gate(http.HandlerFunc(a.handlePutChannels)))
	mux.Handle("DELETE /denpa/channels", a.gate(http.HandlerFunc(a.handleDeleteChannels)))
	mux.Handle("GET /denpa/events", a.gate(http.HandlerFunc(a.hub.serveHTTP)))
	mux.Handle("GET /denpa/card", a.gate(http.HandlerFunc(a.handleCard)))
	mux.Handle("POST /denpa/card/confirm", a.gate(http.HandlerFunc(a.handleCardConfirm)))
	mux.Handle("PUT /denpa/card/readers", a.gate(http.HandlerFunc(a.handleCardReaders)))
	mux.Handle("POST /denpa/decode", a.gate(http.HandlerFunc(a.handleDecode)))
	mux.Handle("POST /denpa/raw/probe", a.gate(http.HandlerFunc(a.handleRawProbe)))
	mux.Handle("GET /denpa/logs", a.gate(http.HandlerFunc(a.handleLogs)))
	return mux
}

// gate は組んだ相手 (と自分の証明書) だけを通す。
func (a *agent) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.tls.isPaired(peerFingerprint(r)) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"paired": false,
				"error":  "この denpa は組んでいません",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *agent) handlePair(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "本文が大きすぎます"})
		return
	}
	var in struct {
		Client string `json:"client"`
		Proof  string `json:"proof"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "本文を JSON として読めません"})
		return
	}
	d := peerFingerprint(r)
	if d == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "クライアント証明書がありません"})
		return
	}
	if in.Client != d {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "証明書が名乗りと違います"})
		return
	}
	if !a.tls.checkProof(in.Proof, d) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "合言葉が違います"})
		return
	}
	if err := a.tls.addClient(d); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	a.log.logf("denpa と組みました (指紋 %s…)", d[:16])
	writeJSON(w, http.StatusOK, map[string]string{"proof": a.tls.agentProof(d)})
}

func (a *agent) handleUnpair(w http.ResponseWriter, r *http.Request) {
	d := peerFingerprint(r)
	if err := a.tls.removeClient(d); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	a.log.logf("denpa との組みを外しました (指紋 %s…)", d[:min(16, len(d))])
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (a *agent) handleAbout(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"name":       a.cfg.Name,
		"version":    a.cfg.DenpaVersion,
		"os":         "linux",
		"arch":       runtime.GOARCH,
		"runtime":    fmt.Sprintf("denpa-nasne-agent %s / Go %s / nasne-recpt1 %s", agentVersion, runtime.Version(), a.cfg.NasneURL),
		"ccidDriver": nil,
	})
}

func (a *agent) handleTuners(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"tuners":   []any{a.tuner.tunerView()},
		"detected": false,
	})
}

func (a *agent) handlePutTuners(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{
		"error": "チューナーの定義は固定です (nasne 1 台)。画面からは変えられません",
	})
}

func (a *agent) handleGetChannels(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.channels.list())
}

func (a *agent) handlePutChannels(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Channels []json.RawMessage `json:"channels"`
		Scanned  []string          `json:"scanned"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "本文を JSON として読めません"})
		return
	}
	if body.Channels == nil || len(body.Scanned) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "channels と scanned が必要です"})
		return
	}
	if len(body.Channels) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "チャンネルが 1 件もありません"})
		return
	}
	if err := a.channels.put(body.Channels, body.Scanned); err != nil {
		a.log.logf("チャンネルを保存できません: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	a.hub.emit("channels")
	writeJSON(w, http.StatusOK, a.channels.list())
}

func (a *agent) handleDeleteChannels(w http.ResponseWriter, r *http.Request) {
	typ := r.URL.Query().Get("type")
	if typ == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "type が必要です"})
		return
	}
	if err := a.channels.deleteType(typ); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	a.hub.emit("channels")
	writeJSON(w, http.StatusOK, a.channels.list())
}

// handleCard は仮のカードを名乗る。復号は選局時に nasne のファームウェアが
// 行うので実カードは無いが、カードが無いと denpa は録画・ライブの
// 振り分けの候補から外すため、1 枚あることにする (ブリッジと同じ考え方)。
func (a *agent) handleCard(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"source":  "local",
		"message": "",
		"readers": []any{map[string]any{
			"name":   "nasne の復号 (仮のカード)",
			"card":   true,
			"active": true,
			"ids":    []string{a.cardID},
			"tuners": []string{},
		}},
	})
}

func (a *agent) handleCardConfirm(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"ok":    false,
		"error": "このエージェントのカードは仮のもので、契約に答えられません。有料の番組を流している間に「復号を確かめる」で確かめてください",
	})
}

func (a *agent) handleCardReaders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{
		"error": "このエージェントのカードリーダーは仮のものです。復号は nasne が選局時に行います",
	})
}

func (a *agent) handleDecode(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"ok":    false,
		"error": "録画後の復号には対応していません (復号は選局時に nasne が行います)",
	})
}

func (a *agent) handleRawProbe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{
		"error": "このエージェントは元の TS の置き場を読みません (録画後の復号をしないため)",
	})
}

func (a *agent) handleLogs(w http.ResponseWriter, r *http.Request) {
	lines := a.log.snapshot()
	if lines == nil {
		lines = []logLine{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": lines})
}
