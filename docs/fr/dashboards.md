# Tableaux de bord

Composez des vues opérationnelles libres sur une grille de 12 colonnes, filtrez un tableau partagé à la volée par l'URL, faites défiler vos écrans automatiquement sur un mur NOC, modifiez la mise en page visuellement ou en JSON `version: 2` et automatisez vos tableaux de bord via `/api/v1/views`.

![Tableau de bord libre Global NOC Control Room avec indicateurs globaux, causes racines actives, courbe de latence HTTP avec badges de seuils et santé par realm](console:dashboards "Tableau de bord libre sur 12 colonnes avec indicateurs du parc, causes racines actives, courbe de latence HTTP avec badges de seuils hors échelle et santé par realm.")

## Modèles de départ

Ouvrez *Tableaux de bord* (`/portals`) et cliquez sur *Nouveau tableau de bord* pour partir d'un des quatre modèles intégrés — chaque carte affiche un aperçu schématique SVG de sa grille avant création :

| Modèle | Idéal pour | Éléments pré-configurés |
| --- | --- | --- |
| *Salle de supervision* | Écrans muraux NOC couvrant tout le cluster | Synthèse *Chiffres* pleine largeur, *Problèmes* non traités par symptôme, *Cartes* au niveau automatique et mosaïque *Carrés* de 500 hôtes |
| *Une équipe ou un site* | Portail dédié à un realm ou un groupe d'hôtes | *Chiffres* de synthèse, mosaïque *Carrés* des hôtes, *Problèmes* par symptôme, tableau *Lignes* des contrôles et flux *Événements* |
| *Astreinte* | Triage ciblé sur ce qui n'est pas encore pris en charge | Compteurs clés (`unhandled`, `hosts_down`, `services_trouble`), *Problèmes* non traités par symptôme, *Lignes* d'hôtes à traiter et derniers changements d'état |
| *Vide* | Tableaux sur mesure partis de zéro | Grille vide prête pour vos éléments ou un JSON collé |

Pour voir tous les tableaux de bord et filtres enregistrés accessibles à votre compte — même lorsqu'un tableau d'équipe s'ouvre par défaut — ouvrez `/portals?view=all` ou cliquez sur *Tous les tableaux de bord*. Cliquez sur *Dupliquer* pour cloner un tableau partagé en copie privée.

## Édition visuelle, annuler/rétablir et affichage en grand

Cliquez sur *Modifier* sur un tableau dont vous êtes propriétaire (ou disposant du droit `edit`) pour réorganiser, redimensionner et régler chaque élément en direct sur la grille 12 colonnes :

- **Aperçus schématiques des modèles et éléments** : le sélecteur *Nouveau tableau de bord* comme la galerie *Ajouter un élément* présentent des vignettes filaires SVG afin de visualiser la structure avant ajout.
- **Historique Annuler / Rétablir** : chaque modification de mise en page est mémorisée jusqu'à 30 étapes. Utilisez les boutons *Annuler* / *Rétablir* de la barre haute ou les raccourcis `Ctrl+Z` et `Ctrl+Shift+Z` / `Ctrl+Y` (`Cmd` sur macOS) hors champ texte.
- **Sélection par clic et glisser par poignée** : cliquez n'importe où dans une carte pour la sélectionner et ouvrir ses réglages (les liens internes restent inactifs pendant l'édition). Le glisser-déposer s'amorce uniquement depuis la poignée en haut à gauche (*Glisser pour réorganiser*) pour éviter tout déplacement involontaire lors d'une sélection de texte.
- **Guides d'alignement 12 colonnes et pastille de taille** : tirer le coin inférieur droit d'un élément affiche des guides pointillés sur les 12 colonnes et une pastille de dimensions en direct (`2`–`12` col., `Auto` ou `1`–`12` lignes). Donnez le focus à la poignée et utilisez `ArrowLeft` / `ArrowRight` / `ArrowUp` / `ArrowDown` pour ajuster au clavier. Sur écran plus étroit, cliquez sur *Replier* / *Déplier* pour escamoter le panneau d'édition.
- **Sélecteur de mesures par lot** : dans les réglages d'un élément *Mesures* (`multi_perfdata`), utilisez le champ d'hôte avec autocomplétion clavier, choisissez un service puis cochez plusieurs métriques pour les ajouter en une seule fois (jusqu'à 16 cibles par carte).
- **Affichage d'un élément en grand** : en consultation, cliquez sur *Afficher en grand* dans l'en-tête d'une carte pour ouvrir une courbe, une liste de problèmes ou une mosaïque en plein écran (`Esc` ferme la vue).

## Fréquence d'actualisation et rotation TV en mode mural

Le mode consultation offre des contrôles de rafraîchissement et une rotation automatique pour écrans muraux :

- **Fréquence d'actualisation et pause** : choisissez la cadence en haut du tableau (`Live`, `15s`, `30s`, `60s` ou `Paused` — en français : *Direct*, *15 s*, *30 s*, *60 s*, *En pause*), cliquez sur *Pause* / *Reprendre* pour figer toutes les courbes pendant une analyse, ou sur *Tout actualiser* pour forcer le rechargement immédiat de tous les éléments.
- **Rotation TV en mode mural** : dès que deux tableaux de bord ou plus sont visibles, cliquez sur *Rotation TV* depuis *Tous les tableaux de bord* pour passer en *Mode mural* et alterner tous les tableaux toutes les 30 secondes (`/portals?playlist=all&every=30`). Vous pouvez aussi ouvrir directement une sélection précise par URL :
  - `?playlist=id1,id2&every=30` fait tourner uniquement les identifiants listés dans cet ordre (les identifiants inconnus ou non autorisés sont ignorés).
  - `?playlist=all&every=30` fait tourner tous les tableaux de bord visibles par le compte connecté.
  - `every` règle la durée d'affichage en secondes (`5` à `600`, `30` par défaut).
  - Un bandeau flottant en bas affiche la position dans la rotation, le compte à rebours et les boutons *Tableau de bord précédent* / *Mettre la rotation en pause* / *Tableau de bord suivant* / *Arrêter la rotation*. Il disparaît automatiquement après 4 secondes d'inactivité du pointeur et réapparaît au moindre mouvement (ou reste visible en pause).

## Spécification du JSON de mise en page (`version: 2`)

Chaque tableau de bord est enregistré sous forme de document JSON modifiable dans le panneau latéral *En texte* de l'éditeur ou via l'API REST.

```json
{
  "version": 2,
  "scope": { "realm": "Europe" },
  "range": "6h",
  "widgets": [
    {
      "id": "w-1",
      "type": "status",
      "title": "",
      "width": 12,
      "height": 0,
      "config": { "detail": "number" }
    }
  ]
}
```

### Champs racine

| Champ | Valeurs | Rôle |
| --- | --- | --- |
| `version` | `2` | Version courante du schéma. Les anciennes mises en page (`counters`, `weather`, `span`) sont converties automatiquement à la lecture |
| `scope` | Objet (`realm`, `hostgroup`, `servicegroup`, `business_impact`, `check`, `host`) | Périmètre par défaut du tableau. Laissez `{}` pour toute l'installation |
| `range` | `1h`, `6h`, `24h`, `7d`, `30d` | Période par défaut des graphiques de mesures (`6h` par défaut) |
| `widgets` | Tableau d'éléments | Liste ordonnée des éléments placés de gauche à droite sur 12 colonnes |

### Champs communs d'un élément

| Champ | Valeurs | Rôle |
| --- | --- | --- |
| `id` | Chaîne (ex. `w-1`) | Identifiant unique de l'élément dans le tableau |
| `type` | `status`, `problems`, `multi_perfdata`, `events`, `sla_summary`, `markdown_note` | Type d'élément |
| `title` | Chaîne | Titre personnalisé ; laissez `""` pour titrer automatiquement selon le contenu |
| `width` | Entier de `2` à `12` | Largeur en colonnes sur la grille 12 colonnes (bornée automatiquement) |
| `height` | Entier de `0` à `12` | `0` s'adapte au contenu ; `1` à `12` fixe la hauteur par crans de `80px` (`height * 80px`) avec défilement interne |
| `scope` | Objet de sélection optionnel | Fixe le périmètre propre de cet élément, indépendamment du tableau ou de l'URL |
| `config` | Objet | Options propres au type d'élément décrites ci-dessous |

## Types d'éléments et options

### `status` — Synthèse de santé

Affiche n'importe quel niveau de l'installation selon cinq niveaux de finesse :

| Clé | Valeurs | Par défaut |
| --- | --- | --- |
| `detail` | `number` (*Chiffres*), `bar` (*Barre*), `mosaic` (*Carrés*), `tiles` (*Cartes*), `table` (*Lignes*) | `tiles` |
| `level` | `auto` (niveau juste sous le périmètre), `realm`, `hostgroup`, `servicegroup`, `business_impact`, `check`, `host`, `service` | `auto` |
| `show` | `all`, `problems`, `unhandled` | `all` |
| `sort` | `severity`, `problems`, `size`, `name` | `severity` |
| `limit` | Entier de `1` à `500` | `1` (`number`/`bar`), `500` (`mosaic`), `12` (`tiles`), `10` (`table`) |
| `figures` | Tableau parmi `unhandled`, `handled`, `impacts`, `hosts_down`, `services_trouble`, `health` (utilisé quand `detail` vaut `number`) | Les 6 chiffres |

### `problems` — Problèmes racines

| Clé | Valeurs | Par défaut |
| --- | --- | --- |
| `group_by` | `symptom`, `check`, `host`, `hostgroup`, `servicegroup`, `realm`, `none` (*Un par un*) | `none` |
| `unhandled` | Booléen (`true` n'affiche que les problèmes non acquittés et hors maintenance) | `false` |
| `limit` | Entier de `1` à `500` | `8` |

### `multi_perfdata` — Mesures comparées

Trace jusqu'à 16 cibles via `POST /api/v1/perfdata/batch`, en regroupant les séries par unité pour éviter de mélanger des échelles incompatibles :

| Clé | Valeurs | Par défaut |
| --- | --- | --- |
| `display` | `numbers` (dernières valeurs), `lines` (dernières valeurs + sparklines), `chart` (courbe complète multi-séries) | `chart` |
| `from` | `""` (suit la période du tableau), ou `1h`, `6h`, `24h`, `7d`, `30d` | `""` |
| `targets` | Chaînes `host/service/metric` séparées par retour à la ligne ou virgule, ou tableau d'objets `{ host, service, metric, label }` | `""` |

> [!TIP]
> Quand un nom de service contient déjà une barre oblique (par exemple `Disk /var`) et que vous omettez le nom de métrique, terminez la ligne par une barre oblique finale : `db-01/Disk /var/`. Sinon le dernier segment après `/` est interprété comme le nom de la métrique.

### `events` — Flux d'événements en direct

| Clé | Valeurs | Par défaut |
| --- | --- | --- |
| `kind` | `""` (tous), `problem`, `state_change`, `notification` | `""` |
| `state` | Filtre d'état optionnel (`DOWN`, `CRITICAL`, `WARNING`, `UNKNOWN`, `OK`, `UP`) | `""` |
| `q` | Recherche texte optionnelle sur hôte, service et message | `""` |
| `unhandled` | Booléen | `false` |
| `limit` | Entier de `1` à `500` | `10` |

### `sla_summary` — Respect des SLA

Sur les fenêtres SLA en cours, l'élément *Respect des SLA* (`SLASummaryWidget`) affiche un bandeau d'alerte dès qu'une cible est en état `exhausted`, `fast_burn` ou `slow_burn`, place les SLO en consommation en haut de liste et affiche des badges compacts *Épuisé* / *Consommation rapide* / *Consommation lente* accompagnés de la prévision *Épuisement dans …*.

| Clé | Valeurs | Par défaut |
| --- | --- | --- |
| `window` | `""` (`fushinban_sla_window` de chaque objet), ou `24h`, `7d`, `30d`, `90d` | `""` |
| `limit` | Entier de `1` à `500` | `4` |

### `markdown_note` — Fiche de consignes

| Clé | Valeurs | Par défaut |
| --- | --- | --- |
| `text` | Texte brut où `# ` commence un titre, `- ` un élément de liste, et les adresses `http://` ou `https://` deviennent des liens cliquables | `""` |

## Surcharges par lecteur dans l'URL

Chaque lecteur peut restreindre un tableau partagé à un realm, un groupe d'hôtes ou une période depuis la barre haute sans rien enregistrer ni modifier pour les autres. Ces choix passent par l'URL :

- `?scope=...` : paires de sélection encodées, par exemple `?scope=realm%3DEurope%26hostgroup%3Dweb-servers`.
- `?range=...` : une valeur parmi `1h`, `6h`, `24h`, `7d`, `30d`.

Cliquez sur *Revenir à ses réglages* pour effacer les surcharges temporaires. Les éléments portant leur propre `widget.scope`, ainsi que les cibles `multi_perfdata` et `sla_summary`, conservent les objets choisis pour le tableau.

## Recettes JSON prêtes à coller

Collez n'importe laquelle de ces mises en page dans *Modifier* → *En texte* → *Appliquer*, ou envoyez-la dans le champ `layout` de `POST /api/v1/views`.

### 1. Mur de supervision NOC

```json
{
  "version": 2,
  "scope": {},
  "range": "6h",
  "widgets": [
    { "id": "w-1", "type": "status", "title": "", "width": 12, "height": 0, "config": { "detail": "number" } },
    { "id": "w-2", "type": "problems", "title": "", "width": 7, "height": 6, "config": { "group_by": "symptom", "unhandled": true, "limit": 12 } },
    { "id": "w-3", "type": "status", "title": "", "width": 5, "height": 6, "config": { "detail": "tiles", "level": "realm", "limit": 12 } },
    { "id": "w-4", "type": "status", "title": "", "width": 12, "height": 0, "config": { "detail": "mosaic", "level": "host", "limit": 500 } }
  ]
}
```

### 2. Tableau d'astreinte

```json
{
  "version": 2,
  "scope": {},
  "range": "6h",
  "widgets": [
    { "id": "w-1", "type": "status", "title": "", "width": 8, "height": 0, "config": { "detail": "number", "figures": ["unhandled", "hosts_down", "services_trouble"] } },
    { "id": "w-2", "type": "markdown_note", "title": "On-call links", "width": 4, "height": 0, "config": { "text": "# Incident bridge\n- Runbook: https://wiki.example.com/oncall\n- Escalation: #ops-escalation" } },
    { "id": "w-3", "type": "problems", "title": "", "width": 12, "height": 0, "config": { "group_by": "symptom", "unhandled": true, "limit": 20 } },
    { "id": "w-4", "type": "status", "title": "", "width": 6, "height": 5, "config": { "detail": "table", "level": "host", "show": "unhandled", "limit": 20 } },
    { "id": "w-5", "type": "events", "title": "", "width": 6, "height": 5, "config": { "kind": "state_change", "limit": 20 } }
  ]
}
```

### 3. Portail d'équipe ou de realm

```json
{
  "version": 2,
  "scope": { "realm": "Europe" },
  "range": "24h",
  "widgets": [
    { "id": "w-1", "type": "status", "title": "", "width": 12, "height": 0, "config": { "detail": "bar", "level": "auto" } },
    { "id": "w-2", "type": "status", "title": "", "width": 6, "height": 5, "config": { "detail": "mosaic", "level": "host", "limit": 500 } },
    { "id": "w-3", "type": "problems", "title": "", "width": 6, "height": 5, "config": { "group_by": "symptom", "limit": 10 } },
    { "id": "w-4", "type": "status", "title": "", "width": 6, "height": 5, "config": { "detail": "table", "level": "check", "limit": 15 } },
    { "id": "w-5", "type": "multi_perfdata", "title": "Web latency", "width": 6, "height": 5, "config": { "display": "chart", "from": "", "targets": "web-01/HTTP Latency/http_ms\nweb-02/HTTP Latency/http_ms" } }
  ]
}
```

### 4. Tableau SLA et performance

```json
{
  "version": 2,
  "scope": {},
  "range": "7d",
  "widgets": [
    { "id": "w-1", "type": "sla_summary", "title": "", "width": 6, "height": 5, "config": { "window": "30d", "limit": 8 } },
    { "id": "w-2", "type": "multi_perfdata", "title": "Database & Cache", "width": 6, "height": 5, "config": { "display": "lines", "from": "24h", "targets": "db-primary/PostgreSQL Connections/connections\ndb-replica/Replication Lag/lag_ms\ncache-01/Redis Hit Ratio/evictions" } },
    { "id": "w-3", "type": "multi_perfdata", "title": "Frontend latency (7d)", "width": 12, "height": 5, "config": { "display": "chart", "from": "7d", "targets": "web-01/HTTP Latency/http_ms\nweb-02/HTTP Latency/http_ms" } }
  ]
}
```

## Partage, droits et RBAC

Ouvrez *Nom et partage* sur un tableau dont vous êtes propriétaire (ou éditeur) pour régler sa visibilité. Pour le partage par groupe, le sélecteur à puces *Groupes de contacts* propose les groupes configurés et permet d'en choisir ou d'en saisir un puis d'appuyer sur `Enter` pour l'ajouter sous forme de puce retirable :

| Champ | Valeurs | Règle |
| --- | --- | --- |
| `share_scope` | `private`, `groups`, `all` | Tout utilisateur peut créer un tableau `private` ou le partager avec ses groupes de contacts (`groups`) ; seul `admin` peut choisir `all` |
| `share_groups` | Liste de groupes de contacts | Obligatoire lorsque `share_scope` vaut `groups` |
| `share_access` | `view`, `edit` | Accorde la lecture seule ou l'édition collaborative de la mise en page |
| `default_for_team` | Booléen | Ouvre ce tableau en premier sur *Tableaux de bord* (le défaut d'un groupe prime sur le défaut global) |

> [!NOTE]
> Partager un tableau de bord n'élargit jamais les droits de supervision. Chaque élément interroge le Broker sous le périmètre `contact_name` du lecteur connecté : un compte restreint ne voit que ses propres hôtes et services.

## Automatiser les tableaux de bord avec `/api/v1/views`

Gérez vos tableaux de bord en code depuis un pipeline CI/CD ou un script GitOps avec `GET`, `POST`, `PUT` et `DELETE` sur `/api/v1/views` :

```bash
# S'authentifier
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "fushinban-admin"}' | jq -r .token)

# Lister les tableaux de bord
curl -s -H "Authorization: Bearer $TOKEN" "http://localhost:8090/api/v1/views?kind=portal"

# Créer un tableau partagé pour une équipe
VIEW_ID=$(curl -s -X POST http://localhost:8090/api/v1/views \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "name": "Europe NOC",
    "description": "Primary Europe wallboard",
    "kind": "portal",
    "team": "sre-eu",
    "share_scope": "groups",
    "share_groups": ["ops-eu"],
    "share_access": "view",
    "default_for_team": true,
    "layout": {
      "version": 2,
      "scope": { "realm": "Europe" },
      "range": "6h",
      "widgets": [
        { "id": "w-1", "type": "status", "title": "", "width": 12, "height": 0, "config": { "detail": "number" } },
        { "id": "w-2", "type": "problems", "title": "", "width": 12, "height": 0, "config": { "group_by": "symptom", "unhandled": true, "limit": 10 } }
      ]
    }
  }' | jq -r .id)

# Mettre à jour sa description ou sa mise en page
curl -s -X PUT "http://localhost:8090/api/v1/views/$VIEW_ID" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"description": "Updated Europe wallboard"}'

# Le supprimer
curl -s -X DELETE -H "Authorization: Bearer $TOKEN" "http://localhost:8090/api/v1/views/$VIEW_ID"
```
