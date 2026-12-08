package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// fault の中身: at は記録の中で同じ文の行の時刻、context はその行より
// 前の 5 分以内の記録だけ (公式エージェントの Events.FaultData と同じ)。
func TestFaultData(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UnixMilli()
	lines := []logLine{
		{At: base - 10*60*1000, Text: "古い行"}, // 5 分より前 → 入らない
		{At: base - 60*1000, Text: "直前の行"},
		{At: base, Text: "異常の行"},
		{At: base + 1000, Text: "後の行"}, // 異常より後 → 入らない
	}
	got := faultData("異常の行", lines, base+9999)
	if got.At != base {
		t.Errorf("at = %d, want %d", got.At, base)
	}
	if got.Text != "異常の行" {
		t.Errorf("text = %q", got.Text)
	}
	if len(got.Context) != 1 || got.Context[0].Text != "直前の行" {
		t.Errorf("context = %+v, want [直前の行]", got.Context)
	}
}

// 同じ行が記録に無ければ now を時刻にして、全部を前の記録として扱う。
func TestFaultDataNoLine(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UnixMilli()
	lines := []logLine{
		{At: now - 60*1000, Text: "ある行"},
		{At: now - 10*60*1000, Text: "古い行"},
	}
	got := faultData("無い行", lines, now)
	if got.At != now {
		t.Errorf("at = %d, want %d", got.At, now)
	}
	if len(got.Context) != 1 || got.Context[0].Text != "ある行" {
		t.Errorf("context = %+v, want [ある行]", got.Context)
	}
}

// context は新しいほうから 200 行まで。
func TestFaultDataCap(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UnixMilli()
	var lines []logLine
	for i := 0; i < 250; i++ {
		lines = append(lines, logLine{At: base + int64(i)*1000, Text: "行"})
	}
	lines = append(lines, logLine{At: base + 250*1000, Text: "異常の行"})
	got := faultData("異常の行", lines, base+999*1000)
	if len(got.Context) != faultContextLines {
		t.Errorf("context = %d 行, want %d", len(got.Context), faultContextLines)
	}
	if got.Context[0].At != base+50*1000 {
		t.Errorf("context の先頭 = %d, want %d (新しいほうの 200 行)", got.Context[0].At, base+50*1000)
	}
}

// fault は取っておかれて、新しい購読者に送り直される。名前だけの通知は
// 送り直されない。
func TestHubRetainsFault(t *testing.T) {
	lg := newLogger()
	hub := newEventHub()
	lg.faulted = func(text string) { hub.emitFault(lg, text) }

	hub.emit("channels") // 取っておかない
	lg.faultf("nasne に繋がりません: 試験")

	ch := hub.subscribe()
	defer hub.unsubscribe(ch)
	select {
	case block := <-ch:
		if !strings.HasPrefix(block, "event: fault\ndata: ") {
			t.Fatalf("block = %q", block)
		}
		var payload faultPayload
		data := strings.TrimSuffix(strings.TrimPrefix(block, "event: fault\ndata: "), "\n\n")
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			t.Fatalf("data が JSON でない: %v", err)
		}
		if payload.Text != "nasne に繋がりません: 試験" || payload.At == 0 {
			t.Errorf("payload = %+v", payload)
		}
	default:
		t.Fatal("送り直された fault が無い")
	}
	select {
	case block := <-ch:
		t.Fatalf("余分な block が来た: %q", block)
	default:
	}
}
