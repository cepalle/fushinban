# Étendre

Corrigez des résultats avec des triggers, regroupez vos contrôles, découvrez un réseau, et choisissez comment les alertes sont envoyées.

## Triggers

Un trigger modifie un résultat avant que Fushinban décide de l'état. Il remplace les triggers Python de Shinken par des conditions simples, incapables d'exécuter du code.

```cfg
define fushinban_trigger {
    trigger_name slow-is-serious
    condition    metric("time") > 300 && state != "OK"
    action       set_business_impact
    value        5
}

define fushinban_trigger {
    trigger_name mark-timeouts
    condition    exit_code == 2 && contains(lower(output), "timeout")
    action       set_output
    value        $OUTPUT$ [network]
}
```

Attachez-les à un hôte ou à un service avec `fushinban_triggers slow-is-serious,mark-timeouts`. Ils s'exécutent dans cet ordre, et chacun voit les changements du précédent.

| Élément | Valeurs |
| --- | --- |
| Textes | `state`, `output`, `host`, `service` |
| Nombres | `exit_code`, `business_impact`, `metric("name")` |
| Fonctions | `contains(a, b)`, `lower(text)`, `upper(text)`, `abs(number)` |
| Comparaisons | `==`, `!=`, `<`, `<=`, `>`, `>=`, et `=~` ou `!~` avec une expression régulière |
| Combinaisons | `&&`, `\|\|`, `!` et les parenthèses |
| Actions | `set_exit_code`, `set_output`, `add_metric` (son nom dans `target`), `set_business_impact` |

Le champ est à gauche, la valeur fixe à droite. Une comparaison sur une mesure que le contrôle n'a pas renvoyée est fausse. Dans l'onglet *Objets compilés* de la Console web, les triggers apparaissent sous *Déclencheurs*.

## Packs de surveillance

Un pack contient des commandes, des modèles et des services prêts pour une technologie.

| Pack | Ce qu'il surveille |
| --- | --- |
| `linux` | Disponibilité, SSH, processeur, mémoire et disques par NRPE |
| `windows` | Processeur, mémoire, disques, services et redémarrages, par WinRM ou NSClient++ |
| `vmware` | Hôtes ESXi, banques de données, machines virtuelles, instantanés et alarmes |
| `http` | État et délai d'un site, expiration de son certificat |
| `postgresql` | Disponibilité, connexions, retard de réplication, transactions longues |
| `mysql` | Disponibilité, connexions, retard de réplication, transactions longues, Galera |
| `redis` | Délai, connexions, mémoire, sauvegarde sur disque |
| `kubernetes` | Santé du serveur d'API, expiration de son certificat |
| `snmp-network` | Durée de marche, interfaces et processeur des équipements réseau |
| `cloud-aws` | Compte, EC2, RDS, S3 et CloudWatch |
| `cloud-gcp` | Incidents, Compute Engine, Cloud SQL, Cloud Storage et métriques |
| `cloud-ovh` | Incidents, Public Cloud, serveurs dédiés, VPS et domaines |
| `cloud-azure` | Santé des ressources, machines virtuelles, AKS et métriques |
| `cloud-scaleway` | Incidents, Instances, bases de données et Kapsule |
| `cloud-cloudflare` | Incidents, jeton, zones et pools Load Balancer |

```bash
fushinban packs list
fushinban packs info postgresql
fushinban packs install postgresql --config-dir /etc/fushinban
fushinban packs uninstall postgresql --config-dir /etc/fushinban
```

Utilisez ensuite le modèle du pack sur vos hôtes :

```cfg
define host {
    use       pack-postgresql-host
    host_name db-01
    address   10.10.1.30
}
```

Une installation qui casserait la configuration est annulée. Les packs s'installent aussi depuis la page *Packs de supervision* de la Console web, qui affiche les badges de composition `.cfg`, filtre par *Installé* / *Disponible*, montre les différences par rapport à `packs/pack-<name>.cfg` avant toute réinstallation et propose des liens directs vers *Configuration* ou *Découverte*.

### Écrire votre propre pack

Un pack est un dossier avec un `pack.json`, un `commands.cfg` et un `templates.cfg`, et si besoin un `triggers.cfg` et un `discovery.cfg` :

```json
{
  "name": "my-service",
  "version": "1.0.0",
  "description": "Checks of MyService.",
  "category": "application",
  "tags": ["my-service", "http"]
}
```

- Commencez chaque nom d'objet par `pack-my-service-`, pour que deux packs ne se gênent jamais.
- Donnez une valeur par défaut à chaque macro `$_HOST...$` dans le modèle d'hôte.
- Placez le dossier dans celui que désigne `--packs-dir`, ou `FUSHINBAN_PACKS_DIR`. `fushinban packs list --packs-dir <directory>` doit l'afficher.

## Découverte

Fushinban analyse un réseau et propose une configuration pour ce qui répond :

```bash
fushinban discover --targets 10.0.0.0/24 --allowed-cidrs 10.0.0.0/8 \
  --ports 22,80,443,5432 --config-dir /etc/fushinban
```

Les adresses privées sont refusées tant que `--allowed-cidrs` ne les cite pas.

Une analyse couvre 256 adresses au plus. La page *Découverte* de la Console web organise le flux en quatre onglets synchronisés dans l'URL (*Analyse réseau*, *Sources planifiées*, *Analyseur d’hôte* et *Règles et import JSON*) pour les administrateurs sur les réseaux listés dans `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS`, avec *Profils de ports :* TCP, cases de sélection par hôte, *Voir les différences* et *Préparer en brouillon*.

Des règles décident quel modèle va à quelle machine :

```cfg
define discoveryrule {
    discoveryrule_name         web-servers
    fushinban_matches_ports    80,443
    fushinban_matches_banner   nginx|apache
    fushinban_matches_labels   env=prod
    fushinban_matches_folder   Production/Web
    fushinban_host_pattern     web-*
    fushinban_host_template    pack-http-host
    fushinban_add_host_groups  web-servers
    realm                      All
}
```

Une règle s'applique quand un des ports est ouvert et que le texte correspond au titre de la page ou à l'en-tête `Server`.

### Sources planifiées et analyseur d'hôte

Déclarez des collecteurs d'inventaire planifiés avec `define fushinban_source` (`vmware`, `aws`, `azure`, `gcp`, `ovh`, `scaleway`, `kubernetes`, `csv`, `http_json`, `network`, ou `ldap` uniquement pour l'inventaire) :

```cfg
define fushinban_source {
    source_name     vcenter-prod
    source_type     vmware
    address         https://vcenter.internal
    credentials_env VCENTER_CREDS
    interval        15m
    output_file     sources/vcenter-prod.cfg
    realm           All
}
```

Les collecteurs associent les actifs par identité stable, appliquent les règles de découverte, créent des brouillons de configuration dans la Console web et signalent les hôtes disparus sans jamais les supprimer automatiquement.

- Une source ne modifie que ses propres objets : ceux qui portent sa variable `_FUSHINBAN_SOURCE`, ou qui sont dans son fichier `output_file` sans autre `_FUSHINBAN_SOURCE`. Un hôte déjà écrit ailleurs reste tel quel.
- Une source a un seul brouillon ouvert à la fois. Une nouvelle proposition remplace la précédente, sauf si quelqu'un l'a modifiée ou soumise. Un brouillon dont le fichier a changé entre-temps est refusé au moment de l'appliquer.
- Les services de `fushinban_add_services` sont proposés avec le nouvel hôte, pas pour un hôte déjà connu.
- Une réponse incomplète ou illisible est une erreur, jamais un inventaire vide : aucun hôte n'est alors signalé comme disparu.
- Les adresses privées sont refusées tant qu'elles ne sont pas dans `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS`. Donnez cette variable au `broker`, ou à `all-in-one`.

Utilisez *Analyse d'un hôte* (`POST /api/v1/discovery/host-analyze`) pour inspecter un serveur via SNMPv2c ou WinRM et proposer disques, services et packs.

> [!NOTE]
> Les réseaux privés (RFC 1918 et boucle locale) sont bloqués par défaut pour la découverte, les sources planifiées et les notifications. Autorisez explicitement vos plages internes avec `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` et `FUSHINBAN_NOTIFIER_ALLOWED_CIDRS`.

## Notifications

| Commande | Ce qu'elle fait |
| --- | --- |
| `builtin://notify_smtp` | Envoie un e-mail : `-t` destinataire, `-s` sujet, `--html`, et `-H`, `-p`, `-f`, `-u`, `-P`, `-A`, `--tls-mode` pour passer par un autre serveur |
| `builtin://notify_webhook` | Envoie du JSON à une adresse : `--url`, `--header`, `--secret` pour le signer |
| `builtin://notify_log` | Écrit dans le journal, pour les tests |

```cfg
define command {
    command_name notify-mail
    command_line builtin://notify_smtp -t $CONTACTEMAIL$ -s "$NOTIFICATIONTYPE$ $HOSTNAME$" --html
}

define command {
    command_name notify-chat
    command_line builtin://notify_webhook --url https://chat.example.com/hooks/monitoring --header "X-Team: ops"
}
```

Indiquez le serveur de messagerie dans l'environnement du `reactionner`, ou de `all-in-one` : `FUSHINBAN_SMTP_HOST`, `FUSHINBAN_SMTP_PORT`, `FUSHINBAN_SMTP_FROM`, `FUSHINBAN_SMTP_USER`, `FUSHINBAN_SMTP_PASSWORD`, et `FUSHINBAN_SMTP_TLS_MODE` (`opportunistic`, `require` ou `implicit`).

Les adresses privées sont refusées par défaut. Listez vos serveurs internes dans `FUSHINBAN_NOTIFIER_ALLOWED_CIDRS`.

### Votre propre script de notification

Il suit les mêmes règles que [vos propres plugins](./checks.md#vos-propres-plugins), sur le `reactionner`. Son code de sortie compte :

| Code de sortie | Sens |
| --- | --- |
| `0` | L'alerte est partie |
| `75` | Il est certain que rien n'est parti : Fushinban réessaie plus tard |
| Tout autre code, ou un délai dépassé | L'alerte est peut-être partie. Elle est signalée comme non confirmée, et n'est pas renvoyée |

## Gestionnaires d'événements

Un gestionnaire d'événements se lance quand un état change, par exemple pour redémarrer un service. Utilisez `builtin://remediate_webhook`, `builtin://remediate_log` ou un script à vous :

```cfg
define service {
    use                   generic-service
    host_name             app-01
    service_description   Queue
    check_command         check_queue
    event_handler         restart-queue
    event_handler_enabled 1
}
```
