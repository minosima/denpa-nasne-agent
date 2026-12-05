package main

import (
	"fmt"
	"net/url"
	"regexp"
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
	grChannel = regexp.MustCompile(`^\d{1,2}$`)
	bsChannel = regexp.MustCompile(`^BS\d{1,2}(_\d+)?$`)
	csChannel = regexp.MustCompile(`^CS\d{1,2}$`)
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
