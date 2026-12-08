package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// 死活監視の進み方: 失敗が monitorFailLimit 続いたら fault が 1 回だけ、
// 復旧したら停止時間入りの行が 1 回だけ。再び落ちればまた fault。
func TestMonitorTransitions(t *testing.T) {
	lg := newLogger()
	var faults []string
	lg.faulted = func(text string) { faults = append(faults, text) }
	m := newNasneMonitor(lg, nil)

	t0 := time.Unix(1_700_000_000, 0)
	err := &url.Error{Op: "Get", URL: "http://nasne", Err: errors.New("no route to host")}

	m.observe(err, t0)
	m.observe(err, t0.Add(time.Minute))
	if len(faults) != 0 {
		t.Fatalf("%d 回の失敗では fault にしない: %v", monitorFailLimit-1, faults)
	}
	m.observe(err, t0.Add(2*time.Minute))
	if len(faults) != 1 || faults[0] != "nasne に繋がりません: no route to host" {
		t.Fatalf("faults = %v", faults)
	}
	m.observe(err, t0.Add(3*time.Minute))
	if len(faults) != 1 {
		t.Fatalf("落ちている間の fault は 1 回だけ: %v", faults)
	}

	m.observe(nil, t0.Add(10*time.Minute))
	m.observe(nil, t0.Add(11*time.Minute))
	recovered := 0
	for _, line := range lg.snapshot() {
		if strings.Contains(line.Text, "nasne に繋がりました") {
			recovered++
			if !strings.Contains(line.Text, "(停止 10m0s)") {
				t.Errorf("復旧の行 = %q, want 停止 10m0s 入り", line.Text)
			}
		}
	}
	if recovered != 1 {
		t.Errorf("復旧の行は 1 回だけ, got %d", recovered)
	}

	for i := 0; i < monitorFailLimit; i++ {
		m.observe(err, t0.Add(time.Duration(12+i)*time.Minute))
	}
	if len(faults) != 2 {
		t.Fatalf("再び落ちたらまた fault: %v", faults)
	}
}

// 確認の実物: HTTP の答えが返れば (404 でも) 生きている、繋がらなければ失敗。
func TestNasneProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	if err := nasneProbe(srv.URL)(); err != nil {
		t.Errorf("404 を返すサーバは生きている: %v", err)
	}
	srv.Close()
	if err := nasneProbe(srv.URL)(); err == nil {
		t.Error("閉じたサーバへの確認は失敗するはず")
	}
}
