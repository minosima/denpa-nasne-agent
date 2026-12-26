# denpa-nasne-agent

denpa に nasne を直接つなぐチューナーエージェント。
Mirakurun を経由せず、nasne 上の `nasne-recpt1`（SonyNasne-debian）の
HTTP 配信を、denpa のチューナーエージェント API に翻訳する。
denpa 本体は無改変で、登録は通常のエージェント追加の手順で行う。

設計の経緯と判断材料は [docs/design.md](docs/design.md) にある。

ブログページにて検証や経過も残しています、Gitで質問しづらい方はブログでコメントしてください。
https://blog.hatena.ne.jp/ncos1/ncos1.hatenablog.com/

## 状態

実機検証済み（2026-12-05）。確認できたこと:

- エージェントの登録、チューナー 1 台（地デジ・BS・CS 兼用）としての認識
- BS・CS の局が放送の一覧から自動で入り、番組表も取得できる
- 地デジのチャンネルスキャンが完走し、9 チャンネルが見つかった
- CS の視聴（BS の録画と並行）、地デジの視聴（他の地デジチューナーを
  無効化して nasne のみ）

安定性には環境による面があり、評価を続けている。

denpa v2.83.0 でも稼働中（2026-12-26、申告版を v2.83.0 に更新）。

## 前提条件

- denpa（v2.70.0・v2.71.0・v2.72.0・v2.74.1・v2.75.1・v2.76.1・v2.76.3・v2.78.0・v2.79.0・v2.80.1・v2.81.6・v2.82.1・v2.83.0 で確認）が動いていること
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
  `NASNE_DUAL=1` のときは地デジ系（rank 0）と衛星系（rank 1）の
  2 台として申告する。denpa の仕様（`docs/agent.md`）では
  「同じ rank のチューナーは、受けられる種別がまったく同じで
  なければならない」ため、種別が異なる 2 台を同 rank にしてはいけない。
  同 rank にすると denpa が 1 つの組にまとめ、衛星チューナーが
  予約割当の台数に数えられなくなる。
- 録画・ライブは復号済みストリーム、番組表・ロゴ・スキャンは
  `si=1`（SI のみ、B-CAS を使わない）で受ける。
- カードは仮のカードを 1 枚名乗る（復号は nasne が選局時に行うため。
  契約確認は 501、録画後の復号は行わない）。
- 同じ物理チャンネルの別サービスは共有できない（recpt1 が
  1 接続 1 サービスのため）。競合時は 409 で denpa に待たせる。

## 動かし方

導入は「ソースを用意する → 設定 → 起動 → denpa に登録する →
チャンネルを入れる → 確認する」の順です。起動しただけでは denpa からは
見えず、登録して初めてチューナーとして現れます。
以下は Docker で動かす手順です（Jetson Nano で検証）。

### 手順 1: ソースを用意する

denpa と同じ Docker ネットワークに置けるマシン（検証環境では denpa と
同じホスト）で、リポジトリを取得してそのフォルダに入ります。

```bash
git clone https://github.com/minosima/denpa-nasne-agent.git
cd denpa-nasne-agent
```

git を使わない場合は、GitHub のページから zip をダウンロードして
展開しても構いません。

### 手順 2: 設定を用意して、編集する

```bash
cp compose.example.yml compose.yml
nano compose.yml
```

compose.yml のうち、環境に合わせて直すのは 2 か所です。

修正内容の例:

- `NASNE_URL`: nasne-recpt1 のアドレスに書き換えます。名前で届く
  場合はホスト名でも構いません

  ```yaml
  NASNE_URL: "http://<nasneのIPアドレス>:8301"
  ```

- ネットワーク名（末尾の `name:`）: denpa の compose が作る
  ネットワークの名前に合わせます。denpa からエージェントへ名前で
  届くために必要です

  ```yaml
  networks:
    denpa:
      external: true
      name: denpa_default # ← denpa のネットワーク名に合わせる
  ```

### 手順 3: エージェントを起動する

```bash
docker compose up -d --build
```

この時点ではまだ denpa に登録されていないので、チューナーは現れません。

### 手順 4: denpa に登録する

登録用の URL を出します。

```bash
docker compose exec denpa-nasne-agent denpa-nasne-agent --pair
```

出た URL を、denpa の設定「受信」→「エージェント」に貼って登録します。
URL は同じコマンドでいつでも再発行できます。

### 手順 5: チャンネルを入れる

denpa で、nasne を対象に地デジのチャンネルスキャンを実行します。
地デジはスキャンしないと局が入りません。BS・CS の局は放送の一覧から
自動で入ります。

### 手順 6: 確認する

```bash
docker compose exec denpa-nasne-agent denpa-nasne-agent --status
```

登録とチューナーの状態が表示されます。denpa の画面にチューナーが
1 台（地デジ・BS・CS 兼用）現れ、視聴できれば完了です。

### 単体で動かす場合

Docker を使わず、Go で直接動かすこともできます。

```bash
NASNE_URL=http://<nasneのIPアドレス>:8301 go run .
denpa-nasne-agent --pair     # 登録用の URL を出す
denpa-nasne-agent --status   # 動いているエージェントのチューナー一覧を出す
```

## nasne を 2 台以上つなぐ場合

このエージェントは nasne 1 台専用です（1 エージェント・1 台）。
複数台を 1 つのエージェントに束ねる作りにはしていません。故障や
再起動の影響範囲をその 1 台で閉じるためです。

2 台目以降は、エージェント（コンテナ）を台数分追加し、denpa には
それぞれ別のエージェントとして登録します。手順は 1 台目とほぼ同じで、
分ける必要があるのは次の 4 点です。

- サービス名・`container_name`・`hostname`（denpa から名前で届くため。
  `hostname` を付けないと、登録用 URL のホスト名がコンテナ ID になり、
  denpa から届かない場合があります）
- `NASNE_URL`（その台の nasne のアドレス）
- `AGENT_NAME`（例: `nasne2`。denpa の画面で見分けるため）
- 設定ボリューム（ペアリングの合言葉・カード ID・チャンネルの控えが
  入るため、台ごとに分けます。共有しないでください）

待ち受けポートはコンテナごとに分かれるので、同じ 25252 のままで
構いません。

`compose.yml` に 2 つ目のサービスを足す例です（1 台目の定義はそのまま）。

```yaml
services:
  denpa-nasne-agent:
    # （1 台目の定義。手順 2 のまま）

  denpa-nasne-agent-2:
    image: denpa-nasne-agent:0.1.0
    container_name: denpa-nasne-agent-2
    hostname: denpa-nasne-agent-2
    restart: unless-stopped
    environment:
      NASNE_URL: "http://<2台目のnasneのIPアドレス>:8301"
      AGENT_NAME: "nasne2"
      DENPA_VERSION: "v2.83.0" # ← 1 台目と同じ版
    volumes:
      - denpa-nasne-agent-2-config:/config
    networks:
      - denpa

volumes:
  denpa-nasne-agent-config:
  denpa-nasne-agent-2-config:
```

追加後の進め方は 1 台目と同じです。

1. 2 台目の nasne でも nasne-recpt1 が動いていて、IP が固定されている
   ことを確認します
2. `docker compose up -d` で 2 台目のエージェントを起動します
3. 登録用 URL を出して、denpa の設定「受信」→「エージェント」に
   追加します（1 台目とは別のエージェントとして登録されます）

   ```bash
   docker compose exec denpa-nasne-agent-2 denpa-nasne-agent --pair
   ```

4. チャンネル情報はエージェントごとに持つため、2 台目を対象に
   地デジのチャンネルスキャンを実行します。BS・CS の局は自動で入ります
5. `docker compose exec denpa-nasne-agent-2 denpa-nasne-agent --status`
   と denpa の画面で、チューナーがもう 1 台現れていることを確認します

なお、この複数台構成は開発環境に nasne が 1 台しかないため未検証です。
仕組み上は問題ないはずですが、実際に試した場合は結果を教えてください。

## 設定（環境変数）

| 名前 | 既定 | 意味 |
|---|---|---|
| `NASNE_URL` | （必須） | recpt1 のベース URL。例 `http://<nasneのIPアドレス>:8301` |
| `NASNE_DUAL` | （なし） | `1` なら地デジ系と衛星系を別チューナーとして申告する（nasne 側の `NASNE_RECPT1_DUAL=1` と合わせて使う） |
| `AGENT_NAME` | `nasne` | エージェントとチューナーの名前 |
| `AGENT_PORT` | `25252` | 待ち受けポート |
| `AGENT_HOST` | 全インターフェース | 待ち受けアドレス |
| `AGENT_PAIR_TOKEN` | ファイルから | 合言葉。空なら `<設定>/pair-token` を使う |
| `AGENT_CONFIG_DIR` | `./config` | tls・チャンネルの控え・カード ID の置き場（コンテナでは `/config`） |
| `DENPA_VERSION` | `v2.83.0` | `/denpa/about` で返す版（相手の denpa の版に合わせる） |

## 制限事項

- チューナーは 1 台として申告するので、地デジと衛星の同時受信はできない
- 録画後の復号（保存した TS の後処理）は行わない

## 実装について

新規に書いたもの。ペアリングと API の決まりは denpa の公開ドキュメント
（docs/agent.md）の仕様に沿い、他者のコードはコピーしていない。

nasne の死活監視（60 秒ごとに recpt1 の応答を確認）を持ち、繋がらない
状態が 3 分続くと、機材の異常として denpa に記録する（denpa の fault
通知の仕組みを使う）。

## ライセンス

AGPL-3.0（GNU Affero General Public License v3.0）。全文は LICENSE を参照。
