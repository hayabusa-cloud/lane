# lane

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/lane.svg)](https://pkg.go.dev/code.hybscloud.com/lane)
[![CI](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/ci.yml)
[![Benchmarks](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml/badge.svg?branch=main)](https://github.com/hayabusa-cloud/lane/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/lane/branch/main/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/lane)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

[English](README.md) | [简体中文](README.zh-CN.md) | [Español](README.es.md) | [日本語](README.ja.md) | **Français**

Déclarez vos calculs CPU et GPU en Go et exécutez-les dans le navigateur.

## Vue d’ensemble

`lane` est un modèle de programmation en Go accompagné d’un compilateur qui répartit les calculs entre le CPU et le GPU dans le navigateur. Vous écrivez des fonctions Go et déclarez quelles parties de l’application ont besoin de chaque résultat et à quel moment.

Chaque vue du [tableau de bord](#page-web--partager-un-résultat-avec-later) présente un graphique de latence. Une alerte s’affiche si une barre représente plus de 20 requêtes. Si vous cliquez sur la vue 7 juste avant l’actualisation du tableau, le résultat doit correspondre à l’alerte de la vue 7, même si l’application lit d’abord l’alerte de la vue 8.

Ouvrir une vue et cliquer dessus sont deux **événements**. Vous déclarez chacun d’eux une seule fois en Go. À chaque ouverture, la vue dispose de sa propre **version** du résultat. En déclarant le clic comme événement enfant de la vue, vous le rattachez à cette version.

Utilisez `Later` si le gestionnaire du clic peut démarrer tout de suite et attendre le résultat. Utilisez `Now` si le résultat doit être disponible dès le début de l’événement.

Le compilateur tient compte de tous les usages d’une valeur pour [décider où la calculer](#comment-les-consommateurs-déterminent-le-lieu-du-calcul) et quels transferts partager. Dans le mode par défaut du tableau de bord, l’alerte et tous les clics sur une même vue partagent une seule *lecture depuis le GPU*, qui transfère quatre octets vers le CPU.

Lors de la compilation, `lane` exécute une fois votre fonction Go `Build` pour recueillir les déclarations. Il génère un module JavaScript qui inclut, si nécessaire, des shaders en WGSL pour WebGPU. Votre application importe le module et fournit les entrées de chaque événement. Le navigateur n’a pas besoin de l’environnement d’exécution de Go.

[Utiliser lane dans un module Go](#utiliser-lane-dans-un-module-go) · [Exécuter les exemples](#exécuter-les-exemples) · [Examiner le plan](#examiner-le-plan) · [Événements, noyaux de calcul et données](#événements-noyaux-de-calcul-et-données) · [Tests et mesures de performance](#tests-et-mesures-de-performance)

## Utiliser lane dans un module Go

Le [tableau de bord](#page-web--partager-un-résultat-avec-later) utilise deux valeurs calculées sur le GPU. Le [moteur de rendu](examples/dashboard/histogram.mjs) repère la barre la plus haute de chaque moitié du graphique de latence. `Above` vérifie si l’une de ces deux barres représente plus de 20 requêtes.

### Déclarer l’alerte en Go

Dans un module qui utilise Go 1.27 ou une version ultérieure, créez `dashboard/dashboard.go`. Commencez par `package dashboard` et `import "code.hybscloud.com/lane"`, puis ajoutez les deux fonctions ci-dessous. Dans cet exemple, le corps de la [fonction auxiliaire `Alert` du tableau de bord](examples/dashboard/dashboard.go) figure directement dans `Build`.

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

En Go, `high` est une référence de type `lane.Value[bool]` à l’indicateur d’alerte. Les deux appels à `Later` reçoivent la même référence. L’alerte et le clic partagent donc le résultat d’une seule comparaison.

Exécutez ces commandes à la racine du module pour ajouter `lane` et générer `dashboard.mjs`. Si vous utilisez une copie locale de `lane`, ajoutez d’abord une directive `replace`.

```sh
go get code.hybscloud.com/lane
go run code.hybscloud.com/lane/cmd/lane build -o dashboard.mjs ./dashboard
```

### Lire les résultats en JavaScript

Placez ce code dans un module JavaScript à côté de `dashboard.mjs` et chargez-le dans le navigateur via HTTPS ou depuis localhost. Vous pouvez aussi [lancer les exemples](#exécuter-les-exemples) et coller le code dans la console du navigateur sur la page du tableau de bord.

La fonction `word` écrit chaque maximum dans un tampon `STORAGE` WebGPU distinct. L’exemple ouvre les vues 7 et 8, puis lit l’alerte de la vue la plus récente avant le résultat du clic sur la vue 7.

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

La console affiche `true false`. La barre la plus haute de la vue 8 représente 21 requêtes. Même après `view7.close()`, le clic donne le résultat de la vue 7, où la barre la plus haute représente 20 requêtes.

Dans une application, réutilisez `open` d’une vue à l’autre et attendez d’avoir fini d’utiliser le périphérique avant d’appeler `device.destroy()`. Pour un module qui utilise uniquement le CPU, appelez `await create()` sans fournir de périphérique. Pour pouvoir [annuler l’initialisation](MODEL.md#opening-and-closing-events), passez un `AbortSignal` comme second argument de `create(device, signal)`.

## Exécuter les exemples

Depuis la racine du dépôt, lancez le serveur de prévisualisation avec une version 64 bits de Go 1.27 ou ultérieure.

```sh
go run ./examples/serve.go
```

Au démarrage, le serveur compile les exemples et utilise [zh2](https://code.hybscloud.com/zh2) pour les servir depuis la mémoire via HTTP/2. Redémarrez-le après avoir modifié un exemple.

Le certificat HTTPS par défaut est temporaire. Votre navigateur peut donc afficher un avertissement. Pour utiliser un certificat que votre navigateur reconnaît pour `127.0.0.1`, ajoutez `-cert cert.pem -key key.pem` à la commande.

Ouvrez ces trois exemples interactifs dans un navigateur compatible avec WebGPU. Le même serveur propose aussi des [exemples avancés](#exemples-avancés).

| Exemple | Accès au résultat | Code du navigateur | Lecture depuis le GPU |
|---|---|---|---|
| [Latency monitor](https://127.0.0.1:8080/) | [`Later`](#page-web--partager-un-résultat-avec-later) · Attendre le résultat dans le gestionnaire du clic | `await press.results.inspect` | 4, 8 ou 12 octets par vue |
| [Drift](https://127.0.0.1:8080/particles/) | [`Now` et `Later`](#jeu-en-2d--déplacer-le-curseur-et-calculer-le-score) · Déplacer le curseur immédiatement et actualiser le score ensuite | `step.results.cursor` et `await step.results.caught` | 4 octets par pas |
| [Beacon Towers](https://127.0.0.1:8080/picking/) | [`After`](#jeu-en-3d--confirmer-une-sélection-avec-after) · Attendre l’identifiant avant de confirmer | `await probe.ready.confirm` | 4 octets par sélection |

Sur chaque page, dépliez **Execution plan** pour voir quelles opérations s’exécutent sur le CPU et sur le GPU. Vous pouvez comparer les plans sans WebGPU. Pour essayer les scripts ci-dessous, activez WebGPU et utilisez la console du navigateur sur la page correspondante.

### Page web · Partager un résultat avec Later

En mode **Alert only**, cliquez sur **View 7**, puis sur **New view**. Le tableau de bord affiche maintenant les vues 8 et 9, mais la sélection indique toujours `Picked view 7 · 20 or below`.

La [déclaration en Go](#déclarer-lalerte-en-go) associe le même indicateur à l’alerte et à chaque clic. En JavaScript, `open({ left, right })` crée une [instance de la vue](MODEL.md#a-value-has-an-owner) et lance la lecture depuis le GPU. Le gestionnaire du clic appelle `view.child("press")` sur cette instance et obtient le résultat avec `await press.results.inspect`.

Chaque demande faite avec `Later` a sa propre promesse annulable. Dix clics sur une même vue partagent les mêmes quatre octets. Ouvrir deux vues entraîne un transfert de huit octets, même sans aucun clic.

Passez à **Show peaks**, puis à **Pin to GPU**. Les alertes restent les mêmes. Observez où s’effectue la comparaison et [combien d’octets reviennent au CPU](#comment-les-consommateurs-déterminent-le-lieu-du-calcul).

<details>
<summary>Console du navigateur · Annuler l’alerte et conserver le résultat du clic</summary>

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

La console affiche `7 AbortError false` et `8 AbortError true`. L’annulation de l’alerte entraîne le rejet de sa promesse. Fermer la vue empêche de nouveaux clics et laisse le traitement du clic en cours se terminer. Le [test du tableau de bord](https://127.0.0.1:8080/verify.html) compare le résultat avec celui d’une passe WebGPU écrite à la main.

</details>

### Jeu en 2D · Déplacer le curseur et calculer le score

Dans [Drift](examples/particles/index.html), déplacez l’anneau avec le pointeur ou les touches fléchées et appuyez sur **Step**. Les coordonnées du curseur s’affichent immédiatement. Le score se met à jour quand le GPU indique combien de particules dorées sont entrées dans l’anneau. Appuyez sur **Play** pour essayer d’en collecter 160 en 480 pas.

Au début de chaque pas, le CPU dispose des deux coordonnées du curseur et le GPU de 8 192 particules. Dans `Build`, le [programme Go](examples/particles/particles.go) déclare que la position du curseur doit être disponible immédiatement et que le nombre de captures peut arriver plus tard.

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

Avec `Now`, le [jeu](examples/particles/game.mjs) lit immédiatement la position du curseur. Le CPU regroupe les deux coordonnées dans un mot de quatre octets et le transmet au GPU une seule fois par pas. `EachWith` utilise ce mot pour chaque particule. `Store` écrit les particules mises à jour dans un tampon de 32 Kio que le [moteur de rendu](examples/particles/field.mjs) utilise directement pour le dessin.

`Reduce` additionne les nouvelles captures. Le GPU ne renvoie au CPU que ce total de quatre octets. Une fois la commande de dessin soumise et le total reçu, le jeu échange les deux tampons pour le pas suivant.

<details>
<summary>Console du navigateur · Capturer une particule sur deux</summary>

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

La console affiche `1124 1`. La position `(100, 1)` du curseur est codée par `100 + 1024`. Une particule atteint le centre. L’autre se trouve à 33 unités, juste en dehors de l’anneau de rayon 32. Le [test dans le navigateur](https://127.0.0.1:8080/particles/verify.html) vérifie chaque particule à l’aide d’un calcul indépendant.

</details>

### Jeu en 3D · Confirmer une sélection avec After

Dans Beacon Towers, le traitement de l’aperçu peut commencer pendant que le GPU identifie le bloc. La confirmation ne peut commencer qu’une fois l’identifiant disponible.

Sélectionnez le toit doré au centre de la vue 7. Faites pivoter la caméra, choisissez **New view**, puis **Confirm selection**. Le jeu affiche `Confirmed block 713 from view 7`. Pour gagner, confirmez la tour dorée dans trois vues différentes.

Pour identifier le bloc visible, le [moteur de rendu](examples/picking/scene.mjs) applique le même test de profondeur à la couleur et à l’identifiant de l’objet. Le [jeu](examples/picking/index.html) ramène les coordonnées dans les limites de l’image de 512 × 384 pixels. Le [code de sélection](examples/picking/picking.go) lit alors l’identifiant de ce pixel dans la texture au format `r32uint`.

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

L’aperçu et la confirmation partagent une seule lecture de quatre octets. `After` déclare un événement enfant, `confirm`, qui ne peut commencer que lorsque l’identifiant est disponible. La référence `ready` renvoyée par `After` offre cette garantie. Vous pouvez donc la passer à `Now`. Si vous lui passez la référence initiale `id`, la compilation échoue.

Exécutez `await probe.ready.confirm` avant d’appeler `probe.child("confirm")`. Un appel prématuré lève une exception sans mettre l’événement en attente.

<details>
<summary>Console du navigateur · Fermer la scène avant de confirmer</summary>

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

La console affiche `713 713`. Une fois la scène fermée, aucune nouvelle sélection ne peut commencer. La sélection en cours conserve l’identifiant de l’objet. Le [test de sélection](https://127.0.0.1:8080/picking/verify.html) vérifie aussi le score et le redémarrage.

</details>

Si l’événement enfant existe déjà, passez le résultat de `lane.Require(confirm, id)` à `Now`. Plusieurs fonctions peuvent [ajouter leurs propres prérequis](MODEL.md#combining-requirements). Dans l’[exemple à deux points](cmd/lane/testdata/requirements/requirements.go), une seule promesse indique que les deux extrémités et le tableau des étiquettes sont prêts. Le [test dans le navigateur](https://127.0.0.1:8080/requirements/verify.html) confirme deux sélections dans l’ordre inverse.

### Exemples avancés

Le serveur de prévisualisation propose cinq autres tests. Ouvrez chaque page pour exécuter le test, puis suivez les liens vers le code source pour voir comment fonctionne le programme.

| Test dans le navigateur | Points à observer dans le code |
|---|---|
| [Calcul parallèle](https://127.0.0.1:8080/parallel/verify.html) | Comparez les résultats d’une [même fonction](examples/parallel/transform/transform.go) sur le CPU et le GPU. Suivez ensuite [un résultat du CPU jusqu’à la passe suivante du GPU](examples/parallel/parallel.go). |
| [Tableaux mixtes](https://127.0.0.1:8080/fields/verify.html) | [Deux écritures et une réduction](examples/fields/fields.go) partagent un transfert vers le GPU. |
| [Simulation](https://127.0.0.1:8080/simulation/verify.html) | `Carry` valide en même temps [le compteur sur le CPU et les positions sur le GPU](INTEGRATION.md#a-frame-is-a-version). Si une mise à jour échoue, le numéro de révision reste inchangé. |
| [Dessin indirect](https://127.0.0.1:8080/visibility/verify.html) | Le [dessin](INTEGRATION.md#keep-the-draw-on-the-gpu) conserve les identifiants compactés et le nombre de sommets sur le GPU. |
| [Sélection stéréoscopique](https://127.0.0.1:8080/inspection/verify.html) | [Les images des deux yeux et un voxel](INTEGRATION.md#confirm-a-stereo-selection) doivent désigner le même objet pour une même révision. |

La simulation transmet les positions d’une image à la suivante. Exécutez `go run ./cmd/lane explain ./examples/simulation moved` et cherchez la ligne `carry view/moved into view/positions on the next revision`. À la validation de l’image, le résultat `moved` devient l’entrée `positions` de l’image suivante.

## Examiner le plan

Vous pouvez retrouver l’origine du résultat `inspect` du tableau de bord sans GPU et sans lancer le serveur de prévisualisation. Exécutez ces commandes à la racine du dépôt. Chacune [exécute le code d’initialisation du paquet et la fonction `Build`](MODEL.md#translation-and-checks).

```sh
go run ./cmd/lane check ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard inspect
go run ./cmd/lane build ./examples/dashboard
```

`check` indique deux événements, deux résultats et quatre octets transférés. La sortie de `explain` permet de remonter du résultat `inspect` du clic à la vue qui l’a calculé.

```text
view/press/inspect: Later Above(left, right), bound to view (1 parent hop)
  v0 = GPU input view/left (STORAGE, binding 0), keep through GPU submission at view
  v1 = GPU input view/right (STORAGE, binding 1), keep through GPU submission at view
  v2 = GPU (automatic) Above(v0, v1) at dashboard.go:17:10
  copy 4 bytes for v2 once per view, decode word 0 (4 bytes in one map)
  share the same word with view/alert
```

La mention `1 parent hop` indique que le clic lit une valeur de son événement parent, la vue. Le GPU évalue `Above` une seule fois par vue. L’alerte et le clic lisent les mêmes quatre octets, désignés par `word 0`. Omettez `inspect` pour consulter le [plan complet](MODEL.md#reading-a-plan). Si plusieurs résultats portent le même nom, utilisez le chemin complet `view/press/inspect`.

`build` écrit le module dans le fichier `lane.mjs` du répertoire courant. Ajoutez `-export-plan` pour inclure l’explication complète sous forme de chaîne de caractères nommée `plan` à importer avec `create`. Le serveur de prévisualisation utilise cette option pour que chaque page affiche le plan qui a servi à produire son module.

### Comment les consommateurs déterminent le lieu du calcul

Les boutons du [tableau de bord](https://127.0.0.1:8080/) permettent de passer d’un programme Go à l’autre. Les trois programmes sont compilés séparément et utilisent la même fonction `Above`. Dans les deux premiers, `Map2` laisse le compilateur choisir où l’exécuter.

| Mode | Valeurs demandées par le CPU | Exécution de `Above` | GPU → CPU par vue |
|---|---|---|---|
| [Alert only](examples/dashboard/dashboard.go) | Indicateur d’alerte | GPU | 4 octets |
| [Show peaks](examples/dashboard/details/details.go) | Les deux maxima et l’indicateur | CPU | 8 octets |
| [Pin to GPU](examples/dashboard/pinned/pinned.go) | Les deux maxima et l’indicateur, avec `OnGPU2` | GPU | 12 octets |

Les modes **Alert only** et **Show peaks** diffèrent par les données dont le CPU a besoin pour l’affichage. Le [panneau de détails](examples/dashboard/details/details.go) réutilise la fonction `Alert` sans la modifier et demande aussi les deux maxima.

```go
left, right := dashboard.Alert(view)
lane.Later(view, "leftCount", left)
lane.Later(view, "rightCount", right)
```

Une fois les deux valeurs reçues, le CPU peut calculer l’indicateur sans transfert supplémentaire. **Pin to GPU** utilise `OnGPU2` pour imposer la comparaison sur le GPU. Le CPU reçoit donc un troisième mot contenant l’indicateur. Comparez les trois plans depuis la racine du dépôt.

```sh
go run ./cmd/lane explain ./examples/dashboard
go run ./cmd/lane explain ./examples/dashboard/details
go run ./cmd/lane explain ./examples/dashboard/pinned
```

En placement automatique, les opérations scalaires dont toutes les entrées sont prêtes sur le CPU y restent. Lorsque le choix est possible, le compilateur [minimise le coût total](MODEL.md#what-placement-minimizes) des transferts de scalaires et de l’exécution. `Cost` permet de fixer le coût d’exécution sur chaque processeur en prenant pour unité le transfert d’un mot de 32 bits. Les deux coûts sont nuls par défaut. Le modèle compte une occurrence par événement et exclut la fréquence et la latence.

### Vérifier quand un résultat est disponible

Le **placement** indique où s’exécute une fonction. La [**disponibilité**](MODEL.md#when-an-answer-becomes-usable) indique quand son résultat est utilisable. En mode **Show peaks**, `Above` s’exécute sur le CPU, mais doit attendre les deux valeurs en provenance du GPU. Demander l’indicateur avec `Now` provoquerait une erreur de compilation.

Dans le fichier `dashboard/dashboard.go` de [votre module Go](#utiliser-lane-dans-un-module-go), remplacez `lane.Later(press, "inspect", high)` par `lane.Now(press, "inspect", high)`. À la racine du module, exécutez `go run code.hybscloud.com/lane/cmd/lane check ./dashboard`. Les types Go restent compatibles. Le [contrôle de disponibilité échoue](MODEL.md#diagnosing-a-rejected-now) car le clic peut survenir avant que le GPU ait produit le résultat.

- Pour commencer à traiter le clic immédiatement, rétablissez `Later` et exécutez `await press.results.inspect` au moment où vous avez besoin du résultat.
- Pour lire l’indicateur dès le début du traitement, utilisez `lane.Now(press, "inspect", lane.Require(press, high))`. Dans l’exemple JavaScript, insérez `await view7.ready.press` avant `const press = view7.child("press")`. Vous pouvez alors lire `press.results.inspect` sans `await`.

Après avoir choisi l’une des deux solutions, régénérez `dashboard.mjs` et rechargez la page. Les deux versions affichent `true false`.

## Événements, noyaux de calcul et données

[Modèle de calcul](MODEL.md) · [Intégration au navigateur](INTEGRATION.md)

- Déclarez les événements et les valeurs dans une seule goroutine pendant `Build`. Un événement peut lire ses propres valeurs et celles de ses ancêtres. Passez une référence à [d’autres paquets Go](MODEL.md#composing-go-packages) pour partager un calcul. Deux appels à `Map` déclarent deux calculs.
- Donnez des noms distincts aux entrées, aux événements enfants et aux résultats d’un même événement. Utilisez des noms valides en UTF-8, ni vides ni composés uniquement de blancs, sans `/`, CR, LF ou NUL.
- Un *noyau de calcul* est une fonction Go traduite pour le navigateur. Passez directement à l’opérateur une fonction pure, nommée et non générique. Elle prend un ou deux scalaires et en renvoie un. Les [règles des noyaux](MODEL.md#kernel-rules) précisent les expressions admises, les conditions d’évaluation anticipée et les limites numériques.

### Disponibilité des résultats

| Go | Utilisation du résultat dans le navigateur |
|---|---|
| `Now` | Lisez `event.results[name]` dès le début de l’événement. |
| `Later` | L’événement peut commencer avant que le résultat soit disponible. Utilisez `await event.results[name]` au moment où vous en avez besoin. |
| `After` | Déclarez un nouvel événement enfant qui attend une valeur d’un événement ancêtre. Exécutez `await parent.ready[name]` avant de déclencher l’enfant. |
| `Require` | Ajoutez une condition à un événement enfant déjà déclaré. La même promesse `parent.ready[name]` couvre toutes ses conditions de démarrage. |

### Entrées et tableaux

Fournissez les entrées par leur nom au début de l’événement. Une valeur individuelle, par exemple de type `uint32`, est un *scalaire*. Un tableau de mots de 32 bits forme un *champ*. Pour `GPUInput`, utilisez un `GPUBuffer` non mappé du périphérique que vous avez passé à `create`.

| Type Go | `CPUInput` | `GPUInput` |
|---|---|---|
| `uint32` | `number` · Entier compris entre 0 et 2³² − 1 inclus | Premier mot d’un tampon `STORAGE` en ordre petit-boutiste |
| `bool` | `boolean` | Même disposition que `uint32`. Toute valeur non nulle vaut vrai. |
| `float32` | `number` · Valeur finie après arrondi au format binary32 | Premier mot d’un tampon `STORAGE` interprété comme un `f32` |
| `[]uint32` | `Uint32Array` | Taille en octets divisible par quatre. Utilisez `COPY_SRC` pour une sélection ou une lecture directe, `STORAGE` pour le calcul, ou les deux selon les usages. |

### Opérations sur les tableaux

`Len` donne le nombre de mots, éventuellement nul, sans lire les éléments. Pour `At`, fournissez un [indice valide et disponible sur le CPU](MODEL.md#when-the-index-is-pending). Dans une même occurrence, [réutiliser les références au tableau et à l’indice](MODEL.md#sharing-a-selected-word) permet de partager une seule copie de quatre octets par tableau source sur le GPU.

Utilisez `Each` pour transformer chaque mot ou `EachIndex` pour tenir compte de sa position. [`EachWith`](MODEL.md#one-scalar-for-a-field) fournit à chaque mot le même scalaire disponible dès le début, par exemple le pas de temps d’une image. `Zip` combine deux tableaux de même longueur. Un tableau doit être non vide pour être renvoyé ou écrit en entier, ou pour faire l’objet d’une réduction.

[`Reduce`](MODEL.md#ordered-reductions) combine les éléments adjacents par paires dans le même ordre sur le CPU et le GPU. Par exemple, la soustraction appliquée à `[10, 3, 5, 1, 2]` donne `((10 - 3) - (5 - 1)) - 2 = 1`. Si seuls quelques mots changent d’une image à l’autre et que le CPU peut effectuer la réduction immédiatement, [`Memo`](INTEGRATION.md#updating-a-reduction-across-frames) peut éviter des calculs en gardant l’arbre précédent en mémoire.

L’[exemple de dessin indirect](examples/visibility/visibility.go) utilise les identifiants des objets visibles et leur nombre. Avec les identifiants `[7, 4, 9]` et le masque `[1, 0, 2]`, chaque valeur non nulle du masque sélectionne l’identifiant correspondant.

| Opération | Résultat | Interprétation |
|---|---|---|
| [`Compact`](INTEGRATION.md#fields-and-numerical-kernels) | `[7, 9, 0]` | Conserve les identifiants sélectionnés dans l’ordre et complète par des zéros. |
| `Rank` | `[1, 1, 2]` | Compte les identifiants sélectionnés jusqu’à chaque position incluse. Dans ce tracé de points, le dernier mot donne le nombre de sommets. |

Si le CPU n’a besoin que des identifiants compactés, le compilateur peut calculer les identifiants et les valeurs du masque dans la boucle qui effectue le compactage.

### Durée de vie des tampons

- Gardez les tableaux empruntés intacts jusqu’à la dernière lecture par le CPU ou la dernière soumission au GPU, y compris pour les événements descendants. Chaque `Uint32Array` renvoyé est une [copie indépendante](MODEL.md#field-snapshots).
- Réservez à chaque `Store` un tampon `STORAGE` non mappé, assez grand pour le résultat et distinct des entrées et des autres destinations en cours d’utilisation. Récupérez le tampon avec `await occurrence.results[name]`. La promesse peut être rejetée après la soumission de l’écriture.
- Si vous annulez la confirmation d’une écriture différée, [attendez la libération des ressources locales](MODEL.md#store-receipts-and-buffer-reuse) avec `await occurrence.done` avant de réutiliser le tampon. Les événements enfants et le GPU peuvent encore être actifs.
- En cas de perte du périphérique, rappelez `create` avec un nouveau périphérique.

## Tests et mesures de performance

- `go test ./...` vérifie le compilateur et l’implémentation de référence en Go. Avec Node.js 22 ou une version ultérieure, la commande reproduit aussi plusieurs ordres d’achèvement sur un périphérique simulé.
- `go run ./examples/serve.go -verify google-chrome` lance les [tests dans le navigateur](MODEL.md#browser-checks) avec SwiftShader, un adaptateur WebGPU logiciel. Vous pouvez remplacer `google-chrome` par le chemin d’un autre navigateur basé sur Chromium. Pour laisser le navigateur choisir l’adaptateur, ajoutez `-software=false` et vérifiez l’adaptateur indiqué dans le rapport.
- Le [guide des mesures de performance](BENCHMARKS.md) explique comment mesurer séparément la compilation, la réexécution en Go et la remise des résultats dans le navigateur.

## Licence

[MIT](LICENSE) · ©2026 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
