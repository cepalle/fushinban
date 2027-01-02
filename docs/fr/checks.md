# Contrôles

Fushinban intègre 25 contrôles : aucun plugin à installer, aucun interpréteur à démarrer. Vos propres plugins Nagios fonctionnent aussi.

## Utiliser un contrôle

Une commande qui commence par `builtin://` lance un contrôle intégré :

```cfg
define command {
    command_name check_site
    command_line builtin://check_http -H $HOSTADDRESS$ -S -u $ARG1$ -w 1 -c 5
}

define service {
    use                 generic-service
    host_name           web-01
    service_description Home page
    check_command       check_site!/health
}
```

Les options s'écrivent avec un ou deux tirets : `-mode` et `--mode` sont identiques.

Par défaut, les contrôles refusent de sonder les adresses de bouclage. Utilisez `--allow-loopback-probes` pour surveiller la machine du Poller elle-même.

## Réseau et web

| Contrôle | Ce qu'il teste | Options principales |
| --- | --- | --- |
| `check_http` | Une page web : état, texte, délai | `-H`, `-p`, `-u` chemin, `-S` HTTPS, `-e` codes d'état, `-s` texte, `-r` ou `-R` motif, `--invert-regex`, `-j` méthode, `-P` corps, `-T` type, `-a` utilisateur et mot de passe, `-b` la même chose pour un proxy, `--header`, `-I` adresse, `--sni`, `-f` que faire d'une redirection, `--follow-redirects`, `-M` ou `--max-age`, `-N` ou `--no-body`, `-4`, `-6`, `-v` |
| `check_json` | Une valeur dans une réponse JSON | `-H`, `-p`, `-u`, `-S`, `-m` méthode, `-e`, `--header`, `--bearer`, `--path`, `--expect`, `--contains`, `-l` nom, `--time-warn`, `--time-crit` |
| `check_tcp` | Un port, et ce qu'il répond | `-H`, `-p`, `-s` envoyer, `-e` attendre, `-q` quitter, `-m` octets, `-S` TLS, `-D` jours du certificat, `-4`, `-6` |
| `check_tls` | L'expiration d'un certificat | `-H`, `-p` |
| `check_dns` | Un nom, sur le serveur de votre choix | `-H` nom, `-s` serveur, `-q` type, `-a` réponse attendue, `-A` autorité, `-t`, `-4`, `-6` |
| `check_icmp`, `check_ping` | Disponibilité, délai et pertes | `-H`, `-n` paquets, `-p` port pour passer par TCP, `--tcp-fallback`, `-t`, `-s` taille, `-i` intervalle, `-I` source, `-m` réponses minimales, `-4`, `-6` |
| `check_smtp` | Un serveur de messagerie | `-H`, `-p`, `--starttls`, `--implicit-tls`, `-A`, `-U`, `-P` connexion, `-f` expéditeur, `-C` commande, `-e` accueil, `-n`, `-D`, `--cert-warn`, `--cert-crit` |
| `check_ssh` | Un serveur SSH et sa version | `-H`, `-p`, `-e` accueil, `-r` version, `-t`, `-4`, `-6` |

`-w` et `-c` fixent les [seuils](#seuils). `-k` accepte un certificat invalide.

`check_icmp` a besoin du droit d'envoyer des paquets bruts. Sans ce droit, `--tcp-fallback` essaie les ports 80 et 443 à la place.

## Serveurs et équipements

| Contrôle | Ce qu'il teste | Options principales |
| --- | --- | --- |
| `check_nrpe` | Une commande exécutée par un agent NRPE | `-H`, `-p`, `-c` commande, `-a` arguments, `-n` sans chiffrement, `-S`, `-k`, `-2`, `-3` version du protocole |
| `check_snmp` | Une valeur lue par SNMP | `-H`, `-p`, `-P` version `1`, `2c` ou `3`, `-C` communauté, `-o` OID, `-s` texte, `--regex`, `--eregex`, `-l` nom, `-u` unité, `-r` essais, `-m` |
| `check_postgres` | Un serveur PostgreSQL | `-H`, `-p`, `-d` ou `--database`, `-U` ou `--user`, `--password`, `--sslmode`, `--mode` |
| `check_mysql` | Un serveur MySQL ou MariaDB | `-H`, `-p`, `-d` ou `--database`, `-U` ou `--user`, `--password`, `--sslmode`, `--mode`, `--metric`, `--expect` |
| `check_redis` | Un serveur Redis | `-H`, `-p`, `-S`, `-k`, `--user`, `--password`, `--mode`, `--metric`, `--expect` |
| `check_winrm` | Un serveur Windows, sans agent | `-H`, `-p`, `-U` ou `--user`, `--password`, `--auth`, `--plain`, `-k`, `--mode`, `--name`, `--exclude`, `--query`, `--metric`, `--namespace` |
| `check_vmware` | Un vCenter, ou un hôte ESXi seul | `-H`, `-p`, `-U` ou `--user`, `--password`, `-k`, `--mode`, `--name` |

SNMPv3 prend aussi `-U` ou `--username`, `-L` pour le niveau (`noAuthNoPriv`, `authNoPriv` ou `authPriv`), `-a` et `-A` pour l'authentification, `-x` et `-X` pour le chiffrement, et `-E` et `-n` pour le contexte.

### Bases de données

`check_postgres --mode` et `check_mysql --mode` valent `ping`, `connections`, `replication-lag`, `database-size` ou `tx-age`. `check_mysql --mode status` lit aussi une ligne de `SHOW GLOBAL STATUS`, nommée par `--metric`. `check_redis --mode` vaut `ping` ou `info`.

Tous se connectent directement, sans agent. Créez un utilisateur pour la surveillance, et donnez-lui les droits ci-dessous : sans eux, les transactions longues des autres utilisateurs sont invisibles, et `tx-age` répond UNKNOWN.

PostgreSQL :

```sql
CREATE ROLE fushinban LOGIN PASSWORD '...';
GRANT pg_monitor TO fushinban;
```

MySQL et MariaDB :

```sql
CREATE USER fushinban IDENTIFIED BY '...';
GRANT PROCESS, REPLICATION CLIENT ON *.* TO fushinban;
```

### Windows

`check_winrm` lit les données de gestion de Windows par son service d'administration à distance, WinRM. Ses modes :

| Valeur de `--mode` | Ce qu'il teste |
| --- | --- |
| `cpu` | La charge du processeur |
| `memory` | La mémoire utilisée |
| `disk` | Chaque disque local, ou ceux de `--name` |
| `services` | Les services de `--name` doivent tourner. Sans cette option, aucun service automatique ne doit s'être arrêté sur une erreur |
| `uptime` | Le temps depuis le dernier démarrage : `-w 600:` prévient après un redémarrage |
| `query` | Votre requête WQL dans `--query` : le nombre de résultats, ou la propriété de `--metric` |

`--exclude` ignore des disques ou des services. Sur le serveur, ouvrez WinRM en HTTPS, et donnez à l'utilisateur le droit de lire :

```powershell
winrm quickconfig -transport:https
Add-LocalGroupMember -Group "Remote Management Users" -Member fushinban
```

Windows demande aussi un droit sur les données elles-mêmes : dans `wmimgmt.msc`, donnez à cet utilisateur « Activer le compte » et « Appel à distance autorisé » sur `Root\CIMV2`. La liste des services n'est complète que pour un administrateur.

La connexion utilise NTLM. `--auth basic` envoie le mot de passe lui-même : ne l'utilisez qu'en HTTPS. Windows refuse `--plain`, c'est-à-dire HTTP, sauf si vous autorisez les messages non chiffrés.

Avec NSClient++ sur le serveur, utilisez plutôt `check_nrpe`.

### VMware

`check_vmware` lit l'API de vSphere, sur un vCenter ou sur un hôte ESXi seul. Ses modes :

| Valeur de `--mode` | Ce qu'il teste |
| --- | --- |
| `host` | Chaque hôte ESXi est connecté, hors maintenance, et en bonne santé |
| `cpu`, `memory` | Ce que chaque hôte ESXi utilise |
| `datastore` | Le remplissage de chaque banque de données |
| `vm` | Le signal de vie des machines virtuelles. Celles nommées par `--name` doivent aussi être allumées |
| `snapshots` | L'âge des instantanés |
| `alarms` | Les alarmes de vSphere que personne n'a acquittées |

`--name` limite le contrôle aux objets de ce nom, et accepte `*` et `?`. Le rôle en lecture seule sur tout l'inventaire suffit à l'utilisateur.

## Cloud

| Contrôle | Valeurs de `--mode` |
| --- | --- |
| `check_aws` | `sts`, `ec2`, `rds`, `cloudwatch`, `s3` |
| `check_gcp` | `status`, `api`, `monitoring`, `gce`, `cloudsql`, `gcs` |
| `check_ovh` | `status`, `api`, `me`, `instance`, `dbaas`, `kube`, `dedicated`, `vps`, `domain` |
| `check_azure` | `api`, `resource-health`, `vm`, `monitor`, `aks` |
| `check_scaleway` | `status`, `api`, `instance`, `rdb`, `kapsule` |
| `check_cloudflare` | `status`, `api`, `token`, `zone`, `pool` |
| `check_statuspage` | Aucune : `-u` est l'adresse d'une page d'état, et `--component` la filtre |

Deux modes n'ont besoin d'aucun compte : `status` donne les incidents publiés par le fournisseur, et `api` dit si son API répond. Les autres lisent vos ressources.

Les [packs](./extend.md#packs-de-surveillance) `cloud-aws`, `cloud-gcp` et les autres contiennent des services tout prêts. `fushinban packs info cloud-aws` les liste.

### Ce qu'il faut nommer

Chaque mode a besoin du nom de ce qu'il lit :

| Contrôle | Nécessaire, selon le mode | Autres options |
| --- | --- | --- |
| `check_aws` | `ec2` : `--instance-id`. `rds` : `--db-instance`. `s3` : `--bucket`. `cloudwatch` : `--metric` | `--region`, `--key` objet, `--namespace`, `--dimension` sous la forme `Name=Value`, `--stat`, `--period`, `--window` |
| `check_gcp` | `gce` : `--project`, `--zone`, `--instance`. `cloudsql` : `--project`, `--instance`. `gcs` : `--bucket`. `monitoring` : `--project`, `--metric-type` | `--object`, `--filter`, `--window`. Pour `status` : `--product`, `--region` |
| `check_ovh` | `instance` : `--project`, `--instance-id`. `dbaas` : `--project`, `--service-id`. `kube` : `--project`, `--cluster-id`. `dedicated` : `--server`. `vps` : `--vps`. `domain` : `--domain` | `--endpoint` (`ovh-eu`, `ovh-ca` ou `ovh-us`), `--engine`. Pour `status` : `--page`, `--component` |
| `check_azure` | `resource-health` : `--resource-id`. `monitor` : `--resource-id`, `--metric`. `vm` : `--resource-group`, `--vm`. `aks` : `--resource-group`, `--cluster` | `--aggregation`, `--timespan` |
| `check_scaleway` | `instance`, `rdb` : `--instance-id`. `kapsule` : `--cluster-id` | `--zone`, `--region`. Pour `status` : `--component` |
| `check_cloudflare` | `zone` : `--zone-id`. `pool` : `--account-id`, `--pool-id` | Pour `token` : `--account-id`. Pour `status` : `--component` |

### Identifiants

Mettez-les dans l'environnement du `poller`, ou de `all-in-one`. Donnez des droits de lecture seule : les contrôles ne modifient jamais rien.

| Fournisseur | Variables | Droits |
| --- | --- | --- |
| AWS | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_REGION`, et `AWS_SESSION_TOKEN` pour une clé temporaire | `ec2:DescribeInstanceStatus`, `rds:DescribeDBInstances`, `cloudwatch:GetMetricStatistics`, `s3:ListBucket`, et `s3:GetObject` pour lire un objet |
| Google Cloud | `GOOGLE_APPLICATION_CREDENTIALS` et `GOOGLE_CLOUD_PROJECT`, ou `GOOGLE_OAUTH_ACCESS_TOKEN` | Compute Viewer, Cloud SQL Viewer, Monitoring Viewer, Storage Legacy Bucket Reader. Activez l'API Cloud SQL Admin |
| OVHcloud | `OVH_APPLICATION_KEY`, `OVH_APPLICATION_SECRET` et `OVH_CONSUMER_KEY`, ou `OVH_BEARER_TOKEN` | `GET` sur `/me`, `/cloud/project/*`, `/dedicated/server/*`, `/vps/*` et `/domain/*` |
| Azure | `AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET` et `AZURE_SUBSCRIPTION_ID`, ou `AZURE_ACCESS_TOKEN` | Reader |
| Scaleway | `SCW_SECRET_KEY` | `InstancesReadOnly`, `RelationalDatabasesReadOnly`, `KubernetesReadOnly` |
| Cloudflare | `CLOUDFLARE_API_TOKEN` | Zone : Read. Load Balancing : Monitors and Pools : Read |

- **Docker Compose** : écrivez-les dans `.env.cloud`, à côté de `docker-compose.yml`.
- **Kubernetes** : mettez-les dans un Secret, et citez-le dans `poller.extraEnvFrom`.
- **Fichier de clé Google Cloud** : il doit être dans le dossier que désigne `FUSHINBAN_CREDENTIALS_DIR`. Sur Kubernetes, montez-le avec `poller.extraVolumes` et `poller.extraVolumeMounts`.
- **Plusieurs comptes** : écrivez une commande par compte, avec des options à la place des variables : `--access-key`, `--secret-key` et `--session-token` pour AWS ; `--access-token` ou `--credentials-file` pour Google Cloud ; `--app-key`, `--app-secret` et `--consumer-key`, ou `--bearer-token`, pour OVHcloud ; `--tenant-id`, `--client-id`, `--client-secret` et `--subscription-id`, ou `--access-token`, pour Azure ; `--secret-key` pour Scaleway ; `--api-token` pour Cloudflare. Gardez les valeurs dans des macros `$USERn$`.

### Ce que veulent dire les états

Une ressource absente ou arrêtée est CRITICAL. Une clé refusée, un quota ou une erreur du fournisseur est UNKNOWN : cela ne dit rien de votre ressource. Seuls `sts`, `me` et `token`, qui testent la clé elle-même, répondent alors CRITICAL.

N'utilisez jamais `--mode status` comme contrôle d'un hôte. Un incident du fournisseur marquerait l'hôte DOWN et masquerait les alertes de ses services.

## Essais et démonstrations

| Contrôle | Usage |
| --- | --- |
| `check_dummy` | Donne toujours le même état : `builtin://check_dummy 2 Broken` |
| `check_sim` | Mesures simulées, pour une démonstration ou un essai de charge : `--mode`, `--metric`, `--base`, `--amp`, `--warn`, `--crit`, `--uom`, `--phase`, `--msg` |
| `check_repeat` | Redonne l'état qu'on lui dit : `builtin://check_repeat "$HOSTSTATE$" "$SERVICESTATE$" "$HOSTOUTPUT$" "$SERVICEOUTPUT$"`. C'est la commande `_echo` de Shinken |
| `check_self` | La mémoire du Poller |

## Seuils

`-w` et `-c` acceptent un nombre ou un intervalle Nagios :

| Intervalle | Alerte quand la valeur est |
| --- | --- |
| `10` | sous 0 ou au-dessus de 10 |
| `10:` | sous 10 |
| `~:10` | au-dessus de 10 |
| `10:20` | hors de 10 à 20 |
| `@10:20` | entre 10 et 20 |

Les unités dépendent du contrôle :

| Contrôle | Unité | Seuils par défaut |
| --- | --- | --- |
| `check_http` | secondes | 1 et 5 |
| `check_smtp`, `check_ssh` | secondes | 2 et 5 |
| `check_dns`, `check_json --time-warn`, `check_cloudflare` | secondes | aucun |
| `check_tcp` | millisecondes | 200 et 1000 |
| `check_icmp` | millisecondes et pertes | `200,20%` et `500,60%` |
| `check_redis --mode ping`, `check_postgres --mode ping`, `check_mysql --mode ping` | millisecondes | aucun |
| `check_tls`, `check_ovh --mode domain` | jours restants | 30 et 7 |
| `check_smtp --cert-warn` | jours restants | aucun |
| `check_postgres --mode connections`, `check_mysql --mode connections` | % du maximum | 80 et 95 |
| `check_postgres --mode replication-lag`, `check_mysql --mode replication-lag` | secondes | 30 et 120 |
| `check_postgres --mode tx-age`, `check_mysql --mode tx-age` | secondes | 60 et 300 |
| `check_postgres --mode database-size`, `check_mysql --mode database-size` | octets | aucun |
| `check_winrm --mode cpu`, `check_winrm --mode memory` | % utilisé | 85 et 95 |
| `check_winrm --mode disk`, `check_vmware --mode cpu`, `check_vmware --mode memory`, `check_vmware --mode datastore` | % utilisé | 80 et 90 |
| `check_winrm --mode uptime` | secondes | aucun |
| `check_vmware --mode snapshots` | jours | 3 et 7 |
| `check_aws --mode cloudwatch`, `check_gcp --mode monitoring`, `check_azure --mode monitor` | ceux de la métrique | aucun |

Les jours restants sont des nombres simples, pas des intervalles.

## Inspecter et tester un contrôle en direct

Avant de modifier vos fichiers de configuration, vous pouvez vérifier comment Fushinban résout le contrôle d'un hôte ou d'un service depuis l'*Atelier de diagnostic des contrôles et plugins* (*Exploitation* → `#check-diagnostics`, ou via le bouton *Inspecter le contrôle* sur chaque fiche hôte ou service) :

- **Provenance des macros et modulations** (`POST /api/v1/checks/inspect`, `viewer`+) : affiche la commande effective après application des règles actives `checkmodulation` et `macromodulation`, les arguments découpés et masqués, les métadonnées d'ordonnancement et de réessai ainsi que la provenance de chaque macro (les macros `$USERn$`, variables personnalisées secrètes et options sensibles restent en `[REDACTED]`). Les administrateurs et éditeurs de configuration délégués peuvent tester une surcharge `command_override` non enregistrée sans éditer les fichiers `.cfg`.
- **Test ponctuel de sonde intégrée** (`POST /api/v1/admin/checks/test`, `admin`) : exécute une sonde `builtin://` unique sans effet de bord (`AllowExternal: false`, concurrence plafonnée à 4, délai `<= 15s`, politique SSRF `netguard`) et évalue les seuils warn/crit des perfdata Nagios sans écrire d'état en direct, d'historique, de perfdata ni de notification. Voyez les [Guides opérateur](./playbooks.md#diagnostiquer-un-contrôle-et-planifier-une-maintenance-récurrente).

## Vos propres plugins

Tout programme qui suit les règles de Nagios fonctionne : code de sortie de `0` à `3`, une ligne de texte, puis `| name=value;warn;crit` pour les mesures. Par sécurité, ils sont refusés tant que vous ne désignez pas leur dossier :

```bash
fushinban poller --allow-external-plugins --plugin-dir /usr/lib/nagios/plugins
```

- Seuls les programmes de ce dossier peuvent s'exécuter.
- Ils reçoivent un environnement propre, sans les secrets de Fushinban.
- Un plugin trop long est arrêté, avec tout ce qu'il a démarré.
- Démarrer un programme coûte bien plus qu'un contrôle intégré. Voyez la [volumétrie](./scaling.md#ce-que-les-chiffres-ne-disent-pas).
