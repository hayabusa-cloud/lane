# lane

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/lane.svg)](https://pkg.go.dev/code.hybscloud.com/lane)
[![CI](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml)
[![Benchmarks](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/lane/branch/main/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/lane)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

[English](README.md) | **简体中文** | [Español](README.es.md) | [日本語](README.ja.md) | [Français](README.fr.md)

用 Go 编写计算逻辑，在浏览器中利用 CPU 和 GPU 执行。

## 概述

`lane` 是一套 Go 编程模型和编译器，用于在浏览器中协调 CPU 和 GPU 上的计算。你用 Go 函数描述计算过程，再声明应用的哪些部分需要这些结果，以及何时需要。

以[仪表盘](#网页--用-later-共享结果)上的两张图表 View 7 和 View 8 为例。每张图表都会在最高柱的样本数超过 20 时发出提示。点击 View 7 时，即使 GPU 先算出了 View 8 的结果，点击后显示的答案也应该与 View 7 的提示一致。

打开视图和点击视图都是**事件**。每种事件只需在 Go 中声明一次。每打开一个视图，同一项计算就会产生一个新**版本**的结果。将点击声明为视图的子事件，就能让每次点击都使用所点视图对应的版本。

使用 `Later`，点击处理函数可以立即开始执行，在处理过程中等待对应的结果。游戏里移动光标这样的操作则需要立即得到答案，这时用 `Now`。编译器会综合考虑这些时间要求，[安排 CPU 和 GPU 上的计算](#使用方如何影响计算位置)。在仪表盘的默认模式下，同一视图的提示和所有点击共享一次*回读*，也就是从 GPU 向 CPU 复制 4 字节数据。

构建时，`lane` 会执行一次 Go 函数 `Build`，生成 JavaScript 模块。如果需要 WebGPU，模块中还会包含相应的 WGSL 着色器。应用导入模块，提供输入并显示结果。浏览器无需 Go 运行时。

[运行示例](#运行示例) · [查看执行计划](#查看执行计划) · [在 Go 模块中使用 lane](#在-go-模块中使用-lane) · [计算模型](MODEL.md) · [浏览器集成](INTEGRATION.md)

## 运行示例

使用 64 位的 Go 1.27 或更高版本，在仓库根目录启动预览服务器。

```sh
go run ./examples/serve.go
```

服务器在启动时编译示例，再通过 [zh2](https://code.hybscloud.com/zh2) 以 HTTP/2 从内存中提供示例页面和模块。修改示例后，请重启服务器。

服务器默认使用临时 HTTPS 证书，浏览器可能会显示警告。如果已有适用于 `127.0.0.1` 且受浏览器信任的证书，请在命令末尾加上 `-cert cert.pem -key key.pem`。

请用支持 WebGPU 的浏览器打开下面的页面。三个示例分别展示了应用在什么时刻需要计算结果。

| 示例 | 何时需要结果 | 浏览器代码 | 回读量 |
|---|---|---|---|
| [Latency monitor](https://127.0.0.1:8080/) | [`Later`](#网页--用-later-共享结果) · 在点击处理函数中等待结果 | `await press.results.inspect` | 每个视图 4、8 或 12 字节 |
| [Drift](https://127.0.0.1:8080/particles/) | [`Now` 和 `Later`](#2d-游戏--先移动再计分) · 立即移动光标，稍后统计捕获数 | `step.results.cursor` | 每步 4 字节 |
| [Beacon Towers](https://127.0.0.1:8080/picking/) | [`After`](#3d-游戏--用-after-确认选择) · 等 ID 就绪后再开始确认 | `await probe.ready.confirm` | 每次选择 4 字节 |

在任一页面展开 **Execution plan**，即可查看编译器如何分配计算任务。即使没有 WebGPU，也能比较各个执行计划。要试用下面的脚本，请启用 WebGPU 并在对应页面的浏览器控制台中运行。

### 网页 · 用 Later 共享结果

选择 **View 7**，然后点击 **New view**。屏幕上显示的是视图 8 和 9，选择结果仍是 `Picked view 7 · 20 or below`。

先看 **Alert only** 模式。[渲染器](examples/dashboard/histogram.mjs)在 GPU 上统计每个延迟区间的请求数，找出图表左右两半各自最高的柱子。[仪表盘](examples/dashboard/dashboard.go)判断两个峰值中较大的那个是否超过 20。为了便于阅读，这里将辅助函数的逻辑直接写在 `Build` 中。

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

在 Go 中，`high` 是一个 `Value[bool]` 句柄，两次调用 `Later` 都用它指向同一项计算。在 JavaScript 中，`open({ left, right })` 创建一个[视图实例](MODEL.md#a-value-has-an-owner)并开始回读。调用 `view.child("press")` 就能把这次点击关联到该视图。

点击处理函数可以立即开始执行，再用 `await press.results.inspect` 等待结果。每个 `Later` 结果都有独立的、可取消的 Promise，而同一视图的所有点击共享一次传输。一个视图即使被点击十次，也只传输 4 字节。两个视图即使都没人点击，也会传输 8 字节。

依次切换到 **Show peaks** 和 **Pin to GPU**。提醒的内容保持不变。观察比较运算在哪里执行，以及[有多少字节传回 CPU](#使用方如何影响计算位置)。

<details>
<summary>浏览器控制台 · 取消提醒，保留点击结果</summary>

```js
const { create } = await import("./dashboard.mjs");
const adapter = await navigator.gpu.requestAdapter();
const device = await adapter.requestDevice();
const open = await create(device);

function word(count) {
  const buffer = device.createBuffer({
    size: 4, usage: GPUBufferUsage.STORAGE, mappedAtCreation: true,
  });
  new DataView(buffer.getMappedRange()).setUint32(0, count, true);
  buffer.unmap();
  return buffer;
}

for (const count of [20, 21]) {
  const left = word(19), right = word(count);
  const view = open({ left, right });
  const press = view.child("press");
  const alert = view.results.alert.catch(error => error.name);
  view.cancel("alert");
  view.close();
  console.log(count, await alert, await press.results.inspect);
  left.destroy();
  right.destroy();
}
device.destroy();
```

控制台输出 `20 AbortError false` 和 `21 AbortError true`。取消提醒只会让该提醒的 Promise 被拒绝。关闭视图后无法再发起新的点击，已有的点击仍会完成。[仪表盘测试](https://127.0.0.1:8080/verify.html)将结果与手写的 WebGPU 计算通道进行比对。

</details>

### 2D 游戏 · 先移动，再计分

在 [Drift](examples/particles/index.html) 中，用鼠标或方向键移动圆环，然后点击 **Step**。光标坐标会立即显示。GPU 返回进入圆环的金色粒子数后，得分随之更新。点击 **Play**，尝试在 480 步内收集 160 个金色粒子。

[Go 程序](examples/particles/particles.go)在 `Build` 中声明这两个结果。每一步开始时，CPU 上有两个坐标值，GPU 上有 8,192 个粒子。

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

`Now` 让[游戏](examples/particles/game.mjs)立即读到打包为一个 4 字节整数的光标坐标。`EachWith` 让所有粒子共享这个整数。`Store` 把更新后的粒子数据写入一个 32 KiB 的缓冲区，[渲染器](examples/particles/field.mjs)直接用这个缓冲区绘制。

`Reduce` 汇总这一步新捕获的粒子数。传回 CPU 的只有这个 4 字节的计数。提交绘制命令并收到计数后，游戏交换两个缓冲区，进入下一步。

<details>
<summary>浏览器控制台 · 捕获两个粒子中的一个</summary>

```js
const { create } = await import("./particles.mjs");
const adapter = await navigator.gpu.requestAdapter();
const device = await adapter.requestDevice();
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
device.destroy();
```

控制台输出 `1124 1`。光标坐标 `(100, 1)` 编码为 `100 + 1024`。一个粒子到达圆心，另一个与圆心相距 33，刚好落在半径为 32 的圆环外。[浏览器测试](https://127.0.0.1:8080/particles/verify.html)用另一套独立的计算逐个核对粒子。

</details>

### 3D 游戏 · 用 After 确认选择

在 Beacon Towers 中，预览可以等待 GPU 返回方块的 ID。确认选择时，游戏则需要在确认事件开始时就拿到这个 ID。

选中视图 7 中央的金色屋顶。旋转镜头，依次点击 **New view** 和 **Confirm selection**。游戏会显示 `Confirmed block 713 from view 7`。在三个不同视图中分别确认金色塔楼即可获胜。

为了识别画面中可见的方块，[渲染器](examples/picking/scene.mjs)根据同一次深度测试的结果写入颜色和对象 ID。[游戏](examples/picking/index.html)将坐标限制在 512 × 384 的图像范围内，[选取代码](examples/picking/picking.go)再从 `r32uint` 纹理中读取该像素的 ID。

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

预览和确认共用一次 4 字节的回读。`After` 创建子事件 `confirm`，并要求它在 ID 就绪后才能开始。把 `After` 返回的句柄 `ready` 传给 `Now`，就能在确认事件开始时直接读取 ID。如果传入原来的 `id`，编译就会失败。

先执行 `await probe.ready.confirm`，再调用 `probe.child("confirm")`。过早调用会抛出异常，事件也不会排队等待。

<details>
<summary>浏览器控制台 · 先关闭场景，再确认选择</summary>

```js
const { renderer } = await import("./scene.mjs");
const adapter = await navigator.gpu.requestAdapter();
const device = await adapter.requestDevice();
const draw = await renderer(device);
const scene = draw(document.createElement("canvas"), 7);
const probe = scene.probe(256, 163);
scene.close();

await probe.ready.confirm;
console.log(await probe.results.preview, probe.child("confirm").results.id);
probe.close();
device.destroy();
```

控制台输出 `713 713`。场景关闭后不能再发起新的选取，已有的选取仍保留对象 ID。[选取测试](https://127.0.0.1:8080/picking/verify.html)还会检查计分和重新开始的行为。

</details>

如果子事件已经存在，把 `lane.Require(confirm, id)` 的返回值传给 `Now` 即可。多个辅助函数可以[分别声明前置条件](MODEL.md#combining-requirements)。在[两点选取示例](cmd/lane/testdata/requirements/requirements.go)中，同一个 Promise 要等两个端点和标签数组都就绪后才会兑现。[浏览器测试](https://127.0.0.1:8080/requirements/verify.html)按相反的顺序确认两次选择。

## 查看执行计划

要查看编译器如何让提醒和点击共享计算结果，请在仓库根目录另开一个终端。以下三个命令和预览服务器都会[执行包的初始化代码和 `Build`](MODEL.md#translation-and-checks)。

```sh
go run ./cmd/lane check ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard inspect
go run ./cmd/lane build ./examples/dashboard
```

`check` 报告两个事件、两个结果和 4 字节的传输量。顺着 `explain` 的输出，可以从点击事件的 `inspect` 结果追溯到计算它的视图。

```text
view/press/inspect: Later Above(left, right), bound to view (1 parent hop)
  v0 = GPU input view/left (STORAGE, binding 0), keep through GPU submission at view
  v1 = GPU input view/right (STORAGE, binding 1), keep through GPU submission at view
  v2 = GPU (automatic) Above(v0, v1) at dashboard.go:17:10
  copy 4 bytes for v2 once per view, decode word 0 (4 bytes in one map)
  share the same word with view/alert
```

`1 parent hop` 表示向上一级就能找到点击事件所属的视图。GPU 对每个视图只执行一次 `Above`。两个处理函数读取的都是 `word 0`，也就是同一份 4 字节数据。省略 `inspect` 可查看[完整计划](MODEL.md#reading-a-plan)。如果结果重名，请使用完整路径 `view/press/inspect`。

`build` 将模块写入当前目录下的 `lane.mjs` 文件。加上 `-export-plan`，就可以把执行计划的完整说明作为名为 `plan` 的字符串与 `create` 一起导入。预览服务器使用这个选项，让每个页面都能显示生成相应模块时使用的执行计划。

**试着改变读取时机。** 把 `lane.Later(press, "inspect", high)` 换成 `lane.Now(press, "inspect", high)`，再运行 `check`。类型仍然匹配，但点击时 GPU 的结果可能尚未就绪，所以[就绪检查会失败](MODEL.md#diagnosing-a-rejected-now)。

- 如果要立即处理点击，改回 `Later`，在处理函数中执行 `await press.results.inspect`。
- 如果处理函数一开始就要读取结果，使用 `lane.Now(press, "inspect", lane.Require(press, high))`。先执行 `await view.ready.press`，然后就能直接读取 `view.child("press").results.inspect`。

## 在 Go 模块中使用 lane

在自己的模块中创建 `dashboard/dashboard.go`，写入 `package dashboard`、`import "code.hybscloud.com/lane"` 和[仪表盘示例](#网页--用-later-共享结果)中的两个函数。在模块根目录执行以下命令。如果使用本地源码，请先添加 `replace` 指令。

```sh
go get code.hybscloud.com/lane
go run code.hybscloud.com/lane/cmd/lane build -o dashboard.mjs ./dashboard
```

假设渲染器把每个视图的左右两个峰值写入同一台 WebGPU 设备 `device` 上的 `STORAGE` 缓冲区。`left7` 和 `right7` 分别存放 19 和 20，`left8` 和 `right8` 分别存放 19 和 21。在浏览器模块中打开两个视图，先等新视图的提醒。

```js
import { create } from "./dashboard.mjs";

const open = await create(device);
const view7 = open({ left: left7, right: right7 });
const press = view7.child("press");
const view8 = open({ left: left8, right: right8 });
view7.close();

console.log(await view8.results.alert, await press.results.inspect);
view8.close();
```

控制台输出 `true false`。提醒显示视图 8 的最高柱超过了 20 个样本，而点击结果表明视图 7 没有超过这个阈值。即使调用了 `view7.close()`，这次点击仍然对应视图 7。后续视图可以复用 `open`。纯 CPU 模块只需用 `await create()` 初始化。

## 使用方如何影响计算位置

[仪表盘](https://127.0.0.1:8080/)上的三个按钮分别对应三个单独编译的 Go 程序。它们使用同一个 `Above` 函数。前两个程序通过 `Map2` 让编译器选择执行位置。

| 模式 | CPU 需要的值 | `Above` 的执行位置 | 每个视图从 GPU 传回 CPU 的数据量 |
|---|---|---|---|
| [Alert only](examples/dashboard/dashboard.go) | 提醒标志 | GPU | 4 字节 |
| [Show peaks](examples/dashboard/details/details.go) | 两个峰值和提醒标志 | CPU | 8 字节 |
| [Pin to GPU](examples/dashboard/pinned/pinned.go) | 两个峰值和提醒标志，使用 `OnGPU2` | GPU | 12 字节 |

**Show peaks** 增加了两次 `Later` 调用来获取输入值。两个峰值到达 CPU 后，CPU 就能直接算出提醒标志，无需额外传输。**Pin to GPU** 指定由 GPU 计算标志，因此还要向 CPU 传回第三个字。在仓库根目录运行以下命令，比较三份执行计划。

```sh
go run ./cmd/lane explain ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard/details
go run ./cmd/lane explain ./examples/dashboard/pinned
```

**执行位置**决定函数在哪里运行，[**就绪时机**](MODEL.md#when-an-answer-becomes-usable)决定结果何时可用。即使在 **Show peaks** 模式下，CPU 也要等两个峰值传回。此时用 `Now` 读取提醒标志会导致编译失败。

自动选择设备时，输入已在 CPU 上就绪的标量运算留在 CPU 上执行。对于有选择余地的运算，编译器[最小化标量传输与执行的总成本](MODEL.md#what-placement-minimizes)。执行成本默认为零，可用 `Cost` 设置，单位是传输一个字的成本。模型按每个事件各发生一次计算，不考虑实际频率和延迟。

## 事件、内核函数与数据

- 在 `Build` 中用同一个 goroutine 声明所有事件和值。事件可以读取自身及祖先事件的值。将句柄传给[其他 Go 包](MODEL.md#composing-go-packages)就能共享计算。调用两次 `Map` 会声明两项计算。
- 同一事件中的输入、子事件和结果不能重名。名称必须是有效的 UTF-8 字符串，不能全为空白，也不能包含 `/`、CR、LF 或 NUL。
- *内核函数*是编译器要翻译到浏览器端执行的 Go 函数。将具名、非泛型的纯函数直接传给算子。它接收一个或两个标量并返回一个标量。[内核函数规则](MODEL.md#kernel-rules)列出了支持的表达式、提前求值的条件和数值限制。

### 输入与数组

触发事件时按名称提供输入。像 `uint32` 这样的单个值称为标量。`lane` 中的数组由 32 位字组成，英文文档称之为 *field*。使用 `GPUInput` 时，传入一个未映射的 `GPUBuffer`，它必须属于调用 `create` 时指定的设备。

| Go 类型 | `CPUInput` | `GPUInput` |
|---|---|---|
| `uint32` | `number` · 0 到 2³² − 1 之间的整数，含两端 | `STORAGE` 缓冲区的第一个字，按小端序读取 |
| `bool` | `boolean` | 布局与 `uint32` 相同，非零即为真。 |
| `float32` | `number` · 舍入到 binary32 后必须是有限值 | 将 `STORAGE` 缓冲区的第一个字解释为 `f32` |
| `[]uint32` | `Uint32Array` | 字节数必须是 4 的倍数。选取或直接回读需要 `COPY_SRC`，计算需要 `STORAGE`，两种用途兼有时要同时设置。 |

`Len` 只读取字数，无需访问元素，长度可以为零。使用 `At` 时，提供[已在 CPU 上就绪且未越界的下标](MODEL.md#when-the-index-is-pending)。在同一事件实例中，[复用数组和下标的句柄](MODEL.md#sharing-a-selected-word)，每个 GPU 源数组只需复制一次，共 4 字节。

用 `Each` 逐个变换元素，或用 `EachIndex` 同时处理下标和元素。[`EachWith`](MODEL.md#one-scalar-for-a-field) 为每个元素提供同一个已就绪的标量，例如当前帧的时间步长。`Zip` 逐项合并两个等长数组。返回或写入整个数组以及执行归约时，数组不能为空。

[`Reduce`](MODEL.md#ordered-reductions) 在 CPU 和 GPU 上按相同的顺序两两合并相邻元素。例如，对 `[10, 3, 5, 1, 2]` 做减法归约，结果为 `((10 - 3) - (5 - 1)) - 2 = 1`。如果 CPU 能立即执行归约，且相邻帧之间只有少量元素发生变化，可以用 [`Memo`](INTEGRATION.md#updating-a-reduction-across-frames) 在内存中保留上一次的归约树，减少重复计算。

[间接绘制](examples/visibility/visibility.go)同时需要可见对象的 ID 和数量。设 ID 为 `[7, 4, 9]`，掩码为 `[1, 0, 2]`。掩码中每个非零值都会选中对应的 ID。

| 操作 | 结果 | 含义 |
|---|---|---|
| [`Compact`](INTEGRATION.md#fields-and-numerical-kernels) | `[7, 9, 0]` | 按原顺序保留选中的 ID，末尾补零。 |
| `Rank` | `[1, 1, 2]` | 统计截至当前位置选中的元素个数。最后一个字就是顶点数。 |

如果 CPU 只需要压紧后的 ID，编译器可以在同一个循环中计算 ID 和掩码并写出选中的 ID。

### 缓冲区的生命周期

- 借用的数组在最后一次 CPU 读取或 GPU 提交之前必须保持不变，包括后代事件的使用。每个返回的 `Uint32Array` 都是[独立快照](MODEL.md#field-snapshots)。
- 为每个 `Store` 提供一个容量足够、未映射的独立 `STORAGE` 缓冲区。它不能与输入或其他仍在使用的目标缓冲区重合。用 `await occurrence.results[name]` 取回缓冲区。即使写入已经提交，回执仍可能被拒绝。
- 如果取消了延迟写入的回执，请先用 `await occurrence.done` [等待本次事件完成清理](MODEL.md#store-receipts-and-buffer-reuse)，再复用缓冲区。此时子事件和 GPU 工作可能还在进行。
- 设备丢失后，用新设备重新调用 `create`。

## 进阶示例

模拟示例把物体的位置从当前帧传到下一帧。运行 `go run ./cmd/lane explain ./examples/simulation moved`，找到 `carry view/moved into view/positions on the next revision` 这一行。它表示当前帧提交后，`moved` 的结果会成为下一帧的 `positions` 输入。

| 浏览器测试 | 源码要点 |
|---|---|
| [并行计算](https://127.0.0.1:8080/parallel/verify.html) | 比较 CPU 和 GPU 执行[同一个函数](examples/parallel/transform/transform.go)得到的结果，再看 [CPU 的计算结果如何传给下一轮 GPU 计算](examples/parallel/parallel.go)。 |
| [混合数组](https://127.0.0.1:8080/fields/verify.html) | [两次写入和一次归约](examples/fields/fields.go)共用一次上传。 |
| [模拟](https://127.0.0.1:8080/simulation/verify.html) | `Carry` 将 [CPU 上的时钟计数和 GPU 上的位置数据](INTEGRATION.md#a-frame-is-a-version)一起提交。任一更新失败，版本号都保持不变。 |
| [间接绘制](https://127.0.0.1:8080/visibility/verify.html) | [绘制过程](INTEGRATION.md#keep-the-draw-on-the-gpu)将压紧后的 ID 和顶点数保留在 GPU 上。 |
| [立体选取](https://127.0.0.1:8080/inspection/verify.html) | 同一版本的[左右眼图像和体素](INTEGRATION.md#confirm-a-stereo-selection)必须指向同一个对象 ID。 |

## 测试与基准

- `go test ./...` 检查编译器和 Go 参考实现。如果安装了 Node.js 22 或更高版本，还会在模拟设备上重放不同的完成顺序。
- `go run ./examples/serve.go -verify google-chrome` 使用 Chromium 和软件 WebGPU 适配器 SwiftShader 运行[浏览器测试](MODEL.md#browser-checks)。要测试硬件，请使用交互式预览。
- [基准测试指南](BENCHMARKS.md)介绍了如何分别测量编译、Go 重放和浏览器交付结果的开销。

## 许可证

[MIT](LICENSE) · ©2026 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
