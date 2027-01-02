# Haute disponibilité

Les contrôles continuent quand un serveur s'arrête, et une alerte n'est jamais envoyée deux fois. Cette page dit ce qui se passe pour chaque panne, et comment en être averti.

## Choisir son installation

| Installation | Survit à | Convient pour |
| --- | --- | --- |
| Un seul `all-in-one` | Une panne de la base | Un serveur unique, un site que vous pouvez relancer à la main |
| Des rôles séparés, avec des réserves | La perte de n'importe quel démon | Une production sans interruption |

> [!CAUTION]
> Lancez **un seul `all-in-one` par base de données**. Deux enverraient chacun les alertes. Pour partager la charge ou survivre à la perte d'un serveur, utilisez les rôles séparés.

La fiabilité de la [base de données](./storage.md#choisir-la-base) dépend de vous, avec un réplica synchrone ou un service géré. SQLite ne convient qu'à `all-in-one`.

## Quand un élément s'arrête

| Ce qui s'arrête | Contrôles | Alertes | Console web |
| --- | --- | --- | --- |
| La base, avec `all-in-one` | Continuent | Envoyées tout de suite, et notées sur le disque local | Indisponible, puis rattrape son retard |
| La base, avec des rôles séparés | Continuent | Retenues jusqu'à son retour, car un autre Scheduler pourrait aussi les envoyer | Indisponible, puis rattrape son retard |
| L'Arbiter | Continuent avec la dernière configuration | Envoyées. Aucun Scheduler n'est remplacé avant le retour d'un Arbiter | Fonctionne, sans modification de la configuration |
| Un Scheduler | Ses hôtes passent à la réserve, ou aux autres Schedulers | Le repreneur envoie celles qui n'étaient pas parties | Fonctionne |
| Un Poller, un Reactionner ou un Broker | Les autres prennent le relais | Les autres prennent le relais | Fonctionne, sur un autre Broker |

Pendant l'arrêt de la base, les Schedulers gardent les résultats en mémoire. La durée dépend de leur serveur : voyez [quand la base s'arrête](./scaling.md#quand-la-base-sarrête).

Des tests automatiques arrêtent chaque élément, avec une vraie base, et vérifient qu'aucune alerte n'est envoyée deux fois.

### Les alertes non confirmées

Parfois, personne ne peut dire si une alerte est partie, par exemple quand un serveur s'arrête pendant l'envoi. Fushinban la signale comme **non confirmée** au lieu de la renvoyer. Demandez au destinataire avant de l'envoyer à la main.

### Le dossier d'état

`all-in-one` note les alertes envoyées pendant une panne de la base dans `FUSHINBAN_STATE_DIR` (par défaut `.fushinban`, dans le dossier de configuration). Gardez-le sur un disque permanent et ne le supprimez jamais : après un redémarrage, c'est le seul moyen de savoir quelles alertes sont parties.

## Monter un cluster

1. Préparez une [base de données](./storage.md#choisir-la-base) que chaque Arbiter, Scheduler et Broker peut joindre. Un Scheduler refuse de démarrer sans `FUSHINBAN_DATABASE_URL`.
2. Donnez à tous les démons le même `FUSHINBAN_RPC_TOKEN`, et activez le [TLS mutuel](./security.md#entre-les-démons) si le réseau n'est pas à vous seul.
3. Décrivez les démons dans la configuration :

```cfg
define arbiter {
    arbiter_name arbiter-1
    address      arbiter-1.internal
    port         7770
}

define arbiter {
    arbiter_name arbiter-spare
    address      arbiter-2.internal
    port         7770
    spare        1
}

define scheduler {
    scheduler_name scheduler-1
    address        scheduler-1.internal
    port           7768
    realm          All
}

define scheduler {
    scheduler_name scheduler-spare
    address        scheduler-2.internal
    port           7768
    realm          All
    spare          1
}

define poller {
    poller_name poller-1
    address     poller-1.internal
    port        7771
    realm       All
}
```

4. Ajoutez de la même façon un `define reactionner`, un `define receiver` et un `define broker`.
5. Démarrez chaque démon avec son nom, et le second Arbiter avec `--spare` :

```bash
fushinban arbiter --name arbiter-spare --spare --config-dir /etc/fushinban --advertise arbiter-2.internal
fushinban scheduler --name scheduler-1 --advertise scheduler-1.internal
fushinban broker --name broker-1 --arbiter-urls http://arbiter-1.internal:7770,http://arbiter-2.internal:7770
```

Le chart Helm et `docker compose --profile cluster` font tout cela pour vous. Voyez [installer](./install.md).

| Rôle | Port |
| --- | --- |
| `scheduler` | 7768 |
| `reactionner` | 7769 |
| `arbiter` | 7770 |
| `poller` | 7771 |
| `broker` | 7772, et 8090 pour l'API |
| `receiver` | 7773 |

## Comment se passe une bascule

<!-- diagram:failover -->

- Les Arbiters élisent un chef dans la base. Chaque changement de propriétaire reçoit un numéro plus grand, vérifié à chaque écriture : un ancien propriétaire qui se réveille ne peut plus rien changer.
- Un Arbiter à qui manquent trois battements d'un Scheduler, espacés de 3 secondes, lui demande d'abord de s'arrêter, puis donne ses hôtes à la réserve.
- Le nouveau Scheduler lit les états, acquittements, maintenances et commentaires dans la base avant de commencer.
- Un seul Broker à la fois enregistre les résultats d'un Scheduler. Un autre prend le relais s'il s'arrête.
- Un seul Broker à la fois détient le bail `broker-recurring-downtime-materializer` pour matérialiser les maintenances récurrentes actives (`/api/v1/recurring-downtimes`, validées contre le plafond de 5 000 cibles à l'enregistrement) 48 heures à l'avance toutes les 60 secondes (et immédiatement lors d'une création ou modification) avec des identifiants d'occurrence déterministes `rec:`, si bien qu'une bascule de Broker ne duplique ni ne recrée jamais une fenêtre annulée. Modifier, mettre en pause ou supprimer une maintenance récurrente annule automatiquement ses fenêtres futures matérialisées qui ne sont plus planifiées.
- Un Scheduler inscrit une alerte dans la base avant de la confier, et seul le propriétaire de l'hôte peut le faire.

La page *Topologie et graphe* de la Console web et `GET /api/v1/topology` montrent qui est actif. Tous les démons doivent avoir le même `config_hash`. Lorsqu'un satellite dérive ou échoue à se synchroniser, *Topologie et graphe* signale `DRIFT`, *essai sync* (`needs_config_streak`) et *Dernière erreur de diffusion de configuration :* (`last_push_error`), et les administrateurs peuvent cliquer sur *Resynchroniser* (`POST /api/v1/topology/daemons/{name}/resync`) pour contourner les délais de backoff de l'Arbiter et diffuser immédiatement la configuration active.

## Faites l'essai

Arrêtez un Scheduler, puis regardez la page *Topologie et graphe* : la réserve doit devenir active en une dizaine de secondes. Faites-le avant d'en avoir besoin.

```bash
docker compose --profile cluster stop scheduler-1
docker compose --profile cluster start scheduler-1
```

## Surveiller Fushinban

Autre chose doit vous avertir si Fushinban lui-même s'arrête. Chaque démon sert `/metrics` sur son propre port, même quand la base est en panne, à qui possède le `FUSHINBAN_METRICS_TOKEN`.

| Métrique | Alertez quand |
| --- | --- |
| `fushinban_ingest_lag_seconds` | Elle reste au-dessus de 60 : la Console web montre des données anciennes |
| `fushinban_alerts_held` | Elle n'est pas à 0 : des alertes attendent la base |
| `fushinban_alerts_unconfirmed_total` | Elle augmente : quelqu'un n'a peut-être pas été prévenu |
| `fushinban_database_up` | Elle est à 0 |
| `fushinban_daemons_healthy` | Elle est sous `fushinban_daemons_total` |
| `fushinban_events_emitted_total` | Elle augmente plus vite que `fushinban_events_stored_total` : [des mesures se perdent](./scaling.md#limites-connues) |
| `fushinban_check_exec_p95_ms`, `fushinban_check_exec_p95_5m_ms` | Le p95 d'exécution 1 min / 5 min d'un Poller reste au-dessus de `1000` ms (ou dépasse `5000` ms) : plugins lents ou bloqués |
| `fushinban_check_timeouts_1m` | Des dépassements de délai de contrôle sur la dernière minute dépassent `0` (également agrégé sur `/metrics` de l'API en `fushinban_daemon_timeouts_1m`) |
| `fushinban_poller_max_slots` | `fushinban_checks_running` dépasse durablement 75–90 % de `fushinban_poller_max_slots` : ajoutez des Pollers ou relevez `--max-plugins` |
| `fushinban_check_latency_p95_ms`, `fushinban_check_latency_p95_5m_ms` | Le p95 de retard d'ordonnancement 1 min / 5 min d'un Scheduler reste au-dessus de `1000` ms : la file de contrôles sature |
| `fushinban_overdue_checks` | Les contrôles actifs en file ayant dépassé leur échéance restent au-dessus de `0` (également agrégé sur `/metrics` de l'API en `fushinban_daemon_overdue_checks`) |

`/healthz` et `/readyz` répondent `200` quand un démon est vivant et prêt. Une Console web en retard reste prête : des données anciennes valent mieux que rien.

Avec Helm, mettez `serviceMonitor.enabled=true` et `serviceMonitor.daemons.enabled=true`.

## Mettre une personne en silence, pas un hôte

Une maintenance de contact arrête les alertes d'une seule personne, en congé par exemple, sans faire taire les hôtes pour les autres. Planifiez-la dans la Console web, ou avec `POST /api/v1/commands/contact-downtime`.

## Sites distants et DMZ (satellites passifs)

Pour superviser un réseau isolé ou une DMZ sans ouvrir de port entrant depuis le centre, ajoutez `passive 1` sur le Poller ou le Reactionner et démarrez le satellite avec `--passive`, `--arbiter-url` et (pour un Poller) `--spool-dir` :

```bash
fushinban poller --name poller-dmz --realm DMZ --passive --listen none \
  --arbiter-url https://arbiter-1.internal:7770 --spool-dir /var/lib/fushinban/spool
```

Le satellite n'ouvre que des connexions sortantes HTTPS/mTLS pour récupérer sa configuration et son travail. En cas de coupure réseau, le Poller enregistre localement les résultats qu'il n'a pas pu envoyer et les rejoue dans l'ordre au retour du lien. Le Scheduler garde alors leurs données de performance, à l'heure du contrôle. Il ignore l'état d'un résultat arrivé trop tard, car ce contrôle a déjà été redemandé : une panne terminée ne déclenche pas d'alerte. Pendant la coupure, le Poller ne reçoit pas de nouveau contrôle, donc ces données ne couvrent que les contrôles déjà en cours ; `fushinban_rpc_bytes_sent_total`, `fushinban_rpc_bytes_received_total` et `fushinban_spool_pending_results` exposent le trafic et la file locale sur `/metrics`.
