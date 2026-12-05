# denpa-nasne-agent

denpa に nasne を直接つなぐチューナーエージェント（試験用・非公開）。
Mirakurun を経由せず、nasne 上の `nasne-recpt1`（SonyNasne-debian）の
HTTP 配信を、denpa のチューナーエージェント API に翻訳する。

設計の経緯と判断材料は [docs/design.md](docs/design.md) にある。

## 状態

- 第 1 段階の実装（単一チューナー申告）。**実機未検証**。
- 試用中は EPGStation（Mirakurun）を主のままにする想定。

## 構成

```
denpa ──HTTPS (ペアリング・相互 TLS)── denpa-nasne-agent ──HTTP── nasne-recpt1 (:8301)
```

- チューナーは 1 台（GR・BS・CS 兼用、rank 0）として申告する。
  nasne-recpt1 の既定が地デジと衛星で同じ 1 つのロックのため。
- 録画・ライブは復号済みストリーム、番組表・ロゴ・スキャンは
  `si=1`（SI のみ、B-CAS を使わない）で受ける。
- カードは仮のカードを 1 枚名乗る（復号は nasne が選局時に行うため。
  契約確認は 501、録画後の復号は行わない）。
- 同じ物理チャンネルの別サービスは共有できない（recpt1 が
  1 接続 1 サービスのため）。競合時は 409 で denpa に待たせる。

## 動かし方

Docker（Jetson Nano 想定）:

```bash
cp compose.example.yml compose.yml   # NASNE_URL とネットワーク名を直す
docker compose up -d --build
docker compose exec denpa-nasne-agent denpa-nasne-agent --pair
# → 出た URL を denpa の設定「受信」→「エージェント」に貼って登録する
```

単体で動かす場合:

```bash
NASNE_URL=http://192.168.1.10:8301 go run .
denpa-nasne-agent --pair     # 登録用の URL を出す
denpa-nasne-agent --status   # 動いているエージェントのチューナー一覧を出す
```

## 設定（環境変数）

| 名前 | 既定 | 意味 |
|---|---|---|
| `NASNE_URL` | （必須） | recpt1 のベース URL。例 `http://192.168.1.10:8301` |
| `AGENT_NAME` | `nasne` | エージェントとチューナーの名前 |
| `AGENT_PORT` | `25252` | 待ち受けポート |
| `AGENT_HOST` | 全インターフェース | 待ち受けアドレス |
| `AGENT_PAIR_TOKEN` | ファイルから | 合言葉。空なら `<設定>/pair-token` を使う |
| `AGENT_CONFIG_DIR` | `./config` | tls・チャンネルの控え・カード ID の置き場（コンテナでは `/config`） |
| `DENPA_VERSION` | `v2.70.0` | `/denpa/about` で返す版（相手の denpa の版に合わせる） |

## 実装について

新規に書いたもの。ペアリングと API の決まりは denpa の公開ドキュメント
（docs/agent.md）の仕様に沿い、他者のコードはコピーしていない。

## 未確認事項（実機で詰める）

設計書の「実機検証項目」を参照。特に:

- denpa の BS/CS チャンネル名と recpt1 の表記（`BS15_0` 等）の一致
- 録画リクエストに `service` が付くか、付かない場合の recpt1 の無指定出力の内容
- `si=1` の出力で番組表（EIT）が揃うか、ロゴのデータが含まれるか
