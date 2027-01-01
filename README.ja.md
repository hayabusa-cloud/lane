# lane

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/lane.svg)](https://pkg.go.dev/code.hybscloud.com/lane)
[![CI](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml)
[![Benchmarks](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/lane/branch/main/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/lane)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

[English](README.md) | [简体中文](README.zh-CN.md) | [Español](README.es.md) | **日本語** | [Français](README.fr.md)

CPU と GPU の計算を Go で宣言し、ブラウザーで実行します。

## 概要

`lane` は、ブラウザー上の CPU と GPU に計算を振り分けるための Go のプログラミングモデルとコンパイラーです。計算を Go の関数として書き、アプリケーションのどこで、いつ各結果が必要になるかを宣言します。

[ダッシュボード](#web-ページ--later-で結果を共有する)の各ビューには、応答時間の分布を示すグラフがあります。リクエスト数が 20 件を超える区間が 1 つでもあると、アラートが表示されます。画面が更新される直前にビュー 7 をクリックしたとします。アプリケーションがビュー 8 のアラートを先に読み取っても、クリックの判定結果はビュー 7 のアラートと一致する必要があります。

ビューを開く操作とクリックする操作を、それぞれ **イベント** として Go で一度ずつ宣言します。ビューを開くたびに、計算結果に新しい **バージョン** が割り当てられます。クリックをビューの子イベントとして宣言すると、クリックしたビューに対応するバージョンを参照できます。

クリックの処理をすぐに始め、処理の途中で結果を待てる場合は `Later` を使います。イベントの開始時点で結果が必要なら `Now` を使います。

コンパイラーは、値の使い方をすべて考慮して [計算の実行先](#値の使い方で変わる計算の配置)を決め、複数の処理で共有できるデータ転送をまとめます。ダッシュボードの初期設定では、同じビューのアラートとすべてのクリックが結果を共有するので、GPU から CPU に 4 バイトを 1 回コピーするだけで済みます。このコピーを「読み戻し」と呼びます。

ビルド時に `lane` は Go の `Build` 関数を 1 回実行して宣言を集め、JavaScript モジュールを生成します。必要に応じて WebGPU 用の WGSL シェーダーも組み込みます。アプリケーションはこのモジュールを読み込み、イベントごとに入力を渡します。ブラウザーに Go ランタイムは不要です。

[Go モジュールで lane を使う](#go-モジュールで-lane-を使う) · [実行例](#実行例) · [実行計画を確認する](#実行計画を確認する) · [イベント、カーネル、データ](#イベントカーネルデータ) · [テストとベンチマーク](#テストとベンチマーク)

## Go モジュールで lane を使う

[ダッシュボード](#web-ページ--later-で結果を共有する)は、GPU で求めた 2 つの値を使います。[レンダラー](examples/dashboard/histogram.mjs)は応答時間の分布を示すグラフを左右に分け、それぞれで最も高い棒を見つけます。`Above` は、どちらかの棒が表すリクエスト数が 20 件を超えるかどうかを判定します。

### Go でアラートの判定を宣言する

Go 1.27 以降を使うモジュールに `dashboard/dashboard.go` を作成します。先頭に `package dashboard` と `import "code.hybscloud.com/lane"` を書き、次の 2 つの関数を追加します。ここでは[ダッシュボードの補助関数 `Alert`](examples/dashboard/dashboard.go) の処理を `Build` にまとめて示します。

```go
func Above(left, right uint32) bool { return max(left, right) > 20 }

func Build(view lane.Event) {
	left := lane.GPUInput[uint32](view, "left")
	right := lane.GPUInput[uint32](view, "right")
	high := lane.Map2(Above, left, right)
	lane.Later(view, "alert", high)
	press := view.Child("press")
	lane.Later(press, "inspect", high)
}
```

Go の `high` はアラートのフラグを参照する `lane.Value[bool]` 型のハンドルです。2 回の `Later` 呼び出しに同じハンドルを渡すと、アラートとクリックで 1 回の比較結果を共有できます。

モジュールのルートで次のコマンドを実行し、`lane` を依存関係に追加して `dashboard.mjs` を生成します。手元の `lane` を使う場合は、先に `replace` ディレクティブを追加してください。

```sh
go get code.hybscloud.com/lane
go run code.hybscloud.com/lane/cmd/lane build -o dashboard.mjs ./dashboard
```

### JavaScript で結果を読み取る

次のコードを `dashboard.mjs` と同じディレクトリにあるブラウザー用のモジュールに保存し、HTTPS または localhost 経由で読み込みます。[サンプルを起動](#実行例)して、ダッシュボードを開いたブラウザーのコンソールに貼り付けても実行できます。

`word` は各ピーク値を別々の WebGPU `STORAGE` バッファーに書き込みます。ビュー 7 と 8 を順に開き、新しいビューのアラートを先に読み取ってから、ビュー 7 のクリック結果を読み取ります。

```js
const { create } = await import("./dashboard.mjs");
const adapter = await navigator.gpu?.requestAdapter();
if (!adapter) throw new Error("No compatible WebGPU adapter was found.");
const device = await adapter.requestDevice();
try {
  const open = await create(device);

  function word(count) {
    const buffer = device.createBuffer({
      size: 4, usage: GPUBufferUsage.STORAGE, mappedAtCreation: true,
    });
    new DataView(buffer.getMappedRange()).setUint32(0, count, true);
    buffer.unmap();
    return buffer;
  }

  const view7 = open({ left: word(20), right: word(17) });
  const press = view7.child("press");
  const view8 = open({ left: word(18), right: word(21) });
  view7.close();

  console.log(await view8.results.alert, await press.results.inspect);
  view8.close();
} finally {
  device.destroy();
}
```

コンソールには `true false` と表示されます。ビュー 8 で最も高い棒は 21 件を表します。`view7.close()` を呼んだ後も、クリックで得られるのは、最大で 20 件だったビュー 7 の判定結果です。

アプリケーションでは、次のビューにも `open` を再利用し、デバイスを使い終えた時点で `device.destroy()` を呼び出します。CPU だけで動くモジュールでは、デバイスを指定せずに `await create()` を呼びます。[初期化をキャンセル](MODEL.md#opening-and-closing-events)できるようにするには、`create(device, signal)` の第 2 引数に `AbortSignal` を渡します。

## 実行例

64 ビット版の Go 1.27 以降を使い、リポジトリのルートからプレビューサーバーを起動します。

```sh
go run ./examples/serve.go
```

サーバーは起動時にサンプルをコンパイルし、[zh2](https://code.hybscloud.com/zh2) を使ってメモリー上のページとモジュールを HTTP/2 で配信します。サンプルを編集したらサーバーを再起動してください。

既定では一時的な HTTPS 証明書を使うため、ブラウザーに警告が表示されることがあります。ブラウザーが信頼する `127.0.0.1` 用の証明書を使うには、コマンドに `-cert cert.pem -key key.pem` を追加します。

WebGPU に対応したブラウザーで、次の 3 つのサンプルを操作してみてください。同じサーバーから[応用例](#応用例)も開けます。

| 実行例 | 結果を使うタイミング | ブラウザー側のコード | 読み戻し |
|---|---|---|---|
| [Latency monitor](https://127.0.0.1:8080/) | [`Later`](#web-ページ--later-で結果を共有する) · クリックの処理中に結果を待つ | `await press.results.inspect` | ビューごとに 4、8、または 12 バイト |
| [Drift](https://127.0.0.1:8080/particles/) | [`Now` と `Later`](#2d-ゲーム--移動と得点判定) · カーソルをすぐに動かし、得点は後で更新する | `step.results.cursor` と `await step.results.caught` | 1 ステップに 4 バイト |
| [Beacon Towers](https://127.0.0.1:8080/picking/) | [`After`](#3d-ゲーム--after-で選択を確定する) · ID を待ってから確定処理を始める | `await probe.ready.confirm` | 選択ごとに 4 バイト |

各ページで **Execution plan** を開くと、CPU と GPU がそれぞれどの計算を担当するかがわかります。WebGPU が使えなくても実行計画は比較できます。以下のスクリプトは WebGPU を有効にし、各ページのブラウザーコンソールで実行してください。

### Web ページ · Later で結果を共有する

**Alert only** モードで **View 7** をクリックし、次に **New view** を押します。画面にはビュー 8 と 9 が表示されますが、選択結果は `Picked view 7 · 20 or below` のままです。

[Go の宣言](#go-でアラートの判定を宣言する)で、アラートと各クリックが同じフラグを参照するようにしています。JavaScript で `open({ left, right })` を呼ぶと、[ビューのインスタンス](MODEL.md#a-value-has-an-owner)が作られ、読み戻しが始まります。クリックのハンドラーはそのインスタンスで `view.child("press")` を呼び、`await press.results.inspect` で結果を受け取ります。

`Later` で要求した結果の Promise は個別にキャンセルできます。同じビューを 10 回クリックしても、読み戻すのは 4 バイトです。ビューを 2 つ開くと、クリックがなくても 8 バイトを読み戻します。

**Show peaks**、**Pin to GPU** の順に切り替えてみてください。アラートは変わりません。比較を実行する場所と [CPU に戻るバイト数](#値の使い方で変わる計算の配置)の違いを確認できます。

<details>
<summary>ブラウザーのコンソール · アラートをキャンセルしてクリックの結果を受け取る</summary>

```js
const { create } = await import("./dashboard.mjs");
const { histogram, samples } = await import("./histogram.mjs");
const adapter = await navigator.gpu?.requestAdapter();
if (!adapter) throw new Error("No compatible WebGPU adapter was found.");
const device = await adapter.requestDevice();
try {
  const open = await create(device);
  const draw = await histogram(device);

  for (const number of [7, 8]) {
    const view = draw(document.createElement("canvas"), samples(number), open);
    const press = view.child("press");
    const alert = view.results.alert.catch(error => error.name);
    view.cancel("alert");
    view.close();
    console.log(number, await alert, await press.results.inspect);
  }
} finally {
  device.destroy();
}
```

コンソールには `7 AbortError false` と `8 AbortError true` が表示されます。アラートをキャンセルすると、その Promise だけが拒否されます。ビューを閉じると新しいクリックは受け付けなくなりますが、すでに始まった処理は完了します。[ダッシュボードのテスト](https://127.0.0.1:8080/verify.html)では、手書きの WebGPU パスと結果を比較します。

</details>

### 2D ゲーム · 移動と得点判定

[Drift](examples/particles/index.html) でポインターか矢印キーを使ってリングを動かし、**Step** を押します。カーソルの座標はすぐに表示されます。リングに入った金色の粒子の数が GPU から届くと、得点が更新されます。**Play** を押して、480 ステップ以内に 160 個集めてみてください。

各ステップの開始時点で、CPU にはカーソルの座標値が 2 つ、GPU には粒子が 8,192 個あります。[Go プログラム](examples/particles/particles.go)の `Build` では、すぐに必要なカーソルの位置と、後から受け取る粒子の獲得数を宣言します。

```go
x := lane.CPUInput[uint32](step, "x")
y := lane.CPUInput[uint32](step, "y")
cursor := lane.Map2(center, x, y)
lane.Now(step, "cursor", cursor)

field := lane.GPUInput[[]uint32](step, "field")
next := lane.EachWith(drift, field, cursor)
lane.Store(step, "vertices", next)
lane.Later(step, "caught", lane.Reduce(add, lane.Each(hit, next)))
```

`Now` を使うと、[ゲーム](examples/particles/game.mjs)はカーソルの位置をすぐに読み取れます。CPU は 2 つの座標値を 4 バイトの 1 ワードにまとめ、ステップごとに 1 回だけ GPU に送ります。`EachWith` は全粒子の計算にこのワードを使います。`Store` は更新後の粒子データを 32 KiB のバッファーに書き込み、[レンダラー](examples/particles/field.mjs)はそのバッファーを直接使って描画します。

`Reduce` が新たに獲得した粒子の数を集計します。CPU に戻るのは 4 バイトの合計値だけです。描画コマンドを送信し、合計値を受け取ったら、ゲームは 2 つのバッファーを入れ替えて次のステップに進みます。

<details>
<summary>ブラウザーのコンソール · 2 個の粒子のうち 1 個を獲得する</summary>

```js
const { create } = await import("./particles.mjs");
const adapter = await navigator.gpu?.requestAdapter();
if (!adapter) throw new Error("No compatible WebGPU adapter was found.");
const device = await adapter.requestDevice();
try {
  const open = await create(device);
  const { STORAGE, COPY_DST, VERTEX } = GPUBufferUsage;
  const field = device.createBuffer({ size: 8, usage: STORAGE | COPY_DST });
  const vertices = device.createBuffer({ size: 8, usage: STORAGE | VERTEX });

  const gold = 1 << 30;
  device.queue.writeBuffer(field, 0, new Uint32Array([gold | 99, gold | 66]));
  const step = open({ x: 100, y: 1, field, vertices });
  const { cursor, caught } = step.results;
  step.close();
  await step.results.vertices;
  console.log(cursor, await caught);
} finally {
  device.destroy();
}
```

コンソールには `1124 1` と表示されます。カーソルの座標 `(100, 1)` は `100 + 1024` で表されます。1 個は中心に到達します。もう 1 個は中心から 33 の位置にあり、半径 32 のリングのすぐ外側です。[ブラウザーのテスト](https://127.0.0.1:8080/particles/verify.html)では、すべての粒子を別の計算結果と照合します。

</details>

### 3D ゲーム · After で選択を確定する

Beacon Towers では、GPU がブロックを特定している間にプレビューの処理を始められます。選択の確定処理は、ブロックの ID が判明してから始めます。

ビュー 7 の中央にある金色の屋根を選びます。カメラを回転させてから **New view**、**Confirm selection** の順に押すと、`Confirmed block 713 from view 7` と表示されます。異なる 3 つのビューで金色の塔を選んで確定するとクリアです。

画面に見えているブロックを特定できるように、[レンダラー](examples/picking/scene.mjs)は同じ深度テストの結果を使って色とオブジェクト ID を書き込みます。[ゲーム](examples/picking/index.html)は座標を 512 × 384 の画像の範囲に収めます。[選択処理](examples/picking/picking.go)では、`r32uint` 形式のテクスチャーからそのピクセルの ID を読み取ります。

```go
func address(x, y uint32) uint32 { return y*512 + x }

func Build(view lane.Event) {
	ids := lane.Texture(view, "ids")
	probe := view.Child("probe")
	x := lane.CPUInput[uint32](probe, "x")
	y := lane.CPUInput[uint32](probe, "y")
	id := lane.At(ids, lane.Map2(address, x, y))
	lane.Later(probe, "preview", id)

	confirm, ready := lane.After(probe, "confirm", id)
	lane.Now(confirm, "id", ready)
}
```

プレビューと確定処理は、1 回の読み戻しで得た 4 バイトを共有します。`After` は子イベント `confirm` を宣言し、ID が利用できることを開始条件にします。戻り値のハンドル `ready` は開始時点で値を読めることが保証されているため、`Now` に渡せます。元の `id` を渡すとコンパイルエラーになります。

`await probe.ready.confirm` を実行してから `probe.child("confirm")` を呼びます。準備ができる前に呼ぶと例外が発生し、イベントはキューに入りません。

<details>
<summary>ブラウザーのコンソール · シーンを閉じてから選択を確定する</summary>

```js
const { renderer } = await import("./scene.mjs");
const adapter = await navigator.gpu?.requestAdapter();
if (!adapter) throw new Error("No compatible WebGPU adapter was found.");
const device = await adapter.requestDevice();
try {
  const draw = await renderer(device);
  const scene = draw(document.createElement("canvas"), 7);
  const probe = scene.probe(256, 163);
  scene.close();

  await probe.ready.confirm;
  console.log(await probe.results.preview, probe.child("confirm").results.id);
  probe.close();
} finally {
  device.destroy();
}
```

コンソールには `713 713` と表示されます。シーンを閉じると新しい照会はできなくなります。すでに開始した照会は選択した ID を保持します。[選択のテスト](https://127.0.0.1:8080/picking/verify.html)では得点と再スタートも確認します。

</details>

既存の子イベントには `lane.Require(confirm, id)` の戻り値を `Now` に渡します。複数の関数が[個別に前提条件を追加](MODEL.md#combining-requirements)できます。[2 点を選ぶ例](cmd/lane/testdata/requirements/requirements.go)では、1 つの Promise で両端の点とラベル配列がそろうのを待ちます。[ブラウザーのテスト](https://127.0.0.1:8080/requirements/verify.html)では 2 件の選択を逆順に確定します。

### 応用例

プレビューサーバーには次の 5 つのテストもあります。各ページを開くとテストが実行されます。リンク先のソースコードで実装を確認できます。

| ブラウザーのテスト | コードで確認できること |
|---|---|
| [並列計算](https://127.0.0.1:8080/parallel/verify.html) | CPU と GPU で[同じ関数](examples/parallel/transform/transform.go)を実行した結果を比較し、[CPU の計算結果が次の GPU パスに渡る流れ](examples/parallel/parallel.go)を確認します。 |
| [配列の混在](https://127.0.0.1:8080/fields/verify.html) | [2 回の書き込みと 1 回のリダクション](examples/fields/fields.go)で 1 回のアップロードを共有します。 |
| [シミュレーション](https://127.0.0.1:8080/simulation/verify.html) | `Carry` は [CPU 上の時刻と GPU 上の位置](INTEGRATION.md#a-frame-is-a-version)をまとめて確定します。どちらかの更新に失敗すると、リビジョンは変わりません。 |
| [間接描画](https://127.0.0.1:8080/visibility/verify.html) | [描画](INTEGRATION.md#keep-the-draw-on-the-gpu)に使う選択済みの ID と頂点数を GPU 上に保持します。 |
| [立体視での選択](https://127.0.0.1:8080/inspection/verify.html) | 同じリビジョンの[左右の画像とボクセル](INTEGRATION.md#confirm-a-stereo-selection)でオブジェクト ID が一致することを確認します。 |

シミュレーションでは、現在のフレームの位置データを次のフレームに引き継ぎます。`go run ./cmd/lane explain ./examples/simulation moved` を実行して、`carry view/moved into view/positions on the next revision` という行を探してください。フレームが確定すると、結果 `moved` が次のフレームの入力 `positions` になります。

## 実行計画を確認する

リポジトリのルートで次のコマンドを実行し、ダッシュボードの `inspect` の結果をたどります。GPU もプレビューサーバーの起動も不要です。どのコマンドも[パッケージの初期化コードと `Build` を実行します](MODEL.md#translation-and-checks)。

```sh
go run ./cmd/lane check ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard inspect
go run ./cmd/lane build ./examples/dashboard
```

`check` はイベント数 2、結果数 2、転送量 4 バイトと報告します。`explain` の出力をたどると、クリックの結果 `inspect` を計算したビューがわかります。

```text
view/press/inspect: Later Above(left, right), bound to view (1 parent hop)
  v0 = GPU input view/left (STORAGE, binding 0), keep through GPU submission at view
  v1 = GPU input view/right (STORAGE, binding 1), keep through GPU submission at view
  v2 = GPU (automatic) Above(v0, v1) at dashboard.go:17:10
  copy 4 bytes for v2 once per view, decode word 0 (4 bytes in one map)
  share the same word with view/alert
```

`1 parent hop` は、クリックが 1 つ上の親イベントであるビューから値を読み取ることを示します。GPU はビューごとに `Above` を 1 回だけ実行します。アラートとクリックが読み取るのは、`word 0` と表示された同じ 4 バイトです。`inspect` を省略すると[計画全体](MODEL.md#reading-a-plan)を確認できます。同名の結果がある場合はフルパス `view/press/inspect` で指定します。

`build` は現在のディレクトリに `lane.mjs` という名前でモジュールを出力します。`-export-plan` を付けると、実行計画の説明全文を `plan` という文字列として `create` と一緒にインポートできます。プレビューサーバーはこのオプションを使い、各ページのモジュールを生成したときの実行計画を表示します。

### 値の使い方で変わる計算の配置

[ダッシュボード](https://127.0.0.1:8080/)の 3 つのボタンで、個別にコンパイルした Go プログラムを切り替えます。どれも同じ `Above` 関数を使います。最初の 2 つでは `Map2` を使って実行先の選択をコンパイラーに任せています。

| モード | CPU が必要とする値 | `Above` の実行先 | ビューごとの GPU → CPU |
|---|---|---|---|
| [Alert only](examples/dashboard/dashboard.go) | アラートのフラグ | GPU | 4 バイト |
| [Show peaks](examples/dashboard/details/details.go) | 左右の最大値とフラグ | CPU | 8 バイト |
| [Pin to GPU](examples/dashboard/pinned/pinned.go) | 左右の最大値とフラグ（`OnGPU2` を使用） | GPU | 12 バイト |

**Alert only** と **Show peaks** では、表示のために CPU が必要とするデータが異なります。[詳細表示](examples/dashboard/details/details.go)では、元の `Alert` 関数をそのまま使い、左右の最大値も要求します。

```go
left, right := dashboard.Alert(view)
lane.Later(view, "leftCount", left)
lane.Later(view, "rightCount", right)
```

両方の値が CPU に届けば、追加の転送なしでフラグを計算できます。**Pin to GPU** では `OnGPU2` で比較を GPU に固定するため、フラグを表すもう 1 ワードを CPU に転送します。リポジトリのルートで 3 つの実行計画を比較してみてください。

```sh
go run ./cmd/lane explain ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard/details
go run ./cmd/lane explain ./examples/dashboard/pinned
```

自動配置では、すべての入力が CPU 上でそろっているスカラー演算は CPU で実行します。実行先を選べる場合、コンパイラーは[スカラー値の転送コストと実行コストの合計](MODEL.md#what-placement-minimizes)を最小にします。`Cost` では 32 ビットの 1 ワードを転送するコストを単位として、CPU と GPU それぞれの実行コストを指定できます。既定値はどちらも 0 です。各イベントを 1 回ずつ数え、発生頻度やレイテンシーは考慮しません。

### 結果を読み取れるタイミングを確認する

**計算の配置**で決まるのは関数の実行先です。[**結果をいつ使えるか**](MODEL.md#when-an-answer-becomes-usable)は入力がそろう時点にも左右されます。**Show peaks** では `Above` を CPU で実行しますが、GPU から両方の値が届くまで計算を待つ必要があります。そのため、フラグを `Now` で要求するとコンパイルエラーになります。

[自分の Go モジュール](#go-モジュールで-lane-を使う)の `dashboard/dashboard.go` で、`lane.Later(press, "inspect", high)` を `lane.Now(press, "inspect", high)` に置き換えます。モジュールのルートで `go run code.hybscloud.com/lane/cmd/lane check ./dashboard` を実行します。Go の型は一致しますが、GPU の結果が届く前にクリックされる可能性があるため、[開始時に値を使えるかどうかの検査](MODEL.md#diagnosing-a-rejected-now)でエラーになります。

- クリックの処理をすぐに始めるには、`Later` に戻し、結果が必要になった時点で `await press.results.inspect` を実行します。
- 処理の開始時にフラグを読むには、`lane.Now(press, "inspect", lane.Require(press, high))` を使います。JavaScript の例で `const press = view7.child("press")` の直前に `await view7.ready.press` を挿入すると、`press.results.inspect` を `await` なしで読めます。

どちらかの変更を加えたら、`dashboard.mjs` を再生成し、ページを再読み込みします。どちらの方法でも `true false` と表示されます。

## イベント、カーネル、データ

[計算モデル](MODEL.md) · [ブラウザーとの連携](INTEGRATION.md)

- `Build` の実行中、すべてのイベントと値を 1 つのゴルーチンで宣言します。イベントからは、そのイベント自身と祖先の値を参照できます。[別の Go パッケージ](MODEL.md#composing-go-packages)にハンドルを渡すと計算を共有できます。`Map` を 2 回呼ぶと 2 つの計算が宣言されます。
- 同じイベント内の入力、子イベント、結果には、それぞれ異なる名前を付けます。有効な UTF-8 を使い、空の名前や空白だけの名前は使えません。`/`、CR、LF、NUL は使用できません。
- *カーネル*はブラウザー向けに変換される Go 関数です。型パラメーターを持たない名前付きの純粋関数を演算子に直接渡します。引数はスカラー 1 個または 2 個、戻り値はスカラー 1 個です。対応する式、先行評価、数値の制約については[カーネルの規則](MODEL.md#kernel-rules)を参照してください。

### 結果を受け取るタイミング

| Go | ブラウザーでの結果の受け取り方 |
|---|---|
| `Now` | イベントの開始時点で `event.results[name]` を直接読めます。 |
| `Later` | 結果を待たずにイベントを開始できます。値が必要になったら `await event.results[name]` を実行します。 |
| `After` | 祖先イベントの値を待つ子イベントを新たに宣言します。開始前に `await parent.ready[name]` を実行します。 |
| `Require` | 既存の子イベントに開始条件を追加します。すべての条件がそろうのを、1 つの Promise `parent.ready[name]` で待てます。 |

### 入力と配列

イベントの開始時に入力を名前で渡します。`uint32` のような単一の値をスカラー、32 ビットのワードを並べた配列をフィールドと呼びます。`GPUInput` には、`create` に渡したデバイス上のマップされていない `GPUBuffer` を指定します。

| Go の型 | `CPUInput` | `GPUInput` |
|---|---|---|
| `uint32` | `number` · 0 以上 2³² − 1 以下の整数 | `STORAGE` バッファーの先頭ワードをリトルエンディアンで読み取る |
| `bool` | `boolean` | `uint32` と同じ配置で、ゼロ以外の値はすべて真 |
| `float32` | `number` · binary32 に丸めた後も有限の値 | `STORAGE` バッファーの先頭ワードを `f32` として解釈する |
| `[]uint32` | `Uint32Array` | バイト数は 4 の倍数。要素の選択や直接の読み戻しには `COPY_SRC`、計算には `STORAGE`、両方に使う場合は両方のフラグが必要 |

### 配列の操作

`Len` は要素を読み出さずにワード数を取得します。長さは 0 でも構いません。`At` には [CPU 上ですぐに使える範囲内の添字](MODEL.md#when-the-index-is-pending)を渡します。同じイベントの 1 回の実行で[配列と添字のハンドルを再利用](MODEL.md#sharing-a-selected-word)すると、GPU 上の入力配列ごとに 1 回の 4 バイトのコピーを共有できます。

各ワードの変換には `Each`、位置も使う場合は `EachIndex` を使います。[`EachWith`](MODEL.md#one-scalar-for-a-field) は、フレームの時間刻みなど、すでに利用できるスカラー値を各ワードに共通の引数として渡します。`Zip` は同じ長さの配列を要素ごとに組み合わせます。配列全体を返す場合や書き込む場合、またはリダクションを行う場合には、空の配列は使えません。

[`Reduce`](MODEL.md#ordered-reductions) は CPU でも GPU でも同じ順序で、隣り合う要素を 2 個ずつまとめます。たとえば、`[10, 3, 5, 1, 2]` に減算を適用すると `((10 - 3) - (5 - 1)) - 2 = 1` になります。CPU ですぐに計算できるリダクションで、フレーム間で変わるワードが少ない場合は、[`Memo`](INTEGRATION.md#updating-a-reduction-across-frames) で前回の計算木をメモリに保持すると、再計算を減らせます。

[間接描画の例](examples/visibility/visibility.go)では、表示するオブジェクトの ID と個数が必要です。ID を `[7, 4, 9]`、マスクを `[1, 0, 2]` とすると、マスクがゼロ以外の位置にある ID が選ばれます。

| 操作 | 結果 | 意味 |
|---|---|---|
| [`Compact`](INTEGRATION.md#fields-and-numerical-kernels) | `[7, 9, 0]` | 選択した ID を元の順序で先頭に詰め、残りをゼロで埋めます。 |
| `Rank` | `[1, 1, 2]` | 各位置までに選択した ID の数を求めます。この例では各 ID が 1 つの頂点に対応するため、最後のワードが頂点数になります。 |

CPU で必要なのが先頭に詰めた ID だけなら、コンパイラーは ID とマスクの各要素を計算する処理と、選んだ ID を詰める処理を 1 つのループにまとめられます。

### バッファーの寿命

- 借用した配列は、子孫イベントでの利用も含め、CPU での最後の読み取りまたは GPU への最後のコマンド送信が終わるまで変更しないでください。返された `Uint32Array` はそれぞれ[独立したスナップショット](MODEL.md#field-snapshots)です。
- `Store` ごとに十分な容量のマップされていない `STORAGE` バッファーを用意します。入力や使用中のほかの出力先との兼用はできません。`await occurrence.results[name]` でバッファーを受け取ります。書き込みを送信した後でも、結果の Promise が拒否されることがあります。
- 遅延書き込みの結果の受け取りをキャンセルした場合は、`await occurrence.done` で[そのイベントの後処理](MODEL.md#store-receipts-and-buffer-reuse)を待ってからバッファーを再利用します。子イベントや GPU の処理は続いている場合があります。
- デバイスが失われたら、新しいデバイスで `create` を呼び直します。

## テストとベンチマーク

- `go test ./...` はコンパイラーと Go の参照実装を検査します。Node.js 22 以降がある場合は、模擬デバイスで複数の完了順序も再現します。
- `go run ./examples/serve.go -verify google-chrome` はソフトウェア WebGPU アダプターの SwiftShader で[ブラウザーのテスト](MODEL.md#browser-checks)を実行します。`google-chrome` の代わりにほかの Chromium 系ブラウザーのパスも指定できます。ブラウザーにアダプターの選択を任せるには `-software=false` を追加し、実行結果で使用したアダプターを確認してください。
- [ベンチマークガイド](BENCHMARKS.md)では、コンパイル、Go での再現実行、ブラウザーでの結果の受け渡しを個別に測定する方法を説明します。

## ライセンス

[MIT](LICENSE) · ©2026 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
