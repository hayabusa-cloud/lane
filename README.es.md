# lane

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/lane.svg)](https://pkg.go.dev/code.hybscloud.com/lane)
[![CI](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml)
[![Benchmarks](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/lane/branch/main/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/lane)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

[English](README.md) | [简体中文](README.zh-CN.md) | **Español** | [日本語](README.ja.md) | [Français](README.fr.md)

Escribe en Go los cálculos para la CPU y la GPU y ejecútalos en el navegador.

## Descripción general

`lane` es un modelo de programación en Go y un compilador para distribuir cálculos entre la CPU y la GPU en el navegador. Escribes funciones en Go y declaras qué partes de la aplicación necesitan cada resultado y en qué momento.

Cada vista del [panel](#página-web--compartir-un-resultado-con-later) muestra un gráfico de latencia. Aparece una alerta si alguna barra representa más de 20 solicitudes. Si haces clic en la vista 7 justo antes de que se actualice el panel, el resultado debe coincidir con la alerta de la vista 7, aunque la aplicación lea primero la alerta de la vista 8.

Abrir una vista y hacer clic en ella son dos **eventos**. Declaras cada uno una sola vez en Go. Cada vez que abres una vista, esta recibe su propia **versión** del resultado. Al declarar el clic como evento hijo de la vista, lo vinculas a esa versión.

Usa `Later` si el manejador del clic puede empezar de inmediato y esperar el resultado. Usa `Now` si el resultado debe estar disponible desde el inicio del evento.

El compilador considera todos los usos de un valor para [decidir dónde calcularlo](#cómo-influyen-los-consumidores-en-el-lugar-de-ejecución) y qué transferencias se pueden compartir. En el modo predeterminado del panel, la alerta y todos los clics de una vista comparten una sola *lectura de la GPU*, que transfiere cuatro bytes a la CPU.

Durante la compilación, `lane` ejecuta una vez tu función `Build` de Go para reunir las declaraciones. Genera un módulo de JavaScript con los shaders en WGSL que necesite WebGPU. La aplicación importa el módulo y proporciona las entradas de cada evento. El navegador no necesita el entorno de ejecución de Go.

[Usar lane en un módulo de Go](#usar-lane-en-un-módulo-de-go) · [Ejecutar los ejemplos](#ejecutar-los-ejemplos) · [Examinar el plan](#examinar-el-plan) · [Eventos, kernels y datos](#eventos-kernels-y-datos) · [Pruebas y rendimiento](#pruebas-y-rendimiento)

## Usar lane en un módulo de Go

El [panel](#página-web--compartir-un-resultado-con-later) parte de dos valores calculados en la GPU. El [renderizador](examples/dashboard/histogram.mjs) identifica la barra más alta de cada mitad del gráfico de latencia. `Above` comprueba si alguna de las dos representa más de 20 solicitudes.

### Declarar la alerta en Go

En un módulo que use Go 1.27 o posterior, crea `dashboard/dashboard.go`. Escribe `package dashboard` e `import "code.hybscloud.com/lane"` al principio y añade las dos funciones siguientes. En este ejemplo, el cuerpo de la [función auxiliar `Alert` del panel](examples/dashboard/dashboard.go) aparece directamente en `Build`.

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

En Go, `high` es una referencia de tipo `lane.Value[bool]` al indicador de alerta. Ambas llamadas a `Later` reciben la misma referencia, de modo que la alerta y el clic comparten el resultado de una sola comparación.

Ejecuta estos comandos desde la raíz del módulo para añadir `lane` y generar `dashboard.mjs`. Si usas una copia local de `lane`, añade primero una directiva `replace`.

```sh
go get code.hybscloud.com/lane
go run code.hybscloud.com/lane/cmd/lane build -o dashboard.mjs ./dashboard
```

### Leer los resultados en JavaScript

Ejecuta este código en un módulo del navegador situado en el mismo directorio que `dashboard.mjs`. Sirve ambos archivos por HTTPS o desde localhost. También puedes [iniciar los ejemplos](#ejecutar-los-ejemplos) y pegar el código en la consola del navegador con el panel abierto.

La función `word` guarda cada máximo en un búfer `STORAGE` de WebGPU. El ejemplo abre las vistas 7 y 8. Primero lee la alerta de la vista más reciente y luego el resultado del clic en la vista 7.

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

La consola muestra `true false`. La barra más alta de la vista 8 representa 21 solicitudes. Incluso después de llamar a `view7.close()`, el clic sigue dando el resultado de la vista 7, donde la barra más alta representa 20 solicitudes.

En una aplicación, reutiliza `open` para las vistas siguientes y llama a `device.destroy()` solo cuando termines de usar el dispositivo. Si el módulo solo usa la CPU, llama a `await create()` sin pasarle un dispositivo. Para poder [cancelar la inicialización](MODEL.md#opening-and-closing-events), pasa un `AbortSignal` como segundo argumento de `create(device, signal)`.

## Ejecutar los ejemplos

Desde la raíz del repositorio, inicia el servidor de vista previa con una versión de 64 bits de Go 1.27 o posterior.

```sh
go run ./examples/serve.go
```

Al arrancar, el servidor compila los ejemplos y usa [zh2](https://code.hybscloud.com/zh2) para servirlos desde la memoria por HTTP/2. Reinícialo después de editar un ejemplo.

El certificado HTTPS predeterminado es temporal, por lo que el navegador puede mostrar una advertencia. Para usar un certificado de confianza para `127.0.0.1`, añade `-cert cert.pem -key key.pem` al comando.

Abre estos tres ejemplos interactivos en un navegador compatible con WebGPU. El mismo servidor también ofrece [ejemplos avanzados](#ejemplos-avanzados).

| Ejemplo | Cuándo se usa el resultado | Código en el navegador | Lectura de la GPU |
|---|---|---|---|
| [Latency monitor](https://127.0.0.1:8080/) | [`Later`](#página-web--compartir-un-resultado-con-later) · Espera dentro del manejador del clic | `await press.results.inspect` | 4, 8 o 12 bytes por vista |
| [Drift](https://127.0.0.1:8080/particles/) | [`Now` y `Later`](#juego-en-2d--mover-el-cursor-y-calcular-la-puntuación) · Mover el cursor de inmediato y actualizar la puntuación después | `step.results.cursor` y `await step.results.caught` | 4 bytes por paso |
| [Beacon Towers](https://127.0.0.1:8080/picking/) | [`After`](#juego-en-3d--confirmar-una-selección-con-after) · Espera el identificador antes de confirmar | `await probe.ready.confirm` | 4 bytes por selección |

Despliega **Execution plan** en cada página para ver qué operaciones se ejecutan en cada dispositivo. Puedes comparar los planes sin WebGPU. Para probar los scripts, activa WebGPU y usa la consola del navegador en la página correspondiente.

### Página web · Compartir un resultado con Later

En el modo **Alert only**, haz clic en **View 7** y luego en **New view**. El panel muestra ahora las vistas 8 y 9, pero la selección sigue indicando `Picked view 7 · 20 or below`.

Según la [declaración en Go](#declarar-la-alerta-en-go), la alerta y todos los clics leen el mismo indicador. En JavaScript, `open({ left, right })` crea una [instancia de la vista](MODEL.md#a-value-has-an-owner) e inicia la lectura de la GPU. El manejador del clic llama a `view.child("press")` en esa instancia y obtiene el resultado con `await press.results.inspect`.

Cada petición con `Later` tiene su propia promesa cancelable. Diez clics en una misma vista comparten los mismos cuatro bytes. Abrir dos vistas transfiere ocho bytes aunque nadie haga clic.

Cambia a **Show peaks** y luego a **Pin to GPU**. Las alertas siguen siendo las mismas. Compara dónde se realiza el cálculo y [cuántos bytes vuelven a la CPU](#cómo-influyen-los-consumidores-en-el-lugar-de-ejecución).

<details>
<summary>Consola del navegador · Cancelar la alerta y conservar el resultado del clic</summary>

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

La consola muestra `7 AbortError false` y `8 AbortError true`. Cancelar la alerta rechaza su promesa. Cerrar la vista impide nuevos clics y permite que termine el que ya se inició. La [prueba del panel](https://127.0.0.1:8080/verify.html) compara el resultado con el de un pase de WebGPU escrito a mano.

</details>

### Juego en 2D · Mover el cursor y calcular la puntuación

En [Drift](examples/particles/index.html), mueve el aro con el puntero o las flechas y pulsa **Step**. Las coordenadas del cursor aparecen de inmediato. La puntuación se actualiza cuando la GPU indica cuántas partículas doradas han entrado en el aro. Pulsa **Play** para intentar recoger 160 en 480 pasos.

Al inicio de cada paso, la CPU dispone de las dos coordenadas del cursor y la GPU de 8192 partículas. El [programa en Go](examples/particles/particles.go) declara en `Build` que la posición del cursor debe estar disponible de inmediato y que el recuento de capturas puede llegar después.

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

Con `Now`, el [juego](examples/particles/game.mjs) lee de inmediato la posición del cursor. La CPU codifica ambas coordenadas en una palabra de cuatro bytes y la envía a la GPU una vez por paso. `EachWith` usa esa palabra para cada partícula. `Store` escribe las partículas actualizadas en un búfer de 32 KiB que el [renderizador](examples/particles/field.mjs) usa directamente para dibujar.

`Reduce` suma las nuevas capturas. La GPU solo devuelve a la CPU ese recuento de cuatro bytes. Tras enviar la orden de dibujo y recibir el recuento, el juego intercambia los búferes para el siguiente paso.

<details>
<summary>Consola del navegador · Atrapar una de dos partículas</summary>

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

La consola muestra `1124 1`. El cursor codifica `(100, 1)` como `100 + 1024`. Una partícula llega al centro. La otra queda a 33 unidades, justo fuera del aro de radio 32. La [prueba en el navegador](https://127.0.0.1:8080/particles/verify.html) verifica cada partícula mediante un cálculo independiente.

</details>

### Juego en 3D · Confirmar una selección con After

En Beacon Towers, la vista previa puede comenzar mientras la GPU identifica el bloque. La confirmación solo puede empezar cuando el identificador está disponible.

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

La vista previa y la confirmación comparten una lectura de cuatro bytes. `After` declara el evento hijo `confirm` y condiciona su inicio a que el identificador esté disponible. La referencia `ready` que devuelve `After` ofrece esa garantía, por lo que puedes pasarla a `Now`. Si pasas la referencia original `id`, la compilación falla.

Ejecuta `await probe.ready.confirm` antes de llamar a `probe.child("confirm")`. Una llamada prematura lanza una excepción y no deja ningún evento en cola.

<details>
<summary>Consola del navegador · Cerrar la escena antes de confirmar</summary>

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

La consola muestra `713 713`. Cerrar la escena impide nuevas consultas. La consulta ya iniciada conserva el identificador seleccionado. La [prueba de selección](https://127.0.0.1:8080/picking/verify.html) también comprueba la puntuación y el reinicio.

</details>

Si el evento hijo ya existe, pasa el resultado de `lane.Require(confirm, id)` a `Now`. Varias funciones pueden [añadir requisitos de forma independiente](MODEL.md#combining-requirements). En el [ejemplo de dos puntos](cmd/lane/testdata/requirements/requirements.go), una sola promesa indica cuándo están listos ambos extremos y el arreglo de etiquetas. La [prueba en el navegador](https://127.0.0.1:8080/requirements/verify.html) confirma dos selecciones en orden inverso.

### Ejemplos avanzados

El servidor de vista previa ofrece otras cinco pruebas. Abre una página para ejecutar la prueba y sigue los enlaces al código para ver cómo funciona el programa.

| Prueba en el navegador | Qué observar en el código |
|---|---|
| [Cálculo paralelo](https://127.0.0.1:8080/parallel/verify.html) | Compara los resultados de la [misma función](examples/parallel/transform/transform.go) en la CPU y la GPU. Sigue después el recorrido de [un resultado de la CPU hasta el siguiente pase de la GPU](examples/parallel/parallel.go). |
| [Campos mixtos](https://127.0.0.1:8080/fields/verify.html) | [Dos escrituras y una reducción](examples/fields/fields.go) comparten una transferencia a la GPU. |
| [Simulación](https://127.0.0.1:8080/simulation/verify.html) | `Carry` confirma a la vez [el contador de la CPU y las posiciones de la GPU](INTEGRATION.md#a-frame-is-a-version). Si falla alguna actualización, la revisión no cambia. |
| [Dibujo indirecto](https://127.0.0.1:8080/visibility/verify.html) | El [dibujo](INTEGRATION.md#keep-the-draw-on-the-gpu) mantiene en la GPU los identificadores compactados y el número de vértices. |
| [Selección estereoscópica](https://127.0.0.1:8080/inspection/verify.html) | [Las imágenes de ambos ojos y un vóxel](INTEGRATION.md#confirm-a-stereo-selection) deben identificar el mismo objeto en una misma revisión. |

La simulación pasa las posiciones de un fotograma al siguiente. Ejecuta `go run ./cmd/lane explain ./examples/simulation moved` y busca la línea `carry view/moved into view/positions on the next revision`. Al confirmar el fotograma, el resultado `moved` se convierte en la entrada `positions` del siguiente.

## Examinar el plan

Puedes rastrear el origen del resultado `inspect` del panel sin GPU y sin iniciar el servidor de vista previa. Ejecuta estos comandos desde la raíz del repositorio. Cada uno [ejecuta el código de inicialización del paquete y la función `Build`](MODEL.md#translation-and-checks).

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

`1 parent hop` indica que el clic lee un valor de su vista padre. La GPU evalúa `Above` una vez por vista. La alerta y el clic leen los mismos cuatro bytes, identificados como `word 0`. Omite `inspect` para ver el [plan completo](MODEL.md#reading-a-plan). Si varios resultados tienen el mismo nombre, usa la ruta completa `view/press/inspect`.

`build` guarda el módulo en `lane.mjs` en el directorio actual. Añade `-export-plan` para incluir la explicación completa como una cadena llamada `plan` que puedes importar junto con `create`. El servidor de ejemplos usa esta opción para que cada página muestre el plan con el que se generó su módulo.

### Cómo influyen los consumidores en el lugar de ejecución

Los botones del [panel](https://127.0.0.1:8080/) permiten alternar entre tres programas en Go compilados por separado. Los tres usan la misma función `Above`. En los dos primeros, `Map2` deja que el compilador elija dónde ejecutarla.

| Modo | Qué necesita la CPU | Dónde se ejecuta `Above` | GPU → CPU por vista |
|---|---|---|---|
| [Alert only](examples/dashboard/dashboard.go) | Indicador de alerta | GPU | 4 bytes |
| [Show peaks](examples/dashboard/details/details.go) | Ambos máximos y el indicador | CPU | 8 bytes |
| [Pin to GPU](examples/dashboard/pinned/pinned.go) | Ambos máximos y el indicador, con `OnGPU2` | GPU | 12 bytes |

La diferencia entre **Alert only** y **Show peaks** está en los datos que la CPU necesita mostrar. El [panel de detalles](examples/dashboard/details/details.go) reutiliza la función `Alert` sin modificarla y solicita también los dos máximos.

```go
left, right := dashboard.Alert(view)
lane.Later(view, "leftCount", left)
lane.Later(view, "rightCount", right)
```

Cuando ambos valores llegan a la CPU, esta puede calcular el indicador sin otra transferencia. **Pin to GPU** usa `OnGPU2` para mantener la comparación en la GPU, por lo que la CPU recibe una tercera palabra con el indicador. Compara los tres planes desde la raíz del repositorio.

```sh
go run ./cmd/lane explain ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard/details
go run ./cmd/lane explain ./examples/dashboard/pinned
```

Con la selección automática, las operaciones escalares cuyas entradas ya están disponibles en la CPU se ejecutan allí. Cuando puede elegir, el compilador [minimiza el costo conjunto](MODEL.md#what-placement-minimizes) de las transferencias de escalares y la ejecución. Con `Cost` puedes fijar el costo de ejecución en cada dispositivo tomando como unidad la transferencia de una palabra de 32 bits. Ambos costos son cero por defecto. El modelo cuenta una ejecución por evento y excluye la frecuencia y la latencia.

### Comprobar cuándo está disponible un resultado

La **ubicación** indica dónde se ejecuta una función. La [**disponibilidad**](MODEL.md#when-an-answer-becomes-usable) indica cuándo puedes usar el resultado. En **Show peaks**, `Above` se ejecuta en la CPU, pero aún debe esperar a que la GPU devuelva los dos valores. Pedir el indicador con `Now` daría un error de compilación.

En el archivo `dashboard/dashboard.go` de [tu módulo de Go](#usar-lane-en-un-módulo-de-go), sustituye `lane.Later(press, "inspect", high)` por `lane.Now(press, "inspect", high)`. Ejecuta `go run code.hybscloud.com/lane/cmd/lane check ./dashboard` desde la raíz del módulo. Los tipos de Go siguen siendo compatibles. La [comprobación de disponibilidad falla](MODEL.md#diagnosing-a-rejected-now) porque el clic puede llegar antes que el resultado de la GPU.

- Para empezar a procesar el clic de inmediato, vuelve a usar `Later` y ejecuta `await press.results.inspect` cuando necesites el resultado.
- Para leer el indicador desde el inicio, usa `lane.Now(press, "inspect", lane.Require(press, high))`. En el ejemplo de JavaScript, inserta `await view7.ready.press` antes de `const press = view7.child("press")`. Así podrás leer `press.results.inspect` sin `await`.

Después de aplicar una de las dos soluciones, vuelve a generar `dashboard.mjs` y recarga la página. Ambas versiones muestran `true false`.

## Eventos, kernels y datos

[Modelo de computación](MODEL.md) · [Integración con el navegador](INTEGRATION.md)

- Declara todos los eventos y valores en una sola goroutine durante `Build`. Un evento puede leer sus propios valores y los de sus antecesores. Pasa una referencia a [otros paquetes de Go](MODEL.md#composing-go-packages) para compartir un cálculo. Llamar dos veces a `Map` declara dos cálculos.
- Usa nombres distintos para las entradas, los eventos hijos y los resultados de un mismo evento. Los nombres deben usar UTF-8 válido y no pueden estar vacíos, contener solo espacios en blanco ni incluir `/`, CR, LF o NUL.
- Un *kernel* es una función de Go que se traduce para ejecutarse en el navegador. Pasa al operador una función pura, con nombre y sin parámetros de tipo. Debe aceptar uno o dos escalares y devolver uno. Las [reglas de los kernels](MODEL.md#kernel-rules) detallan las expresiones admitidas, la evaluación anticipada y los límites numéricos.

### Cuándo leer los resultados

| Go | Cómo usar el resultado en el navegador |
|---|---|
| `Now` | Lee `event.results[name]` al inicio del evento. |
| `Later` | El evento puede empezar mientras el resultado sigue pendiente. Usa `await event.results[name]` cuando lo necesites. |
| `After` | Declara un nuevo evento hijo que espere un valor de un antecesor. Ejecuta `await parent.ready[name]` antes de iniciar el evento hijo. |
| `Require` | Añade un requisito a un evento hijo ya declarado. La misma promesa `parent.ready[name]` cubre todos sus requisitos. |

### Entradas y campos

Proporciona las entradas por nombre al iniciar un evento. Un valor individual, como un `uint32`, es un *escalar*. Un arreglo de palabras de 32 bits es un *campo*. Para `GPUInput`, usa un `GPUBuffer` sin mapear del mismo dispositivo que pasaste a `create`.

| Tipo en Go | `CPUInput` | `GPUInput` |
|---|---|---|
| `uint32` | `number` · Entero entre 0 y 2³² − 1, ambos incluidos | Primera palabra en orden little-endian de un búfer `STORAGE` |
| `bool` | `boolean` | Misma representación que `uint32`. Cualquier valor distinto de cero equivale a verdadero. |
| `float32` | `number` · Finito tras el redondeo a binary32 | Primera palabra de un búfer `STORAGE` interpretada como `f32` |
| `[]uint32` | `Uint32Array` | Tamaño en bytes divisible entre cuatro. Usa `COPY_SRC` para selección o lectura directa, `STORAGE` para cálculo o ambas opciones si procede. |

### Operaciones con campos

`Len` obtiene el número de palabras, que puede ser cero, sin leer los elementos. Para `At`, usa un [índice dentro de los límites y disponible en la CPU](MODEL.md#when-the-index-is-pending). En una misma instancia, [reutilizar las referencias al campo y al índice](MODEL.md#sharing-a-selected-word) permite compartir una copia de cuatro bytes por campo de origen en la GPU.

Usa `Each` para transformar cada palabra o `EachIndex` para incluir su posición. [`EachWith`](MODEL.md#one-scalar-for-a-field) pasa a cada palabra el mismo escalar disponible al inicio, como el intervalo de tiempo de un fotograma. `Zip` combina campos de igual longitud. Para devolver o guardar un campo completo o para reducirlo, el campo debe tener al menos un elemento.

[`Reduce`](MODEL.md#ordered-reductions) combina los pares adyacentes en el mismo orden en la CPU y en la GPU. Por ejemplo, al aplicar la resta a `[10, 3, 5, 1, 2]`, se obtiene `((10 - 3) - (5 - 1)) - 2 = 1`. Si solo cambian unas pocas palabras entre fotogramas y la CPU puede calcular la reducción de inmediato, [`Memo`](INTEGRATION.md#updating-a-reduction-across-frames) puede ahorrar trabajo al conservar en memoria el árbol anterior.

El [ejemplo de dibujo indirecto](examples/visibility/visibility.go) necesita los identificadores de los objetos visibles y su cantidad. Dados los identificadores `[7, 4, 9]` y la máscara `[1, 0, 2]`, cada valor distinto de cero en la máscara selecciona el identificador correspondiente.

| Operación | Resultado | Interpretación |
|---|---|---|
| [`Compact`](INTEGRATION.md#fields-and-numerical-kernels) | `[7, 9, 0]` | Conserva los identificadores seleccionados en orden y rellena el resto con ceros. |
| `Rank` | `[1, 1, 2]` | Cuenta los identificadores seleccionados hasta cada posición inclusive. En este dibujo de puntos, la última palabra indica el número de vértices. |

Si la CPU solo necesita los identificadores compactados, el compilador puede calcular cada identificador y el valor correspondiente de la máscara en el mismo bucle que los compacta.

### Vida útil de los búferes

- Conserva los campos prestados sin cambios hasta la última lectura de la CPU o el último envío a la GPU, incluidos los usos de los eventos descendientes. Cada `Uint32Array` devuelto es una [copia independiente](MODEL.md#field-snapshots).
- Asigna a cada `Store` un búfer `STORAGE` propio, sin mapear y con espacio suficiente para el resultado. Debe ser distinto de las entradas y los demás destinos activos. Usa `await occurrence.results[name]` para recuperar el búfer. La promesa puede rechazarse incluso después de enviar la escritura.
- Si cancelas la confirmación de una escritura diferida, [espera a que se liberen los recursos locales](MODEL.md#store-receipts-and-buffer-reuse) con `await occurrence.done` antes de reutilizar el búfer. Los eventos hijos y la GPU aún pueden estar trabajando.
- Si se pierde el dispositivo, vuelve a llamar a `create` con otro dispositivo.

## Pruebas y rendimiento

- `go test ./...` comprueba el compilador y la implementación de referencia en Go. Con Node.js 22 o posterior también reproduce distintos órdenes de finalización en un dispositivo simulado.
- `go run ./examples/serve.go -verify google-chrome` ejecuta las [pruebas en el navegador](MODEL.md#browser-checks) con SwiftShader, un adaptador WebGPU por software. Puedes sustituir `google-chrome` por la ruta de otro navegador basado en Chromium. Para que el navegador elija el adaptador, añade `-software=false` y comprueba cuál indica el informe.
- La [guía de rendimiento](BENCHMARKS.md) explica cómo medir por separado la compilación, la reproducción en Go y la entrega de resultados en el navegador.

## Licencia

[MIT](LICENSE) · ©2026 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
