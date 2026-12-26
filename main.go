package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// denpa-nasne-agent: denpa に nasne (nasne-recpt1) を直接つなぐ
// チューナーエージェント。Mirakurun を経由しない。
//
// 設定は環境変数:
//   NASNE_URL        recpt1 のベース URL (必須)。例: http://<nasneのIPアドレス>:8301
//   NASNE_DUAL       1 なら地デジ系と衛星系を別チューナーとして申告する
//                    (nasne 側の NASNE_RECPT1_DUAL=1 と合わせて使う)
//   AGENT_NAME       エージェントとチューナーの名前 (既定: nasne)
//   AGENT_PORT       待ち受けポート (既定: 25252)
//   AGENT_HOST       待ち受けアドレス (既定: 全インターフェース)
//   AGENT_PAIR_TOKEN 合言葉 (空なら AGENT_CONFIG_DIR/pair-token を使う)
//   AGENT_CONFIG_DIR 設定の置き場 (既定: ./config。コンテナでは /config)
//   DENPA_VERSION    /denpa/about で返す版 (既定: v2.83.0。denpa と版が
//                    違うと設定画面に注意が出るので、相手の版に合わせる)

const agentVersion = "0.1.0"

type config struct {
	Name         string
	Port         int
	Host         string
	PairToken    string
	ConfigDir    string
	DenpaVersion string
	NasneURL     string
	Dual         bool
}

func loadConfig() config {
	cfg := config{
		Name:         envOr("AGENT_NAME", "nasne"),
		Host:         os.Getenv("AGENT_HOST"),
		PairToken:    os.Getenv("AGENT_PAIR_TOKEN"),
		ConfigDir:    envOr("AGENT_CONFIG_DIR", "./config"),
		DenpaVersion: envOr("DENPA_VERSION", "v2.83.0"),
		NasneURL:     strings.TrimRight(os.Getenv("NASNE_URL"), "/"),
		Dual:         os.Getenv("NASNE_DUAL") == "1",
	}
	cfg.Port = 25252
	if p := os.Getenv("AGENT_PORT"); p != "" {
		if v, err := strconv.Atoi(p); err == nil {
			cfg.Port = v
		}
	}
	return cfg
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	cfg := loadConfig()
	tlsDir := filepath.Join(cfg.ConfigDir, "tls")

	for _, arg := range os.Args[1:] {
		switch arg {
		case "--pair":
			st, err := loadTLS(tlsDir, cfg.PairToken)
			if err != nil {
				fatal(err)
			}
			fmt.Printf("denpa と組むときの URL: https://%s:%d#pair=%s\n", advertiseHost(cfg), cfg.Port, st.token)
			return
		case "--status":
			if err := runStatus(cfg, tlsDir); err != nil {
				fatal(err)
			}
			return
		}
	}

	if cfg.NasneURL == "" {
		fmt.Fprintln(os.Stderr, "NASNE_URL が空です。recpt1 のベース URL (例: http://<nasneのIPアドレス>:8301) を設定してください")
		os.Exit(1)
	}

	log := newLogger()
	st, err := loadTLS(tlsDir, cfg.PairToken)
	if err != nil {
		fatal(err)
	}
	channels, err := loadChannelStore(cfg.ConfigDir)
	if err != nil {
		fatal(err)
	}
	cardID, err := loadCardID(cfg.ConfigDir)
	if err != nil {
		fatal(err)
	}
	hub := newEventHub()
	log.faulted = func(text string) { hub.emitFault(log, text) }
	a := &agent{
		cfg:      cfg,
		tls:      st,
		log:      log,
		hub:      hub,
		channels: channels,
		tuner:    newTunerManager(cfg.NasneURL, cfg.Name, cfg.Dual, log, hub),
		cardID:   cardID,
	}

	log.logf("起動します: 名前=%s ポート=%d nasne=%s 設定=%s denpa版=%s",
		cfg.Name, cfg.Port, cfg.NasneURL, cfg.ConfigDir, cfg.DenpaVersion)
	go newNasneMonitor(log, nasneProbe(cfg.NasneURL)).run()
	log.logf("nasne の死活監視を始めます (%s ごと、%d 回連続の失敗で denpa に記録)",
		monitorInterval, monitorFailLimit)
	if st.pairedCount() == 0 {
		// 組むための URL は標準出力にだけ出す (/denpa/logs には載せない)
		fmt.Printf("[agent] denpa と組むときの URL: https://%s:%d#pair=%s\n", advertiseHost(cfg), cfg.Port, st.token)
	}

	server := &http.Server{
		Addr:    net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		Handler: a.routes(),
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{st.cert},
			ClientAuth:   tls.RequestClientCert, // どの証明書も TLS の段では受け、見分けは指紋で行う
			MinVersion:   tls.VersionTLS12,
		},
	}
	if err := server.ListenAndServeTLS("", ""); err != nil {
		fatal(err)
	}
}

func advertiseHost(cfg config) string {
	if cfg.Host != "" {
		return cfg.Host
	}
	if host, err := os.Hostname(); err == nil && host != "" {
		return host
	}
	return "127.0.0.1"
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "denpa-nasne-agent:", err)
	os.Exit(1)
}

// loadCardID は仮のカードの ID を読み、無ければ作って保存する (再起動で変えない)。
func loadCardID(dir string) (string, error) {
	path := filepath.Join(dir, "card-id")
	if b, err := os.ReadFile(path); err == nil {
		if id := strings.TrimSpace(string(b)); id != "" {
			return id, nil
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	raw := make([]byte, 10)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(id), 0o644); err != nil {
		return "", err
	}
	return id, nil
}

// runStatus は自分の証明書で動いているエージェントに繋ぎ、/denpa/tuners を出す。
func runStatus(cfg config, tlsDir string) error {
	st, err := loadTLS(tlsDir, cfg.PairToken)
	if err != nil {
		return err
	}
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{
			Certificates:       []tls.Certificate{st.cert},
			InsecureSkipVerify: true, // 名前は見ない (指紋が信頼の起点)
		}},
	}
	url := fmt.Sprintf("https://127.0.0.1:%d/denpa/tuners", cfg.Port)
	res, err := client.Get(url)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	fmt.Println(string(body))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("エージェントが %d を返しました", res.StatusCode)
	}
	return nil
}
