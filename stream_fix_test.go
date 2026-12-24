package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// 偽 recpt1: チャンネル名ごとに違う TS ID の PAT を流す。
func tsPacket(pid int, payload []byte) []byte {
	pkt := make([]byte, 188)
	pkt[0] = 0x47
	pkt[1] = 0x40 | byte((pid>>8)&0x1f)
	pkt[2] = byte(pid)
	pkt[3] = 0x10
	copy(pkt[4:], payload)
	for i := 4 + len(payload); i < 188; i++ {
		pkt[i] = 0xff
	}
	return pkt
}

func patPacket(tsid int) []byte {
	sec := []byte{
		0x00,       // pointer_field
		0x00,       // table_id
		0xb0, 0x09, // section_length = 9
		byte(tsid >> 8), byte(tsid),
		0xc1, 0x00, 0x00, // version/current, section numbers
		0x00, 0x01, 0xe1, 0x00, // program 1 -> PMT 0x100
		0x00, 0x00, 0x00, 0x00, // CRC (偽物でよい)
	}
	return tsPacket(0, sec)
}

func nullPacket() []byte { return tsPacket(0x1fff, nil) }

type fakeRecpt1 struct {
	mu   sync.Mutex
	hits []string
	tsid map[string]int
}

func (f *fakeRecpt1) handler(w http.ResponseWriter, r *http.Request) {
	ch := strings.TrimPrefix(r.URL.Path, "/tuner/")
	f.mu.Lock()
	f.hits = append(f.hits, ch)
	f.mu.Unlock()
	id, ok := f.tsid[ch]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "video/MP2T")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	for {
		if _, err := w.Write(patPacket(id)); err != nil {
			return
		}
		for i := 0; i < 10; i++ {
			if _, err := w.Write(nullPacket()); err != nil {
				return
			}
		}
		if fl != nil {
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (f *fakeRecpt1) hitsCopy() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.hits...)
}

func readTSID(t *testing.T, url string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("GET %s: status %d: %s", url, res.StatusCode, b)
	}
	buf := make([]byte, 0, 64*1024)
	tmp := make([]byte, 8192)
	for len(buf) < 32*1024 {
		n, err := res.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	id, ok := patTSID(buf)
	if !ok {
		t.Fatalf("応答から PAT が読めません (%d バイト)", len(buf))
	}
	return id, buf
}

func TestSatelliteTSIDRouting(t *testing.T) {
	fake := &fakeRecpt1{tsid: map[string]int{
		"BS15":   16625,
		"BS15_1": 16626,
		"BS15_2": 18675,
		"CS02":   24608,
		"27":     32736,
	}}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer srv.Close()

	m := newTunerManager(srv.URL, "nasne", false, newLogger(), newEventHub())
	agent := httptest.NewServer(http.HandlerFunc(m.handleStream))
	defer agent.Close()

	// BS15:16626 はスロット _1 の TS が返ること
	id, _ := readTSID(t, agent.URL+"/denpa/stream?type=BS&channel=BS15:16626&use=epg&priority=1")
	if id != 16626 {
		t.Errorf("BS15:16626 の応答 TS ID = %d, want 16626", id)
	}
	time.Sleep(6 * time.Second)
	hits := fake.hitsCopy()
	if len(hits) < 2 || hits[len(hits)-1] != "BS15_1" {
		t.Errorf("上流ヒット = %v, 最後が BS15_1 のはず", hits)
	}

	// 素の BS15 (TS ID 指定なし) は従来どおり
	id, _ = readTSID(t, agent.URL+"/denpa/stream?type=BS&channel=BS15&use=epg&priority=1")
	if id != 16625 {
		t.Errorf("BS15 の応答 TS ID = %d, want 16625", id)
	}

	time.Sleep(6 * time.Second)
	// CS は ":TSID" を落として開けること
	id, _ = readTSID(t, agent.URL+"/denpa/stream?type=CS&channel=CS02:24608&use=epg&priority=1")
	if id != 24608 {
		t.Errorf("CS02:24608 の応答 TS ID = %d, want 24608", id)
	}

	time.Sleep(6 * time.Second)
	// 地デジは denpa の "T27" 表記で来る (recpt1 へは "27" で渡る)
	id, _ = readTSID(t, agent.URL+"/denpa/stream?type=GR&channel=T27&use=epg&priority=1")
	if id != 32736 {
		t.Errorf("GR 27 の応答 TS ID = %d, want 32736", id)
	}

	time.Sleep(6 * time.Second)
	// 存在しない TS ID は失敗すること
	res, err := http.Get(agent.URL + "/denpa/stream?type=BS&channel=BS15:9999&use=epg&priority=1")
	if err != nil {
		t.Fatalf("GET (存在しない TS): %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK {
		t.Errorf("BS15:9999 が成功してしまった")
	}
	fmt.Println("hits:", fake.hitsCopy())
}

// 地デジ系と衛星系は同時に開けること。衛星系同士 (BS と CS) は競合すること。
func TestDualBandSimultaneous(t *testing.T) {
	fake := &fakeRecpt1{tsid: map[string]int{
		"27":   32736,
		"BS15": 16625,
		"CS02": 24608,
	}}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer srv.Close()
	m := newTunerManager(srv.URL, "nasne", true, newLogger(), newEventHub())
	agent := httptest.NewServer(http.HandlerFunc(m.handleStream))
	defer agent.Close()

	// GR を開いたまま保持する
	grRes, err := http.Get(agent.URL + "/denpa/stream?type=GR&channel=T27&use=view&priority=10&tuner=nasne-gr")
	if err != nil || grRes.StatusCode != http.StatusOK {
		t.Fatalf("GR open: %v status=%v", err, grRes)
	}
	defer grRes.Body.Close()
	buf := make([]byte, 8192)
	if _, err := grRes.Body.Read(buf); err != nil {
		t.Fatalf("GR read: %v", err)
	}

	// BS は同時でも開ける
	bsRes, err := http.Get(agent.URL + "/denpa/stream?type=BS&channel=BS15&use=view&priority=10&tuner=nasne-sat")
	if err != nil || bsRes.StatusCode != http.StatusOK {
		t.Fatalf("BS open while GR busy: %v status=%v", err, bsRes)
	}
	defer bsRes.Body.Close()
	if _, err := bsRes.Body.Read(buf); err != nil {
		t.Fatalf("BS read: %v", err)
	}

	// CS は衛星系が使用中なので 409
	csRes, err := http.Get(agent.URL + "/denpa/stream?type=CS&channel=CS02&use=view&priority=10&tuner=nasne-sat")
	if err != nil {
		t.Fatalf("CS open: %v", err)
	}
	defer csRes.Body.Close()
	if csRes.StatusCode != http.StatusConflict {
		t.Errorf("CS while BS busy: status=%d, want 409", csRes.StatusCode)
	}

	// tunerViews は 2 台で、両系統に channel が出る
	views := m.tunerViews()
	if len(views) != 2 {
		t.Fatalf("tunerViews len=%d, want 2", len(views))
	}
	for i, v := range views {
		vm := v.(map[string]any)
		if vm["rank"] != i {
			t.Errorf("view %v rank=%v, want %d", vm["name"], vm["rank"], i)
		}
		if vm["channel"] == nil {
			t.Errorf("view %v channel=nil, want busy", vm["name"])
		}
	}
}

// TestNoSignalHasReason は、無信号チャンネル (recpt1 が 404) の失敗に
// 理由が付くこと。理由が空だとログ行と denpa への error が空になる。
func TestNoSignalHasReason(t *testing.T) {
	fake := &fakeRecpt1{tsid: map[string]int{
		"27": 32736,
	}}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer srv.Close()

	m := newTunerManager(srv.URL, "nasne", false, newLogger(), newEventHub())
	agent := httptest.NewServer(http.HandlerFunc(m.handleStream))
	defer agent.Close()

	res, err := http.Get(agent.URL + "/denpa/stream?type=GR&channel=T99&use=epg&priority=1")
	if err != nil {
		t.Fatalf("GET (無信号): %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("無信号のステータス = %d, want 404", res.StatusCode)
	}
	b, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(b), "放送がありません") {
		t.Errorf("無信号の error が空か想定外: %s", strings.TrimSpace(string(b)))
	}
}

// TestTunerViewsRankTypesInvariant は denpa の仕様 (docs/agent.md)
// 「同じ rank のチューナーは受けられる種別がまったく同じでなければならない」
// を dual / 単独の両方で守ること。dual で同 rank にすると denpa が
// 1 つの組にまとめ、衛星チューナーが台数に数えられなくなる。
func TestTunerViewsRankTypesInvariant(t *testing.T) {
	for _, dual := range []bool{false, true} {
		m := newTunerManager("http://127.0.0.1:1", "nasne", dual, newLogger(), newEventHub())
		views := m.tunerViews()
		byRank := map[int]string{}
		for _, v := range views {
			vm := v.(map[string]any)
			rank, ok := vm["rank"].(int)
			if !ok {
				t.Fatalf("dual=%v view %v rank が int でない: %T", dual, vm["name"], vm["rank"])
			}
			types := fmt.Sprint(vm["types"])
			if prev, exists := byRank[rank]; exists && prev != types {
				t.Errorf("dual=%v rank %d に種別の異なるチューナーが同居: %s と %s (%v)",
					dual, rank, prev, types, vm["name"])
			}
			byRank[rank] = types
		}
		if dual && len(byRank) != len(views) {
			t.Errorf("dual 時は種別ごとに rank が分かれるはず: views=%d ranks=%d", len(views), len(byRank))
		}
	}
}
