package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// nasne-recpt1 (SonyNasne-debian) の HTTP 配信への翻訳。
//
//   GET /tuner/<ch>[?sid=0xNNNN][&si=1]
//     <ch>: 地デジは物理チャンネル番号 (13〜62)、BS は BS15_0 のような
//           <トランスポンダ>_<スロット>、CS は CS2 など
//     sid:  サービス ID。付けなければ recpt1 の既定のサービス
//     si=1: SI (PAT・EIT など) だけを出す。B-CAS を使わない
//   使用中は 503、信号なし・サービスなしは 404。

var (
	// 地デジは denpa が "T27" の形 (T + 物理チャンネル番号) で渡してくる。
	// 番号だけの形も受ける。
	grChannel = regexp.MustCompile(`^T?\d{1,2}$`)
	// 衛星は denpa が "BS15:16625" の形 (トランスポンダ名:TS ID) で渡してくる
	// ことがある。BS は recpt1 のスロット指定 (_0〜) も併せて受ける。
	bsChannel = regexp.MustCompile(`^BS\d{1,2}(_\d+)?(:\d+)?$`)
	csChannel = regexp.MustCompile(`^CS\d{1,2}(:\d+)?$`)
)

// validChannel は denpa の type と channel が recpt1 に渡せる形かを確かめる。
func validChannel(typ, channel string) bool {
	switch typ {
	case "GR":
		return grChannel.MatchString(channel)
	case "BS":
		return bsChannel.MatchString(channel)
	case "CS":
		return csChannel.MatchString(channel)
	}
	return false
}

// splitTSID は denpa の衛星チャンネル表記 "BS15:16625" を、recpt1 の
// チャンネル名 "BS15" と TS ID 16625 に分ける。":" が無ければ TS ID は -1。
func splitTSID(channel string) (string, int) {
	base, suffix, found := strings.Cut(channel, ":")
	if !found {
		return channel, -1
	}
	id, err := strconv.Atoi(suffix)
	if err != nil {
		return channel, -1
	}
	return base, id
}

// slotCandidates は BS のトランスポンダ名から recpt1 のスロット候補を
// 順に返す。接尾辞なしがスロット 0 相当で、_1 以降が続く。
// 既にスロット指定がある名前はその 1 つだけ。
func slotCandidates(base string) []string {
	if strings.Contains(base, "_") {
		return []string{base}
	}
	out := []string{base}
	for i := 1; i <= 7; i++ {
		out = append(out, fmt.Sprintf("%s_%d", base, i))
	}
	return out
}

// patTSID は TS の塊から PAT (PID 0) を探し、transport_stream_id を返す。
// 見つからなければ ok=false。塊はパケット境界から始まらなくてもよい。
func patTSID(buf []byte) (int, bool) {
	// 同期バイト 0x47 の位置を、188 バイト先にも同期があることで確かめる
	start := -1
	for i := 0; i+188 < len(buf); i++ {
		if buf[i] == 0x47 && buf[i+188] == 0x47 {
			start = i
			break
		}
	}
	if start < 0 {
		if len(buf) >= 188 && buf[0] == 0x47 {
			start = 0
		} else {
			return 0, false
		}
	}
	for off := start; off+188 <= len(buf); off += 188 {
		if buf[off] != 0x47 {
			return 0, false // 同期が崩れたら諦める
		}
		pid := int(buf[off+1]&0x1f)<<8 | int(buf[off+2])
		if pid != 0 {
			continue
		}
		adapt := (buf[off+3] >> 4) & 0x3
		if adapt == 0x2 {
			continue // 適応フィールドのみでペイロードが無い
		}
		p := off + 4
		if adapt == 0x3 {
			p += 1 + int(buf[off+4])
		}
		if buf[off+1]&0x40 == 0 {
			continue // セクションの先頭でない PAT の続き
		}
		if p >= off+188 {
			continue
		}
		// ペイロード先頭は pointer_field、その後ろがセクション
		sec := p + 1 + int(buf[p])
		if sec+5 > off+188 || buf[sec] != 0x00 {
			continue
		}
		return int(buf[sec+3])<<8 | int(buf[sec+4]), true
	}
	return 0, false
}

// streamURL は recpt1 のストリーム URL を組む。sid が 0 以上なら付け、
// si なら si=1 を付ける。
func streamURL(base, typ, channel string, sid int, si bool) string {
	q := url.Values{}
	if sid >= 0 {
		q.Set("sid", fmt.Sprintf("0x%04x", sid))
	}
	if si {
		q.Set("si", "1")
	}
	u := base + "/tuner/" + url.PathEscape(channel)
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}
