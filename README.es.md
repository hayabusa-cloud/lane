# lane

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/lane.svg)](https://pkg.go.dev/code.hybscloud.com/lane)
[![CI](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml)
[![Benchmarks](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/lane/branch/main/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/lane)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

[English](README.md) | [简体中文](README.zh-CN.md) | **Español** | [日本語](README.ja.md) | [Français](README.fr.md)

Escribe en Go los cálculos para la CPU y la GPU y ejecútalos en el navegador.

## Descripción general

`lane` es un modelo de programación en Go y un compilador para repartir cálculos entre la CPU y la GPU en el navegador. Escribes los cálculos como funciones de Go y declaras qué partes de la aplicación necesitan cada resultado y en qué momento.

Imagina un [panel](#página-web--compartir-un-resultado-con-later) con dos gráficos, View 7 y View 8. Cada uno muestra una alerta si su barra más alta supera las 20 muestras. Al hacer clic en View 7, debes obtener la misma respuesta que usa su alerta, aunque la GPU termine antes el cálculo de View 8.

Abrir una vista y hacer clic en ella son dos **eventos**. Declaras cada evento una sola vez en Go. Cada vez que abres una vista, el cálculo genera una nueva **versión** del resultado. Al declarar el clic como evento hijo de la vista, lo vinculas a la versión que corresponde a la vista seleccionada.

Con `Later`, el manejador del clic puede empezar de inmediato y esperar esa versión. Otras decisiones, como mover el cursor en un juego, requieren una respuesta al iniciar el evento. Para esos casos usas `Now`. El compilador tiene en cuenta estos requisitos al [repartir los cálculos entre la CPU y la GPU](#cómo-influyen-los-consumidores-en-el-lugar-de-ejecución). En el modo predeterminado del panel, la alerta y todos los clics en una vista comparten una sola *lectura de la GPU*, que copia cuatro bytes de la GPU a la CPU.

Al compilar, `lane` ejecuta una vez la función `Build` de Go y genera un módulo de JavaScript con los shaders en WGSL que necesite WebGPU. La aplicación importa el módulo, proporciona las entradas y muestra los resultados. El navegador no necesita el entorno de ejecución de Go.

[Ejecutar los ejemplos](#ejecutar-los-ejemplos) · [Examinar el plan](#examinar-el-plan) · [Usar lane en un módulo de Go](#usar-lane-en-un-módulo-de-go) · [Modelo de computación](MODEL.md) · [Integración con el navegador](INTEGRATION.md)

## Ejecutar los ejemplos

Desde la raíz del repositorio, inicia el servidor de vista previa con una versión de 64 bits de Go 1.27 o posterior.

```sh
go run ./examples/serve.go
```

Al arrancar, el servidor compila los ejemplos y usa [zh2](https://code.hybscloud.com/zh2) para servirlos desde la memoria por HTTP/2. Reinícialo después de editar un ejemplo.

El certificado HTTPS predeterminado es temporal, por lo que el navegador puede mostrar una advertencia. Para usar un certificado de confianza para `127.0.0.1`, añade `-cert cert.pem -key key.pem` al comando.

Abre las siguientes páginas en un navegador compatible con WebGPU. Cada ejemplo muestra en qué momento necesita la aplicación el resultado de un cálculo.

| Ejemplo | Cuándo se usa el resultado | Código en el navegador | Lectura de la GPU |
|---|---|---|---|
| [Latency monitor](https://127.0.0.1:8080/) | [`Later`](#página-web--compartir-un-resultado-con-later) · Espera dentro del manejador del clic | `await press.results.inspect` | 4, 8 o 12 bytes por vista |
| [Drift](https://127.0.0.1:8080/particles/) | [`Now` y `Later`](#juego-en-2d--mover-el-cursor-y-calcular-la-puntuación) · Mueve el cursor de inmediato y cuenta las capturas después | `step.results.cursor` | 4 bytes por paso |
| [Beacon Towers](https://127.0.0.1:8080/picking/) | [`After`](#juego-en-3d--confirmar-una-selección-con-after) · Espera el identificador antes de confirmar | `await probe.ready.confirm` | 4 bytes por selección |

Abre **Execution plan** en cualquier página para ver cómo repartió el trabajo el compilador. Puedes comparar los planes incluso sin WebGPU. Para probar los scripts de cada ejemplo, usa la consola del navegador en la página correspondiente con WebGPU activado.

### Página web · Compartir un resultado con Later

Selecciona **View 7** y luego **New view**. Ahora ves las vistas 8 y 9, pero la selección sigue indicando `Picked view 7 · 20 or below`.

Empieza con **Alert only**. El [renderizador](examples/dashboard/histogram.mjs) cuenta en la GPU las solicitudes de cada intervalo de latencia y busca la barra más alta de cada mitad del gráfico. El [panel](examples/dashboard/dashboard.go) comprueba si el mayor de los dos valores supera 20. Aquí hemos integrado el código de la función auxiliar en `Build`.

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

En Go, `high` es una referencia de tipo `Value[bool]` que identifica el cálculo. Las dos llamadas a `Later` usan esa referencia. En JavaScript, `open({ left, right })` crea una [instancia de la vista](MODEL.md#a-value-has-an-owner) e inicia la lectura de la GPU. La llamada a `view.child("press")` vincula el clic a esa instancia.

El manejador del clic puede empezar de inmediato y esperar el resultado con `await press.results.inspect`. Cada resultado de `Later` tiene su propia promesa cancelable, pero todos los clics de una misma vista comparten la transferencia. Una vista con diez clics transfiere cuatro bytes. Dos vistas sin clics transfieren ocho.

Cambia a **Show peaks** y luego a **Pin to GPU**. Las alertas siguen siendo las mismas. Observa dónde se realiza la comparación y [cuántos bytes se transfieren](#cómo-influyen-los-consumidores-en-el-lugar-de-ejecución).

<details>
<summary>Consola del navegador · Cancelar la alerta y conservar el resultado del clic</summary>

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

La consola muestra `20 AbortError false` y `21 AbortError true`. Cancelar la alerta rechaza su promesa. Cerrar la vista impide nuevos clics y permite que termine el que ya se inició. La [prueba del panel](https://127.0.0.1:8080/verify.html) compara el resultado con el de un pase de WebGPU escrito a mano.

</details>

### Juego en 2D · Mover el cursor y calcular la puntuación

En [Drift](examples/particles/index.html), mueve el aro con el puntero o las flechas y pulsa **Step**. Las coordenadas del cursor aparecen de inmediato. La puntuación se actualiza cuando la GPU indica cuántas partículas doradas han entrado en el aro. Pulsa **Play** para intentar recoger 160 en 480 pasos.

El [programa en Go](examples/particles/particles.go) declara ambos resultados en `Build`. Al inicio de cada paso, la CPU tiene dos coordenadas y la GPU tiene 8192 partículas.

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

Con `Now`, el [juego](examples/particles/game.mjs) lee de inmediato las coordenadas del cursor, codificadas en una palabra de cuatro bytes. `EachWith` usa esa misma palabra para cada partícula. `Store` escribe el campo actualizado en un búfer de 32 KiB que el [renderizador](examples/particles/field.mjs) utiliza directamente para dibujar.

`Reduce` suma las nuevas capturas. Solo ese recuento de cuatro bytes vuelve a la CPU. Una vez enviada la orden de dibujo y recibido el recuento, el juego intercambia los dos búferes para el paso siguiente.

<details>
<summary>Consola del navegador · Atrapar una de dos partículas</summary>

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

La consola muestra `1124 1`. El cursor codifica `(100, 1)` como `100 + 1024`. Una partícula llega al centro. La otra queda a 33 unidades, justo fuera del aro de radio 32. La [prueba en el navegador](https://127.0.0.1:8080/particles/verify.html) verifica cada partícula mediante un cálculo independiente.

</details>

### Juego en 3D · Confirmar una selección con After

En Beacon Towers, la vista previa puede esperar a que la GPU identifique un bloque. Al iniciar la confirmación, el juego ya necesita el identificador.

Selecciona el techo dorado en el centro de la vista 7. Gira la cámara, elige **New view** y luego **Confirm selection**. El juego muestra `Confirmed block 713 from view 7`. Para ganar, confirma la torre dorada en tres vistas distintas.

Para identificar el bloque visible, el [renderizador](examples/picking/scene.mjs) aplica la misma prueba de profundidad al color y al identificador del objeto. El [juego](examples/picking/index.html) limita las coordenadas a la imagen de 512 × 384 píxeles. La [consulta](examples/picking/picking.go) lee el identificador de ese píxel en la textura `r32uint`.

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

La vista previa y la confirmación comparten una lectura de cuatro bytes. `After` crea el evento hijo `confirm` y exige que el identificador esté disponible antes de iniciar el evento. La referencia `ready` que devuelve `After` se puede pasar a `Now`. Pasar la referencia original `id` a `Now` provoca un error de compilación.

Ejecuta `await probe.ready.confirm` antes de llamar a `probe.child("confirm")`. Una llamada prematura lanza una excepción y no deja ningún evento en cola.

<details>
<summary>Consola del navegador · Cerrar la escena antes de confirmar</summary>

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

La consola muestra `713 713`. Cerrar la escena impide nuevas consultas. La consulta ya iniciada conserva el identificador seleccionado. La [prueba de selección](https://127.0.0.1:8080/picking/verify.html) también comprueba la puntuación y el reinicio.

</details>

Si el evento hijo ya existe, pasa el resultado de `lane.Require(confirm, id)` a `Now`. Varias funciones pueden [añadir requisitos de forma independiente](MODEL.md#combining-requirements). En el [ejemplo de dos puntos](cmd/lane/testdata/requirements/requirements.go), una sola promesa indica cuándo están listos ambos extremos y el arreglo de etiquetas. La [prueba en el navegador](https://127.0.0.1:8080/requirements/verify.html) confirma dos selecciones en orden inverso.

## Examinar el plan

Para ver cómo se comparte el resultado en el panel, abre otra terminal en la raíz del repositorio. Al igual que el servidor de vista previa, los tres comandos [ejecutan el código de inicialización del paquete y la función `Build`](MODEL.md#translation-and-checks).

```sh
go run ./cmd/lane check ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard inspect
go run ./cmd/lane build ./examples/dashboard
```

`check` indica dos eventos, dos resultados y cuatro bytes transferidos. La salida de `explain` permite seguir el resultado `inspect` del clic hasta la vista que lo calculó.

```text
view/press/inspect: Later Above(left, right), bound to view (1 parent hop)
  v0 = GPU input view/left (STORAGE, binding 0), keep through GPU submission at view
  v1 = GPU input view/right (STORAGE, binding 1), keep through GPU submission at view
  v2 = GPU (automatic) Above(v0, v1) at dashboard.go:17:10
  copy 4 bytes for v2 once per view, decode word 0 (4 bytes in one map)
  share the same word with view/alert
```

La expresión `1 parent hop` indica que la vista es el evento padre del clic. La GPU evalúa `Above` una vez por vista y ambos manejadores leen los mismos cuatro bytes, identificados como `word 0`. Omite `inspect` para ver el [plan completo](MODEL.md#reading-a-plan). Si varios resultados tienen el mismo nombre, usa la ruta completa `view/press/inspect`.

`build` guarda el módulo en `lane.mjs` en el directorio actual. Añade `-export-plan` para incluir la explicación completa como una cadena llamada `plan` que puedes importar junto con `create`. El servidor de ejemplos usa esta opción para que cada página muestre el plan con el que se generó su módulo.

**Cambia el momento de la lectura.** Sustituye `lane.Later(press, "inspect", high)` por `lane.Now(press, "inspect", high)` y vuelve a ejecutar `check`. Los tipos siguen siendo compatibles, pero [falla la comprobación de disponibilidad](MODEL.md#diagnosing-a-rejected-now). El clic puede llegar antes que el resultado de la GPU.

- Para procesar el clic de inmediato, vuelve a usar `Later` y ejecuta `await press.results.inspect` dentro del manejador.
- Para leer el valor al entrar en el manejador, usa `lane.Now(press, "inspect", lane.Require(press, high))`. Ejecuta `await view.ready.press` antes de iniciar el evento y luego lee `view.child("press").results.inspect` directamente.

## Usar lane en un módulo de Go

En tu módulo, crea `dashboard/dashboard.go` con `package dashboard`, `import "code.hybscloud.com/lane"` y las dos funciones del [panel](#página-web--compartir-un-resultado-con-later). Ejecuta estos comandos desde la raíz del módulo. Si usas una copia local del repositorio, añade primero una directiva `replace`.

```sh
go get code.hybscloud.com/lane
go run code.hybscloud.com/lane/cmd/lane build -o dashboard.mjs ./dashboard
```

Supón que el renderizador escribe los dos máximos de cada vista en búferes `STORAGE` del mismo dispositivo WebGPU `device`. Los búferes `left7` y `right7` contienen 19 y 20, y `left8` y `right8` contienen 19 y 21. En un módulo del navegador, abre ambas vistas y espera primero la alerta de la más reciente.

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

La consola muestra `true false`. La alerta indica que la barra más alta de la vista 8 superó las 20 muestras. Incluso después de llamar a `view7.close()`, el clic sigue mostrando el resultado de la vista 7, donde ninguna barra superó ese umbral. Puedes reutilizar `open` para las vistas siguientes. Para inicializar un módulo que solo usa la CPU basta con `await create()`.

## Cómo influyen los consumidores en el lugar de ejecución

Los tres botones del [panel](https://127.0.0.1:8080/) seleccionan tres programas en Go compilados por separado. Todos usan la misma función `Above`. En los dos primeros, `Map2` deja que el compilador elija dónde ejecutarla.

| Modo | Qué necesita la CPU | Dónde se ejecuta `Above` | GPU → CPU por vista |
|---|---|---|---|
| [Alert only](examples/dashboard/dashboard.go) | Indicador de alerta | GPU | 4 bytes |
| [Show peaks](examples/dashboard/details/details.go) | Ambos máximos y el indicador | CPU | 8 bytes |
| [Pin to GPU](examples/dashboard/pinned/pinned.go) | Ambos máximos y el indicador, con `OnGPU2` | GPU | 12 bytes |

**Show peaks** añade dos llamadas a `Later` para solicitar las entradas. Una vez que recibe ambos valores, la CPU puede calcular el indicador sin otra transferencia. Con **Pin to GPU**, la GPU calcula el indicador y la CPU debe recibir una tercera palabra. Compara los planes desde la raíz del repositorio.

```sh
go run ./cmd/lane explain ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard/details
go run ./cmd/lane explain ./examples/dashboard/pinned
```

La **ubicación** determina dónde se ejecuta una función. La [**disponibilidad**](MODEL.md#when-an-answer-becomes-usable) indica cuándo puede usarse su resultado. Incluso en **Show peaks**, la CPU debe esperar a recibir ambos valores. Pedir el indicador con `Now` daría un error de compilación.

Con la selección automática, las operaciones escalares cuyas entradas ya están disponibles en la CPU se ejecutan allí. Cuando puede elegir, el compilador [minimiza el costo conjunto](MODEL.md#what-placement-minimizes) de las transferencias escalares y la ejecución. El costo de ejecución es cero por defecto. Usa `Cost` para fijarlo en unidades equivalentes a transferir una palabra. El modelo cuenta una ejecución por evento y excluye la frecuencia y la latencia.

## Eventos, kernels y datos

- Declara todos los eventos y valores en una sola goroutine durante `Build`. Un evento puede leer sus propios valores y los de sus antecesores. Pasa una referencia a [otros paquetes de Go](MODEL.md#composing-go-packages) para compartir un cálculo. Llamar dos veces a `Map` declara dos cálculos.
- Usa nombres distintos para las entradas, los eventos hijos y los resultados de un mismo evento. Los nombres deben usar UTF-8 válido y no pueden estar vacíos, contener solo espacios en blanco ni incluir `/`, CR, LF o NUL.
- Un *kernel* es una función de Go que se traduce para ejecutarse en el navegador. Pasa al operador una función pura, con nombre y sin parámetros de tipo. Debe aceptar uno o dos escalares y devolver uno. Las [reglas de los kernels](MODEL.md#kernel-rules) detallan las expresiones admitidas, la evaluación anticipada y los límites numéricos.

### Entradas y campos

Proporciona las entradas por nombre al iniciar un evento. Un valor individual, como un `uint32`, es un *escalar*. Un arreglo de palabras de 32 bits es un *campo*. Para `GPUInput`, usa un `GPUBuffer` sin mapear del mismo dispositivo que pasaste a `create`.

| Tipo en Go | `CPUInput` | `GPUInput` |
|---|---|---|
| `uint32` | `number` · Entero entre 0 y 2³² − 1, ambos incluidos | Primera palabra en orden little-endian de un búfer `STORAGE` |
| `bool` | `boolean` | Misma representación que `uint32`. Cualquier valor distinto de cero equivale a verdadero. |
| `float32` | `number` · Finito tras el redondeo a binary32 | Primera palabra de un búfer `STORAGE` interpretada como `f32` |
| `[]uint32` | `Uint32Array` | Tamaño en bytes divisible entre cuatro. Usa `COPY_SRC` para selección o lectura directa, `STORAGE` para cálculo o ambas opciones si procede. |

`Len` obtiene el número de palabras, que puede ser cero, sin leer los elementos. Para `At`, usa un [índice dentro de los límites y disponible en la CPU](MODEL.md#when-the-index-is-pending). En una misma instancia, [reutilizar las referencias al campo y al índice](MODEL.md#sharing-a-selected-word) permite compartir una copia de cuatro bytes por campo de origen en la GPU.

Usa `Each` para transformar cada palabra o `EachIndex` para incluir su posición. [`EachWith`](MODEL.md#one-scalar-for-a-field) pasa a cada palabra el mismo escalar disponible al inicio, como el intervalo de tiempo de un fotograma. `Zip` combina campos de igual longitud. Para devolver o guardar un campo completo o para reducirlo, el campo debe tener al menos un elemento.

[`Reduce`](MODEL.md#ordered-reductions) combina los pares adyacentes en el mismo orden en la CPU y en la GPU. Por ejemplo, al aplicar la resta a `[10, 3, 5, 1, 2]`, se obtiene `((10 - 3) - (5 - 1)) - 2 = 1`. Si solo cambian unas pocas palabras entre fotogramas y la CPU puede calcular la reducción de inmediato, [`Memo`](INTEGRATION.md#updating-a-reduction-across-frames) puede ahorrar trabajo al conservar en memoria el árbol anterior.

El [dibujo indirecto](examples/visibility/visibility.go) necesita los identificadores visibles y su cantidad. Dados los identificadores `[7, 4, 9]` y la máscara `[1, 0, 2]`, cada valor distinto de cero en la máscara selecciona el identificador correspondiente.

| Operación | Resultado | Interpretación |
|---|---|---|
| [`Compact`](INTEGRATION.md#fields-and-numerical-kernels) | `[7, 9, 0]` | Conserva los identificadores seleccionados en orden y rellena el resto con ceros. |
| `Rank` | `[1, 1, 2]` | Cuenta los elementos seleccionados hasta cada posición inclusive. La última palabra indica el número de vértices. |

Si la CPU solo necesita los identificadores compactados, el compilador puede calcular cada identificador y el valor correspondiente de la máscara en el mismo bucle que los compacta.

### Vida útil de los búferes

- Conserva los campos prestados sin cambios hasta la última lectura de la CPU o el último envío a la GPU, incluidos los usos de los eventos descendientes. Cada `Uint32Array` devuelto es una [copia independiente](MODEL.md#field-snapshots).
- Asigna a cada `Store` un búfer `STORAGE` propio, sin mapear y con espacio suficiente para el resultado. Debe ser distinto de las entradas y los demás destinos activos. Usa `await occurrence.results[name]` para recuperar el búfer. La promesa puede rechazarse incluso después de enviar la escritura.
- Si cancelas la confirmación de una escritura diferida, [espera a que se liberen los recursos locales](MODEL.md#store-receipts-and-buffer-reuse) con `await occurrence.done` antes de reutilizar el búfer. Los eventos hijos y la GPU aún pueden estar trabajando.
- Si se pierde el dispositivo, vuelve a llamar a `create` con otro dispositivo.

## Ejemplos avanzados

La simulación pasa las posiciones de un fotograma al siguiente. Ejecuta `go run ./cmd/lane explain ./examples/simulation moved` y busca la línea `carry view/moved into view/positions on the next revision`. Al confirmar el fotograma, el resultado `moved` se convierte en la entrada `positions` del siguiente.

| Prueba en el navegador | Qué observar en el código |
|---|---|
| [Cálculo paralelo](https://127.0.0.1:8080/parallel/verify.html) | Compara los resultados de la [misma función](examples/parallel/transform/transform.go) en la CPU y la GPU. Sigue después el recorrido de [un resultado de la CPU hasta el siguiente pase de la GPU](examples/parallel/parallel.go). |
| [Campos mixtos](https://127.0.0.1:8080/fields/verify.html) | [Dos escrituras y una reducción](examples/fields/fields.go) comparten una transferencia a la GPU. |
| [Simulación](https://127.0.0.1:8080/simulation/verify.html) | `Carry` confirma a la vez [el contador de la CPU y las posiciones de la GPU](INTEGRATION.md#a-frame-is-a-version). Si falla alguna actualización, la revisión no cambia. |
| [Dibujo indirecto](https://127.0.0.1:8080/visibility/verify.html) | El [dibujo](INTEGRATION.md#keep-the-draw-on-the-gpu) mantiene en la GPU los identificadores compactados y el número de vértices. |
| [Selección estereoscópica](https://127.0.0.1:8080/inspection/verify.html) | [Las imágenes de ambos ojos y un vóxel](INTEGRATION.md#confirm-a-stereo-selection) deben identificar el mismo objeto en una misma revisión. |

## Pruebas y rendimiento

- `go test ./...` comprueba el compilador y la implementación de referencia en Go. Con Node.js 22 o posterior también reproduce distintos órdenes de finalización en un dispositivo simulado.
- `go run ./examples/serve.go -verify google-chrome` ejecuta las [pruebas del navegador](MODEL.md#browser-checks) con Chromium y SwiftShader, un adaptador WebGPU por software. Usa la vista previa interactiva para probar el hardware.
- La [guía de rendimiento](BENCHMARKS.md) explica cómo medir por separado la compilación, la reproducción en Go y la entrega de resultados en el navegador.

## Licencia

[MIT](LICENSE) · ©2026 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
