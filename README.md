# denpa-nasne-agent

denpa に nasne を直接つなぐチューナーエージェント。
Mirakurun を経由せず、nasne 上の `nasne-recpt1`（SonyNasne-debian）の
HTTP 配信を、denpa のチューナーエージェント API に翻訳する。
denpa 本体は無改変で、登録は通常のエージェント追加の手順で行う。

設計の経緯と判断材料は [docs/design.md](docs/design.md) にある。

## 状態

実機検証済み（2026-12-05）。確認できたこと:

- エージェントの登録、チューナー 1 台（地デジ・BS・CS 兼用）としての認識
- BS・CS の局が放送の一覧から自動で入り、番組表も取得できる
- 地デジのチャンネルスキャンが完走し、9 チャンネルが見つかった
- CS の視聴（BS の録画と並行）、地デジの視聴（他の地デジチューナーを
  無効化して nasne のみ）

安定性には環境による面があり、評価を続けている。

## 前提条件

- denpa（v2.70.0 で確認）が動いていること
- nasne で SonyNasne-debian の nasne-recpt1 が動いていて、エージェントから
  HTTP（ポート 8301）で届くこと
- nasne へ名前か固定 IP で届くこと。推奨は、ルーターの DHCP 固定割り当てで
  nasne の IP を固定すること
- エージェントは denpa と同じ Docker ネットワークに置くこと

## 検証環境

- Jetson Nano 上の denpa v2.70.0 と、同じ Docker ネットワークのコンテナで確認
- nasne はルーター側の DHCP で固定 IP にした環境で検証した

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

1. 設定ファイルを用意する

   ```bash
   cp compose.example.yml compose.yml   # NASNE_URL とネットワーク名を直す
   ```

2. エージェントを起動する

   ```bash
   docker compose up -d --build
   ```

3. 登録用の URL を出す

   ```bash
   docker compose exec denpa-nasne-agent denpa-nasne-agent --pair
   ```

4. 出た URL を denpa の設定「受信」→「エージェント」に貼って登録する
5. denpa で nasne を対象に地デジのチャンネルスキャンを実行する
   （BS・CS の局は放送の一覧から自動で入る）
6. 登録とチューナーの状態は次で確認できる

   ```bash
   docker compose exec denpa-nasne-agent denpa-nasne-agent --status
   ```

単体で動かす場合:

```bash
NASNE_URL=http://<nasneのIPアドレス>:8301 go run .
denpa-nasne-agent --pair     # 登録用の URL を出す
denpa-nasne-agent --status   # 動いているエージェントのチューナー一覧を出す
```

## 設定（環境変数）

| 名前 | 既定 | 意味 |
|---|---|---|
| `NASNE_URL` | （必須） | recpt1 のベース URL。例 `http://<nasneのIPアドレス>:8301` |
| `AGENT_NAME` | `nasne` | エージェントとチューナーの名前 |
| `AGENT_PORT` | `25252` | 待ち受けポート |
| `AGENT_HOST` | 全インターフェース | 待ち受けアドレス |
| `AGENT_PAIR_TOKEN` | ファイルから | 合言葉。空なら `<設定>/pair-token` を使う |
| `AGENT_CONFIG_DIR` | `./config` | tls・チャンネルの控え・カード ID の置き場（コンテナでは `/config`） |
| `DENPA_VERSION` | `v2.70.0` | `/denpa/about` で返す版（相手の denpa の版に合わせる） |

## 制限事項

- チューナーは 1 台として申告するので、地デジと衛星の同時受信はできない
- 録画後の復号（保存した TS の後処理）は行わない

## 実装について

新規に書いたもの。ペアリングと API の決まりは denpa の公開ドキュメント
（docs/agent.md）の仕様に沿い、他者のコードはコピーしていない。

## ライセンス

AGPL-3.0（GNU Affero General Public License v3.0）。全文は LICENSE を参照。
