package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 選局の中核。nasne-recpt1 は --dual-tuner で地デジ系と衛星系 (BS/CS) を
// 同時に出せるので、本エージェントはチューナーを 2 台 (GR 用と BS/CS 用)
// として申告し、denpa の約束 (docs/agent.md「選ぶ順の約束」「共有の決まり」)
// を系統ごとに守る。系統をまたぐ同時利用は互いに干渉しない。
//
// - 同じチャンネル・同じサービス (または SI だけの利用者) は 1 本の接続を共有する
// - 優先度の高い要求は、使用中の利用者を接続ごと壊して取り上げる
// - after= の利用者は正常に終わらせて引き継ぐ
// - 最後の利用者が離れてから 5 秒は接続を残す (余韻)

const (
	lingerDuration  = 5 * time.Second
	firstDataWait   = 20 * time.Second
	headerWait      = 25 * time.Second
	sinkQueueChunks = 128
	writeTimeout    = 15 * time.Second
)

// keylessUse は鍵の要らない利用者 (番組表・ロゴ・スキャン) か。
// denpa の StreamUse の先頭の語で見分ける (epg / logo / scan)。
func keylessUse(use string) bool {
	head, _, _ := strings.Cut(use, " ")
	return head == "epg" || head == "logo" || head == "scan"
}

type streamRequest struct {
	typ      string
	channel  string
	use      string
	priority int
	service  int // -1 は無指定
	keyless  bool
	after    []string
}

type sink struct {
	use      string
	priority int
	queue    chan []byte
	stop     chan struct{}
	stopped  bool // manager のロックの下でだけ触る
	abort    atomic.Bool
}

type lease struct {
	band     string // "GR" (地デジ系) か "SAT" (衛星系)
	typ      string
	channel  string
	si       bool
	sid      int // nasne に渡したサービス ID。-1 は無指定
	sinks    map[*sink]struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	ready    chan struct{}
	done     chan struct{}
	doneOnce sync.Once
	fail     int // ready 前に失敗したときの HTTP ステータス (done が閉じるときに確定)
	failMsg  string
	linger   *time.Timer
	ended    bool
}

func (l *lease) closeDone() { l.doneOnce.Do(func() { close(l.done) }) }

type tunerManager struct {
	mu     sync.Mutex
	nasne  string // recpt1 のベース URL (末尾スラッシュ無し)
	name   string
	client *http.Client
	log    *logger
	hub    *eventHub
	dual   bool              // true なら地デジ系と衛星系を別チューナーとして申告する
	cur    map[string]*lease // band ごとの lease
}

// bandOf は放送種別から系統を返す。BS と CS は同じ衛星系を共有する。
// dual でなければ全種別が 1 系統に寄り、従来どおり 1 台として振る舞う。
func (m *tunerManager) bandOf(typ string) string {
	if !m.dual {
		return "ALL"
	}
	if typ == "GR" {
		return "GR"
	}
	return "SAT"
}

func newTunerManager(nasneBase, name string, dual bool, log *logger, hub *eventHub) *tunerManager {
	return &tunerManager{
		nasne:  strings.TrimRight(nasneBase, "/"),
		name:   name,
		client: &http.Client{},
		log:    log,
		hub:    hub,
		dual:   dual,
		cur:    map[string]*lease{},
	}
}

// compatible は、動いている lease に新しい要求を相乗りさせられるか。
// SI だけの利用者はどの lease にも相乗りできる。復号の要る利用者は、
// SI の lease には相乗りできず、サービスが一致するときだけ相乗りできる
// (サービス無指定の要求は、その lease のストリームをそのまま受け取る)。
func compatible(l *lease, req streamRequest) bool {
	if l.typ != req.typ || l.channel != req.channel {
		return false
	}
	if req.keyless {
		return true
	}
	if l.si {
		return false
	}
	if req.service == -1 {
		return true
	}
	return l.sid == req.service
}

func (m *tunerManager) closeSinkLocked(s *sink, abort bool) {
	if s.stopped {
		return
	}
	s.stopped = true
	if abort {
		s.abort.Store(true)
	}
	close(s.stop)
}

// endLeaseLocked は lease を畳む (上流を止め、cur から外す)。
func (m *tunerManager) endLeaseLocked(l *lease) {
	l.ended = true
	if l.linger != nil {
		l.linger.Stop()
		l.linger = nil
	}
	if l.cancel != nil {
		l.cancel()
	}
	if m.cur[l.band] == l {
		delete(m.cur, l.band)
	}
}

// detach は利用者を lease から外す。空になれば余韻のタイマーを始める。
func (m *tunerManager) detach(l *lease, s *sink) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := l.sinks[s]; !ok {
		return
	}
	delete(l.sinks, s)
	m.hub.emit("tuners")
	if len(l.sinks) > 0 || l.ended {
		return
	}
	l.linger = time.AfterFunc(lingerDuration, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if len(l.sinks) == 0 && m.cur[l.band] == l {
			m.log.logf("%s %s の選局を終えます (余韻が切れました)", l.typ, l.channel)
			m.endLeaseLocked(l)
			m.hub.emit("tuners")
		}
	})
}

// attach は要求を受け付け、lease と sink を返す。断るときは HTTP ステータスと理由を返す。
// opener が true のとき、呼び出し側が lease.start() を実行する義務を負う。
func (m *tunerManager) attach(req streamRequest) (*lease, *sink, bool, int, string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	band := m.bandOf(req.typ)
	cur := m.cur[band]

	// 引き継ぎ: after= の利用者はもう離れたものとして扱う
	if cur != nil && len(req.after) > 0 {
		for s := range cur.sinks {
			for _, a := range req.after {
				if s.use == a {
					m.closeSinkLocked(s, false) // 正常に終わらせる
					delete(cur.sinks, s)
				}
			}
		}
	}

	if cur != nil {
		l := cur
		if compatible(l, req) {
			if l.linger != nil {
				l.linger.Stop()
				l.linger = nil
			}
			s := newSink(req)
			l.sinks[s] = struct{}{}
			m.hub.emit("tuners")
			return l, s, false, 0, ""
		}
		// 相乗りできない。空 (余韻だけ) なら畳んで開き直す
		if len(l.sinks) == 0 {
			m.endLeaseLocked(l)
		} else {
			maxPrio := -1 << 30
			for s := range l.sinks {
				if s.priority > maxPrio {
					maxPrio = s.priority
				}
			}
			if req.priority > maxPrio {
				m.log.logf("%s %s を優先度 %d の要求が取り上げます (使用中は最大 %d)",
					l.typ, l.channel, req.priority, maxPrio)
				for s := range l.sinks {
					m.closeSinkLocked(s, true) // 取り上げた相手は接続ごと壊す
				}
				m.endLeaseLocked(l)
			} else {
				return nil, nil, false, http.StatusConflict,
					"チューナーは使用中です"
			}
		}
	}

	// 新しく開く
	ctx, cancel := context.WithCancel(context.Background())
	l := &lease{
		band:    band,
		typ:     req.typ,
		channel: req.channel,
		si:      req.keyless,
		sid:     req.service,
		sinks:   map[*sink]struct{}{},
		ctx:     ctx,
		cancel:  cancel,
		ready:   make(chan struct{}),
		done:    make(chan struct{}),
	}
	if req.keyless {
		l.sid = -1
	}
	s := newSink(req)
	l.sinks[s] = struct{}{}
	m.cur[band] = l
	m.hub.emit("tuners")
	return l, s, true, 0, ""
}

func newSink(req streamRequest) *sink {
	return &sink{
		use:      req.use,
		priority: req.priority,
		queue:    make(chan []byte, sinkQueueChunks),
		stop:     make(chan struct{}),
	}
}

// start は nasne への接続を開き、成功すれば pump を始める (opener が 1 回だけ呼ぶ)。
//
// BS で TS ID 指定 ("BS15:16625") のときは、recpt1 のスロット候補を順に開き、
// 流れてきた TS の PAT がその TS ID と一致するものを選ぶ。スロットの並びと
// TS ID の対応は放送ごとに違うので、名前からは決められないため。
func (m *tunerManager) start(l *lease) {
	base, tsid := splitTSID(l.channel)
	if l.typ == "GR" {
		base = strings.TrimPrefix(base, "T") // recpt1 は番号だけ
	}
	candidates := []string{base}
	probe := false
	if l.typ == "BS" && tsid >= 0 {
		candidates = slotCandidates(base)
		probe = len(candidates) > 1
	}
	sawNotFound := false
	for _, cand := range candidates {
		res, status, msg := m.openUpstream(l, cand)
		if status != 0 {
			if status == -1 {
				return // 畳まれた lease。失敗として数えない
			}
			if status == http.StatusNotFound && probe {
				sawNotFound = true
				continue // このスロットには放送が無い。次の候補へ
			}
			m.failLease(l, status, msg)
			return
		}
		if !probe {
			m.log.logf("%s %s を開きました (si=%v sid=%d)", l.typ, l.channel, l.si, l.sid)
			go m.pump(l, res.Body, nil)
			return
		}
		prefix, found, alive := readProbe(l.ctx, res.Body, tsid)
		if alive && found == tsid {
			m.log.logf("%s %s を開きました (実チャンネル %s, si=%v sid=%d)",
				l.typ, l.channel, cand, l.si, l.sid)
			go m.pump(l, res.Body, prefix)
			return
		}
		res.Body.Close()
		if !alive {
			// 上流が応答しない・切れた場合はスロット探しを続けても同じなので止める
			if l.ctx.Err() != nil {
				return
			}
			m.failLease(l, http.StatusBadGateway, "nasne から TS が届きません")
			return
		}
		// 別の TS が流れてきた。次のスロット候補へ
	}
	if sawNotFound {
		m.failLease(l, http.StatusInternalServerError,
			fmt.Sprintf("%s: 同期しませんでした (電波が来ていないか、その周波数に放送がありません)", m.name))
		return
	}
	m.failLease(l, http.StatusInternalServerError,
		fmt.Sprintf("%s %s: 指定の TS (%d) が見つかりませんでした", l.typ, l.channel, tsid))
}

// openUpstream は recpt1 の 1 チャンネルを開き、200 のときだけ応答を返す。
// 失敗時は lease に渡すステータスと理由を返す (404 は呼び出し側で
// 「次の候補を試す」判断に使えるよう、そのまま 404 で返す)。
func (m *tunerManager) openUpstream(l *lease, channel string) (*http.Response, int, string) {
	url := streamURL(m.nasne, l.typ, channel, l.sid, l.si)
	req, err := http.NewRequestWithContext(l.ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, http.StatusInternalServerError, err.Error()
	}
	type result struct {
		res *http.Response
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		res, err := m.client.Do(req)
		resCh <- result{res, err}
	}()
	var res *http.Response
	select {
	case r := <-resCh:
		if r.err != nil {
			if l.ctx.Err() != nil {
				return nil, -1, "" // 取り上げ等で畳まれた lease。失敗として数えない
			}
			return nil, http.StatusBadGateway, "nasne に繋がりません: " + r.err.Error()
		}
		res = r.res
	case <-time.After(headerWait):
		l.cancel()
		return nil, http.StatusBadGateway, "nasne から応答がありません"
	}
	if res.StatusCode == http.StatusOK {
		return res, 0, ""
	}
	// 本文は default のときだけ読む。503/404 で先に本文を読むと、
	// Content-Length の無い keep-alive 応答では相手が接続を閉じるまで
	// 読みが終わらず、失敗の返答自体が止まってしまう (スモークテストで検出)。
	switch res.StatusCode {
	case http.StatusServiceUnavailable:
		res.Body.Close()
		// nasne 側で使用中 (ほかのクライアントが握っている等)。denpa は 409 を空き待ちとして掛け直す
		return nil, http.StatusConflict, "nasne のチューナーは使用中です"
	case http.StatusNotFound:
		res.Body.Close()
		// 信号なし・サービスなし。理由を空にしないこと — 空だと
		// failLease のログ行と denpa への error が空になる。
		return nil, http.StatusNotFound, "そのチャンネルには放送がありません"
	default:
		body, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		res.Body.Close()
		return nil, http.StatusBadGateway,
			fmt.Sprintf("nasne が %d を返しました: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
}

const probeLimit = 512 * 1024

// readProbe は上流の最初の部分を読み、PAT の TS ID を返す。
// prefix は読み込んだ分そのもので、選ばれた場合は pump が先に流す。
// found は PAT が読めなければ -1、alive は上流が生きていれば true。
func readProbe(ctx context.Context, body io.Reader, want int) (prefix []byte, found int, alive bool) {
	found = -1
	deadline := time.Now().Add(10 * time.Second)
	var buf []byte
	for len(buf) < probeLimit {
		type rd struct {
			n   int
			err error
		}
		ch := make(chan rd, 1)
		b := make([]byte, 32*1024)
		go func() {
			n, err := body.Read(b)
			ch <- rd{n, err}
		}()
		var r rd
		select {
		case r = <-ch:
		case <-ctx.Done():
			return buf, found, false
		case <-time.After(time.Until(deadline)):
			return buf, found, len(buf) > 0
		}
		if r.n > 0 {
			buf = append(buf, b[:r.n]...)
			if id, ok := patTSID(buf); ok {
				return buf, id, true
			}
		}
		if r.err != nil {
			return buf, found, len(buf) > 0
		}
	}
	return buf, found, true
}

// failLease は ready 前の失敗を確定させ、待っている利用者全員に伝える。
func (m *tunerManager) failLease(l *lease, status int, msg string) {
	m.mu.Lock()
	already := l.fail != 0
	if !already {
		l.fail = status
		l.failMsg = msg
	}
	if m.cur[l.band] == l {
		delete(m.cur, l.band)
	}
	l.ended = true
	m.mu.Unlock()
	if !already {
		m.log.logf("%s %s を開けません: %s", l.typ, l.channel, msg)
	}
	l.closeDone()
	m.hub.emit("tuners")
}

// pump は上流の TS を読み、利用者へ配る。最初の 1 塊で ready を閉じる。
// prefix はスロット判定で読み込んだ先行分で、最初にそのまま流す。
// 上流が向こうから終わったら、残っている利用者は失敗として落とす。
func (m *tunerManager) pump(l *lease, body io.ReadCloser, prefix []byte) {
	defer body.Close()
	defer func() {
		m.mu.Lock()
		wasCurrent := m.cur[l.band] == l
		if wasCurrent {
			delete(m.cur, l.band)
		}
		l.ended = true
		var rest []*sink
		for s := range l.sinks {
			rest = append(rest, s)
		}
		m.mu.Unlock()
		// ready 前の失敗は failLease が done を閉じる。ここは ready 後の終了だけ
		select {
		case <-l.ready:
			for _, s := range rest {
				m.mu.Lock()
				m.closeSinkLocked(s, true)
				m.mu.Unlock()
			}
		default:
		}
		l.closeDone()
		if wasCurrent {
			m.hub.emit("tuners")
		}
	}()

	firstTimer := time.NewTimer(firstDataWait)
	defer firstTimer.Stop()
	go func() {
		select {
		case <-firstTimer.C:
			m.mu.Lock()
			notReady := false
			select {
			case <-l.ready:
			default:
				notReady = true
			}
			m.mu.Unlock()
			if notReady {
				m.failLease(l, http.StatusInternalServerError,
					fmt.Sprintf("%s: %d 秒待っても TS が届きませんでした", m.name, int(firstDataWait/time.Second)))
				l.cancel()
			}
		case <-l.done:
		}
	}()

	buf := make([]byte, 64*1024)
	first := true
	if len(prefix) > 0 {
		chunk := make([]byte, len(prefix))
		copy(chunk, prefix)
		first = false
		close(l.ready)
		m.mu.Lock()
		for s := range l.sinks {
			select {
			case s.queue <- chunk:
			default:
				m.log.logf("%s の受け手が読まないので切ります", s.use)
				m.closeSinkLocked(s, true)
			}
		}
		m.mu.Unlock()
	}
	for {
		n, err := body.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			if first {
				first = false
				close(l.ready)
			}
			m.mu.Lock()
			for s := range l.sinks {
				select {
				case s.queue <- chunk:
				default:
					// 読まない受け手には握らせ続けない
					m.log.logf("%s の受け手が読まないので切ります", s.use)
					m.closeSinkLocked(s, true)
				}
			}
			m.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// handleStream は GET /denpa/stream。
func (m *tunerManager) handleStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := streamRequest{
		typ:     q.Get("type"),
		channel: q.Get("channel"),
		use:     q.Get("use"),
		service: -1,
		after:   q["after"],
	}
	if req.use == "" {
		req.use = "unknown"
	}
	req.keyless = keylessUse(req.use)
	if p := q.Get("priority"); p != "" {
		v, err := strconv.Atoi(p)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "priority が数ではありません"})
			return
		}
		req.priority = v
	}
	if s := q.Get("service"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 || v > 65535 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "service は 1〜65535 の数で渡してください"})
			return
		}
		req.service = v
	}
	if pin := q.Get("tuner"); pin != "" {
		// 旧申告 (1 台) の pin も受ける。系統指定の pin は種別と合うこと
		switch pin {
		case m.name:
		case m.name + "-gr":
			if req.typ != "GR" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "そのチューナーは地デジ専用です: " + pin})
				return
			}
		case m.name + "-sat":
			if req.typ == "GR" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "そのチューナーは衛星専用です: " + pin})
				return
			}
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "そのチューナーはありません: " + pin})
			return
		}
	}
	if !validChannel(req.typ, req.channel) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "type・channel を確かめてください"})
		return
	}

	l, s, opener, status, msg := m.attach(req)
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	defer m.detach(l, s)
	if opener {
		go m.start(l)
	}

	// 最初の TS が来るまで答え (ヘッダ) は返さない
	select {
	case <-l.ready:
	case <-l.done:
		if l.fail != 0 {
			writeJSON(w, l.fail, map[string]string{"error": l.failMsg})
		} else {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "選局が終わりました"})
		}
		return
	case <-s.stop:
		return
	case <-r.Context().Done():
		return
	}

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "video/MP2T")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	for {
		select {
		case chunk := <-s.queue:
			_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
			_ = rc.SetWriteDeadline(time.Time{})
		case <-s.stop:
			if s.abort.Load() {
				panic(http.ErrAbortHandler) // 取り上げ・失敗は正常終了と読ませない
			}
			return
		case <-l.done:
			panic(http.ErrAbortHandler) // 上流が向こうから終わった = 失敗
		case <-r.Context().Done():
			return
		}
	}
}

// tunerViews は GET /denpa/tuners の一覧。地デジ系と衛星系の 2 台を申告する。
func (m *tunerManager) tunerViews() []any {
	m.mu.Lock()
	defer m.mu.Unlock()
	// rank は denpa の仕様 (docs/agent.md) で「同じ rank のチューナーは
	// 受けられる種別がまったく同じでなければならない」。dual 時は種別が
	// 異なるため rank を分けること。同 rank にすると denpa が 1 つの組に
	// まとめ、衛星チューナーの台数に数えられなくなる (2026-12-24 の不具合)。
	defs := []struct {
		band   string
		suffix string
		types  []string
		rank   int
	}{
		{"ALL", "", []string{"GR", "BS", "CS"}, 0},
	}
	if m.dual {
		defs = []struct {
			band   string
			suffix string
			types  []string
			rank   int
		}{
			{"GR", "-gr", []string{"GR"}, 0},
			{"SAT", "-sat", []string{"BS", "CS"}, 1},
		}
	}
	views := make([]any, 0, len(defs))
	for i, d := range defs {
		view := map[string]any{
			"index":      i,
			"name":       m.name + d.suffix,
			"types":      d.types,
			"receivable": d.types,
			"disabled":   false,
			"rank":       d.rank,
			"device":     nil,
			"pin":        m.name + d.suffix,
			"lnb":        nil,
			"channel":    nil,
			"users":      []any{},
			"error":      nil,
			"signal":     nil,
		}
		if l := m.cur[d.band]; l != nil {
			view["channel"] = map[string]any{"type": l.typ, "channel": l.channel}
			users := []any{}
			for s := range l.sinks {
				users = append(users, map[string]any{"use": s.use, "priority": s.priority})
			}
			view["users"] = users
		}
		views = append(views, view)
	}
	return views
}
