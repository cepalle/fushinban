# Configurer

Fushinban lit les fichiers `.cfg` de Nagios et de Shinken. Si vous les connaissez, seules [la validation](#valider-avant-dappliquer) et [l'édition en direct](#modifier-un-système-en-marche) sont nouvelles.

Les exemples ci-dessous sont des extraits : les commandes, plages horaires et contacts qu'ils citent doivent exister dans votre configuration.

## Les fichiers

Tout part de `shinken.cfg` ou de `nagios.cfg`, qui liste les autres fichiers :

```cfg
$USER1$=builtin://

cfg_file=timeperiods.cfg
cfg_file=contacts.cfg
cfg_file=commands.cfg
cfg_file=templates.cfg
cfg_file=hosts.cfg
cfg_file=services.cfg
cfg_dir=packs
```

Gardez `cfg_dir=packs` : c'est là que s'installent les [packs de surveillance](./extend.md#packs-de-surveillance). Ne touchez pas au dossier `.fushinban`, et tenez-le hors du gestionnaire de versions : il appartient à Fushinban.

## Hôtes, services et modèles

Un modèle a un `name` et `register 0`. Les autres reprennent ses valeurs avec `use`.

```cfg
define host {
    name                  linux-base
    check_command         check_icmp
    check_interval        60s
    retry_interval        15s
    max_check_attempts    3
    check_period          24x7
    notification_period   24x7
    register              0
}

define host {
    use        linux-base
    host_name  app-eu-01
    address    10.10.1.21
    parents    core-router-eu
    hostgroups +web-servers
    _HTTP_PORT 8443
}
```

- Avec `use a,b`, le premier modèle l'emporte.
- `+` ajoute à la liste héritée au lieu de la remplacer. `null` annule une valeur héritée.
- Un nom qui commence par `_` est une variable à vous, lue dans les commandes avec `$_HOSTHTTP_PORT$` ou `$_SERVICEHTTP_PORT$`.
- Les durées s'écrivent `60s` ou `5m`. Écrivez toujours l'unité : un nombre seul est multiplié par `interval_length`, dont la valeur [dépend de l'origine des fichiers](./migration.md#les-intervalles) quand il est absent.
- `host_name` accepte des motifs : `web-*`, `!staging-*`.

## Un service pour beaucoup d'hôtes

Attachez un service à un groupe avec `hostgroup_name`, ou à un modèle : chaque hôte qui utilise le modèle reçoit le service. `duplicate_foreach` crée un service par entrée d'une variable. La forme de Shinken, `/$(80)$$(90)$`, et les plages comme `port [1-24]` fonctionnent aussi.

```cfg
define host {
    use       linux-base
    host_name db-01
    address   10.10.1.30
    _DISKS    / (80,90), /var (85,95)
}

define service {
    host_name           linux-base
    service_description Disk $KEY$
    check_command       check_nrpe!check_disk!$KEY$ $VALUE1$ $VALUE2$
    duplicate_foreach   _disks
    check_interval      60s
}
```

## Causes et impacts

Dites ce qui dépend de quoi, et une panne déclenche une alerte au lieu de cent :

<!-- diagram:impact-dag -->

- `parents` sur un hôte : le commutateur ou le routeur derrière lequel il se trouve.
- `define servicedependency` et `define hostdependency` : un service qui a besoin d'un autre.
- `business_impact`, de `0` (minime) à `5` (critique) : son importance. Une cause prend l'importance la plus haute de ce qu'elle casse.

Les hôtes ainsi liés sont surveillés par le même Scheduler. Voyez la [volumétrie](./scaling.md#plusieurs-schedulers) si un seul groupe contient la plupart de vos hôtes.

## Services métier

`check_command bp_rule!...` calcule un état à partir d'autres, avec `&` (et), `|` (ou), `!` (non), `N of:` et des motifs :

```cfg
define service {
    host_name           business-services
    service_description Online shop
    check_command       bp_rule!(web-01,HTTP | web-02,HTTP) & db-primary,PostgreSQL
    business_impact     5
    check_interval      15s
}
```

Une règle peut aussi être donnée à un hôte, qui est alors DOWN quand la règle n'est pas OK. À la place d'un nom, une règle accepte :

| Écriture | Désigne |
| --- | --- |
| `web*,HTTP` | Un motif |
| `g:web-servers`, `g:web-servers,HTTP` | Les hôtes d'un groupe, ou un service sur chacun d'eux |
| `*,g:databases` | Les services d'un groupe de services |
| `t:linux` | Les hôtes qui utilisent un modèle |
| `l:shop` | Les objets dont `labels` contient ce mot |
| `r:^web-[0-9]+$` | Une expression régulière |

`2 of:`, `50% of:` et `-1 of:` (tous sauf un) disent combien doivent être OK. `3,1,2 of:` donne trois nombres : combien d'OK, combien de problèmes pour WARNING, combien de CRITICAL pour CRITICAL.

```cfg
define service {
    host_name                         business-services
    service_description               Web farm
    check_command                     bp_rule!-1 of: g:web-servers,HTTP
    business_rule_smart_notifications 1
    business_rule_output_template     $STATUS$: $($FULLNAME$ is $SHORTSTATUS$ )$
}
```

Une règle ne compte un problème qu'une fois certain, après `max_check_attempts`. Elle alerte ses propres contacts, même si ceux du service en panne ont été alertés. Avec `business_rule_smart_notifications`, elle se tait tant que toutes les causes sont acquittées. Ajoutez `business_rule_downtime_as_ack` pour compter aussi les maintenances.

Dans `business_rule_output_template`, ce qui est entre `$(` et `)$` est répété pour chaque objet qui n'est pas OK.

## Services donnés par les modèles et les groupes

Un service avec `register 0` dont le `host_name` est un modèle d'hôte va à tous les hôtes qui utilisent ce modèle. `hostgroup_name` accepte `&`, `|`, `!` et les parenthèses : `linux&!test`.

Un hôte peut refuser un service, ou le modifier :

```cfg
define host {
    host_name         web-03
    use               linux,web
    hostgroups        web-servers
    service_excludes  Swap
    service_overrides HTTP,max_check_attempts 5
    service_overrides r:Disk.*,notification_period workhours
}
```

`service_includes` fait l'inverse de `service_excludes` : l'hôte ne garde que les services qu'il nomme.

## Plages horaires

```cfg
define timeperiod {
    timeperiod_name workhours
    monday          08:00-19:00
    tuesday         08:00-19:00
    wednesday       08:00-19:00
    thursday        08:00-19:00
    friday          08:00-19:00
    exclude         holidays
}

define timeperiod {
    timeperiod_name    holidays
    january 1          00:00-24:00
    monday 1 september 00:00-24:00
    2026-12-25         00:00-24:00
}
```

Les heures sont en UTC, sauf si `use_timezone` dit autre chose dans `shinken.cfg`.

## Qui est alerté, et comment

Un contact peut être joint de plusieurs façons, chacune avec ses horaires et son importance minimale :

```cfg
define notificationway {
    notificationway_name          pager-critical
    host_notification_period      24x7
    service_notification_period   24x7
    host_notification_options     d,u,r
    service_notification_options  c,r
    host_notification_commands    notify-webhook
    service_notification_commands notify-webhook
    min_business_impact           4
}

define contact {
    contact_name     oncall
    email            oncall@example.com
    notificationways email-workhours,pager-critical
}
```

Les commandes sont décrites dans [notifications](./extend.md#notifications). `serviceescalation` et `hostescalation` fonctionnent comme dans Nagios.

Pour alerter quelqu'un d'autre quand un problème dure, nommez une escalade dans l'hôte ou le service :

```cfg
define escalation {
    escalation_name         to-manager
    first_notification_time 1h
    contacts                manager
}

define service {
    host_name           web-01
    service_description HTTP
    check_command       check_http
    escalations         to-manager
}
```

Sans `notification_interval`, les rappels gardent le rythme de l'hôte ou du service.

## Maintenances planifiées

`maintenance_period` met un hôte ou un service en maintenance pendant une plage horaire, à chaque fois qu'elle revient :

```cfg
define host {
    host_name          db-primary
    maintenance_period sunday-night
}
```

Les services d'un hôte en maintenance n'envoient aucune alerte. Si vous annulez une maintenance, elle ne revient pas avant la plage suivante.

Une commande peut aussi décider, par exemple en demandant à votre outil de déploiement si une livraison est en cours :

```cfg
define service {
    host_name                  web-01
    service_description        Front
    check_command              check_http
    maintenance_checks_enabled 1
    maintenance_check_command  check_release
    maintenance_check_interval 1
}
```

| Code de sortie | Sens |
| --- | --- |
| `2` | En maintenance : la maintenance s'ouvre, ou est prolongée de trois fois `maintenance_check_interval` |
| `0` | En production : la maintenance se termine |
| Autre | En production, avec un avertissement dans le journal : une commande en panne ne coupe jamais vos alertes |

`maintenance_retry_interval` change le rythme pendant une maintenance, et `maintenance_check_period` limite les heures où la commande tourne.

Pour les fenêtres de maintenance gérées par les opérateurs sans modifier les fichiers `.cfg`, utilisez *Maintenances et commentaires* (ou l'API) afin de planifier des maintenances ponctuelles par groupe ou propagées aux hôtes enfants (`POST /api/v1/downtimes/group`) ainsi que des *Maintenances récurrentes* natives (`/api/v1/recurring-downtimes`, avec cadences `daily`, `weekly` et `monthly`, fuseaux horaires IANA sûrs face aux changements d'heure et modes `fixed`/flexible matérialisés automatiquement 48 heures à l'avance par le Broker actif sur les 6 bases de données). Voyez la [Console web](./console.md#maintenances-et-commentaires--frise-gantt-maintenances-groupées-et-récurrentes).

## Captures

`snapshot_command` lance une commande quand un objet a un problème, par exemple pour noter ce qui tournait :

```cfg
define service {
    host_name           db-primary
    service_description Load
    check_command       check_load
    snapshot_enabled    1
    snapshot_command    record-processes
    snapshot_criteria   c
    snapshot_interval   10m
}
```

Elle est relancée au plus une fois par `snapshot_interval`, seulement dans les états de `snapshot_criteria`, et pendant `snapshot_period` s'il y en a une.

## Un comportement qui change avec l'heure

Quatre sortes de modulation s'appliquent pendant une plage horaire :

```cfg
define checkmodulation {
    checkmodulation_name maintenance-check
    check_command        check_dummy!0!Maintenance
    check_period         maintenance-window
}

define resultmodulation {
    resultmodulation_name night-downgrade
    exit_codes_match      2
    exit_code_modulation  1
    modulation_period     nonworkhours
}

define businessimpactmodulation {
    business_impact_modulation_name  daytime-critical
    business_impact                  5
    modulation_period                workhours
}

define macromodulation {
    macromodulation_name night-thresholds
    modulation_period    nonworkhours
    _WARN_MS             400
    _CRIT_MS             1000
}
```

Attachez-les à un hôte ou à un service avec `checkmodulations`, `resultmodulations`, `business_impact_modulations` et `macromodulations`.

## Liens et notes pour les opérateurs

`notes`, `notes_url`, `action_url` et `icon_image` apparaissent dans la Console web. Mettez-les sur l'objet, ou dans `define hostextinfo` et `define serviceextinfo`. Seules les adresses `http://` et `https://` deviennent des liens. `action_url` peut en contenir plusieurs : `URL,ICON,TEXT|URL,ICON,TEXT`.

## Valider avant d'appliquer

```bash
fushinban check-config --config-dir /etc/fushinban
fushinban check-config -s --config-dir /etc/fushinban
```

La commande ne fait que lire les fichiers. Elle se termine par `Configuration OK — zero errors.` et le code de sortie `0`, ou liste les erreurs. Lisez aussi ses avertissements : ils citent les directives sans effet, et les groupes trop gros pour un seul Scheduler. `-s` ajoute le nombre de contrôles par minute, qui aide à [dimensionner votre installation](./scaling.md#dimensionner-votre-installation).

## Modifier un système en marche

- **Dans la Console web**, sur la page *Configuration*. Une modification est validée avant de remplacer un fichier, comparée ligne par ligne, et annulée en un clic. Si quelqu'un d'autre a changé le même fichier entre-temps, la vôtre est refusée plutôt que d'écraser la sienne.
- **Sur le disque** : modifiez les fichiers, validez-les, puis rechargez avec `systemctl reload`, un `SIGHUP`, ou `POST /api/v1/config/reload`. Sous Windows, utilisez l'API.
- **Depuis un script**, avec l'API :

| Requête | Usage |
| --- | --- |
| `POST /api/v1/config/validate` | Valider un extrait, sans rien écrire |
| `PUT /api/v1/config/file` | Remplacer un fichier, puis recharger. Envoyez l'empreinte lue dans `expected_sha256` |
| `DELETE /api/v1/config/file` | Supprimer un fichier |
| `GET /api/v1/config/revisions` | Lister les versions précédentes |
| `POST /api/v1/config/revisions/{id}/rollback` | En restaurer une |

Un fichier invalide est refusé avec le code `422`, et un fichier changé par quelqu'un d'autre avec `409` ou `412`. Rien n'est écrit dans ces deux cas.

Les fichiers changés sur le disque et dans la Console web sont fusionnés au démarrage. Si le même fichier a changé des deux côtés, la version de la Console web l'emporte et l'autre est gardée dans `.fushinban/backup` (les 20 dernières).

### Atelier de configuration sécurisé

Les onglets *Fichiers*, *Brouillons* et *Objets compilés* de *Configuration* sécurisent chaque modification avant de toucher la supervision en service :

- **Écrire | Aperçu des différences** : basculez entre l'éditeur numéroté *Écrire* et un *Aperçu des différences* colorisé en direct (avec compteurs `+N/-M`) comparant vos modifications non enregistrées au fichier enregistré.
- **Validation à blanc et sauvegarde clavier** : cliquez sur *Valider* (`POST /api/v1/config/validate`) pour vérifier la syntaxe, le nombre d'objets, les erreurs et avertissements sans rien écrire ni recharger l'Arbiter. Appuyez sur `Ctrl+S` (`Cmd+S` sur macOS) pour lancer *Enregistrer et recharger*.
- **Saut direct à la ligne en erreur** : chaque erreur de validation ou d'enregistrement portant un numéro de ligne propose un bouton *Ligne* qui repasse en mode *Écrire*, fait défiler jusqu'à la ligne fautive et la sélectionne.
- **Insertion de blocs Nagios/Shinken** : cliquez sur *Insérer un bloc* pour insérer au curseur un modèle proprement espacé (`host`, `service`, `command`, `contact`, `timeperiod`, `servicedependency` ou `bp_rule`).
- **Retour arrière confirmé avec Diff. vs actuelle** : dans l'historique des révisions, dépliez *Différences* puis basculez entre *Diff. vs précédente* et *Diff. vs actuelle* pour voir exactement l'impact d'une restauration sur le fichier en service. Cliquer sur *Revenir à cette version* ouvre une boîte de confirmation (*Confirmer le retour arrière*) détaillant la révision avant restauration et rechargement à chaud.
- **Diffs colorisés dans les brouillons** : les changements préparés dans *Brouillons* s'affichent avec en-têtes, blocs, ajouts et suppressions colorisés pour faciliter la relecture.
- **Saut vers le fichier source depuis Objets compilés** : depuis *Objets compilés*, cliquez sur *Ouvrir le fichier source* sur un hôte, service, groupe, commande, période ou contact compilé pour résoudre son origine via `GET /api/v1/config/provenance` et ouvrir directement le fichier `.cfg` à la bonne ligne dans *Fichiers*.

### Brouillons de modification et formulaires

En plus de l'édition directe des fichiers `.cfg` dans *Fichiers*, la page *Configuration* offre des parcours structurés reposant sur des **brouillons de modification** validés :

- **Formulaires d'objet** (onglet *Formulaires*) : Créez ou modifiez un `host`, un `service`, un modèle (`register 0`), un `hostgroup` ou un `contact` depuis un formulaire guidé par schéma (`GET /api/v1/config/object-schema`). Prévisualisez le diff chirurgical ligne par ligne (`POST /api/v1/config/render-block`) — commentaires et mise en forme sont conservés — puis mettez le changement en brouillon sans écrire directement en production.
- **Origine des valeurs héritées** (*Origine des valeurs héritées*) : Chargez n'importe quel hôte ou service compilé (`GET /api/v1/config/provenance`) pour voir quel modèle de la chaîne `use` fournit chaque directive effective, ou si elle est définie localement.
- **Modification groupée** (*Modification groupée*) : Mettez à jour une directive sur plusieurs hôtes à la fois dans un seul brouillon validé (`POST /api/v1/config/drafts/bulk`).
- **Cycle de validation des brouillons** (onglet *Brouillons*) : Les brouillons proviennent des *Formulaires*, du constructeur `bp_rule` des *Indicateurs métier*, d'*Analyse d'un hôte* ou des sources planifiées (`define fushinban_source`). Validez un brouillon contre la configuration active (`POST /api/v1/config/drafts/{id}/validate`). Les éditeurs délégués le soumettent à un administrateur (`POST /api/v1/config/drafts/{id}/submit`), qui relit le diff et clique sur *Approuver et appliquer* (`POST /api/v1/config/drafts/{id}/apply`) pour l'appliquer atomiquement avec verrou SHA et recharger l'Arbiter à chaud.

> [!TIP]
> Les éditeurs délégués ne voient que les objets de leur contact, ne peuvent modifier ni les modèles partagés ni les commandes globales, et soumettent leurs brouillons à l'approbation d'un administrateur avant application. Voyez [Déléguer une partie de la configuration](./security.md#déléguer-une-partie-de-la-configuration).
