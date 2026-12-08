package main

import (
	"errors"
	"net/http"
	"net/url"
	"time"
)

// nasne の死活監視。recpt1 の HTTP が答えるかを定期的に見て、繋がらない
// 状態が続いたら機材の異常として denpa に残す (logger.faultf 経由)。
// 固まった OS を外から起こす手段は無いので、ここでできるのは検出と
// 記録まで (復旧は人の手で、という 2026-12-08 の検証結果を受けた形)。

const (
	monitorInterval = 60 * time.Second
	// 失敗がこの回数続いたら「繋がらない」と決める。60 秒間隔で 3 回 =
	// denpa がエージェントの切断に出す猶予 (3 分) と同じ幅
	monitorFailLimit = 3
	monitorTimeout   = 10 * time.Second
)

type nasneMonitor struct {
	log   *logger
	check func() error

	fails     int       // 連続の失敗数
	down      bool      // 「繋がらない」と決めた後か
	downSince time.Time // 失敗が始まった時刻 (停止時間の起点)
}

func newNasneMonitor(log *logger, check func() error) *nasneMonitor {
	return &nasneMonitor{log: log, check: check}
}

// nasneProbe は recpt1 のベース URL への GET を確認関数にする。
// ステータスは見ない。HTTP の答えが返れば (404 でも) OS と recpt1 の
// HTTP サーバは生きている。選局はしないのでチューナーは使わない。
func nasneProbe(base string) func() error {
	client := &http.Client{Timeout: monitorTimeout}
	return func() error {
		res, err := client.Get(base)
		if err != nil {
			return err
		}
		res.Body.Close()
		return nil
	}
}

func (m *nasneMonitor) run() {
	t := time.NewTicker(monitorInterval)
	defer t.Stop()
	for now := range t.C {
		m.observe(m.check(), now)
	}
}

// observe は確認結果を 1 回ぶん取り込む。
func (m *nasneMonitor) observe(err error, now time.Time) {
	if err == nil {
		if m.down {
			m.log.logf("nasne に繋がりました (停止 %s)", now.Sub(m.downSince).Round(time.Second))
		}
		m.fails = 0
		m.down = false
		return
	}
	m.fails++
	if m.fails == 1 {
		m.downSince = now
	}
	if m.fails >= monitorFailLimit && !m.down {
		m.down = true
		m.log.faultf("nasne に繋がりません: %s", shortErr(err))
	}
}

// shortErr は URL 付きの長いエラーを、原因の部分だけにする。
func shortErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}
