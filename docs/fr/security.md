# Sécurité

Ce qu'il faut régler avant d'ouvrir Shinken-Go à d'autres, et comment fonctionnent les comptes, le chiffrement et les règles réseau.

## Avant la production

- [ ] Changez le mot de passe de `admin`, ou définissez `SHINKEN_ADMIN_PASSWORD`.
- [ ] Donnez à `SHINKEN_JWT_SECRET` (32 caractères au moins) et à `SHINKEN_RPC_TOKEN` des valeurs aléatoires : `openssl rand -hex 32`.
- [ ] Vérifiez que `SHINKEN_DEV_MODE` n'est pas à `true`.
- [ ] Servez la Console web et l'API en HTTPS.
- [ ] Protégez le trafic [entre les démons](#entre-les-démons) s'ils sont sur plusieurs machines.
- [ ] Mettez les secrets dans des variables d'environnement ou des Secrets Kubernetes, jamais dans un fichier `.cfg` versionné.

## Comptes et rôles

| Rôle | Peut |
| --- | --- |
| `viewer` | Voir. Les commandes, les gestionnaires d'événements et les variables sensibles sont masqués |
| `operator` | Aussi acquitter, planifier une maintenance, forcer un contrôle, commenter |
| `admin` | Aussi modifier la configuration et les comptes, lancer une découverte, lire le journal d'audit |

Un compte lié à un contact (`contact_name`) ne voit que les hôtes et les services de ce contact.

Pour les [pages de Nagios](./integrations.md#pages-de-nagios), `cgi.cfg` peut donner plus. `authorized_for_system_commands` permet même à un compte d'arrêter le programme : vérifiez ces listes avant de réutiliser un fichier.

Les échecs de connexion répétés depuis une même adresse sont ralentis.

### Déléguer une partie de la configuration

Dans **Utilisateurs**, un administrateur peut autoriser un compte lié à un contact à modifier la configuration de ses propres hôtes et services. Ce compte :

- ne lit et ne modifie que les fichiers dont tous les objets sont à son contact ;
- ne peut pas toucher aux objets partagés : modèles, commandes, contacts, groupes, périodes, dépendances et escalades des autres ;
- choisit un `check_command` parmi les commandes qui contrôlent déjà quelque chose. Pour en ouvrir une nouvelle, utilisez-la d'abord vous-même. Ses arguments restent libres : n'utilisez pas comme contrôle une commande dont les arguments peuvent nuire ;
- ne peut ni changer `event_handler`, `snapshot_command`, `maintenance_check_command`, `triggers`, `poller_tag`, `service_overrides` et les modulations, ni utiliser les macros `$USERn$`, qui contiennent souvent des mots de passe.

## Connexion unique

Shinken-Go fonctionne avec les fournisseurs OpenID Connect comme Keycloak, Okta, Entra ID ou Authentik. Définissez ces variables sur le `broker`, ou sur `all-in-one` :

```ini
SHINKEN_OIDC_ISSUER_URL=https://auth.example.com/realms/ops
SHINKEN_OIDC_CLIENT_ID=shinken
SHINKEN_OIDC_CLIENT_SECRET=...
SHINKEN_OIDC_REDIRECT_URL=https://monitoring.example.com/api/v1/auth/oidc/callback
SHINKEN_OIDC_ADMIN_GROUPS=monitoring-admins
SHINKEN_OIDC_OPERATOR_GROUPS=on-call,noc
SHINKEN_OIDC_DEFAULT_ROLE=viewer
SHINKEN_OIDC_DISPLAY_NAME=Company account
```

Si le fournisseur a une adresse privée, ajoutez-la à `SHINKEN_OIDC_ALLOWED_CIDRS`. Avec Helm, utilisez les valeurs `oidc.*`.

## Fichier htpasswd existant

`--htpasswd-file` accepte les comptes d'un fichier Apache (bcrypt, `$apr1$` ou `{SHA}`). Chaque utilisateur est le contact du même nom. Un utilisateur sans contact ne voit rien, sauf si `--htpasswd-default-role` vaut `admin`.

## HTTPS

Laissez un proxy inverse gérer le HTTPS, ou donnez un certificat à l'API avec `SHINKEN_API_TLS_CERT` et `SHINKEN_API_TLS_KEY`.

Derrière un proxy, listez ses adresses dans `SHINKEN_TRUSTED_PROXIES`, pour que les vraies adresses des utilisateurs soient connues.

## Entre les démons

`SHINKEN_RPC_TOKEN` est partagé par tous les démons. Pour mieux vous protéger :

- **TLS mutuel** : `SHINKEN_RPC_TLS_CERT`, `SHINKEN_RPC_TLS_KEY` et `SHINKEN_RPC_TLS_CA` sur chaque démon. Les certificats sont relus quand ils changent.
- **Un jeton par rôle** : `SHINKEN_RPC_ROLE_TOKENS=arbiter=...,scheduler=...`, pour qu'un jeton volé ne donne qu'un seul rôle.

## Règles réseau

| Quoi | Par défaut | Réglage |
| --- | --- | --- |
| Livestatus | Cette machine seulement | `SHINKEN_LIVESTATUS_ALLOWED_CIDRS`, ou des certificats avec `SHINKEN_LIVESTATUS_TLS_CA` |
| NSCA | Cette machine seulement | `SHINKEN_NSCA_ALLOWED_CIDRS`, `SHINKEN_NSCA_TLS_CERT` |
| Traps SNMP | Non reçus | `SHINKEN_SNMP_TRAP_ADDR`, `SHINKEN_SNMP_TRAP_ALLOWED_CIDRS` |
| Alertes vers des adresses privées | Refusées | `SHINKEN_NOTIFIER_ALLOWED_CIDRS` |
| Découverte d'adresses privées | Refusée | `SHINKEN_DISCOVERY_ALLOWED_CIDRS` |
| Contrôles de la machine du Poller | Refusés | `SHINKEN_ALLOW_LOOPBACK_PROBES` |
| `/metrics` de l'API | Ouvert | `SHINKEN_PROTECT_METRICS`, `SHINKEN_METRICS_TOKEN` |

Les contrôles ne peuvent jamais joindre l'adresse de métadonnées des fournisseurs cloud, qui donne des identifiants.

## Vos plugins

Les programmes externes sont refusés tant que vous ne désignez pas leur dossier. Voyez [vos propres plugins](./checks.md#vos-propres-plugins).

## Changer un secret

- **JWT** : mettez l'ancienne valeur dans `SHINKEN_JWT_PREVIOUS_SECRET` et la nouvelle dans `SHINKEN_JWT_SECRET`. Les sessions restent ouvertes. Retirez l'ancienne plus tard.
- **Jeton RPC** : changez-le sur chaque démon, puis redémarrez-les.

## Chiffrer la base

Avec `SHINKEN_DB_ENCRYPTION_KEY`, les données sont chiffrées avant d'être écrites. PostgreSQL chiffre les fichiers de configuration et leurs versions, les brouillons, les commentaires, le journal d'audit et les découvertes, et `SHINKEN_DB_ENCRYPT_OUTPUTS` y ajoute le texte des contrôles dans l'historique. L'état en cours, les mesures et les notifications restent en clair. Les autres bases chiffrent tout le contenu des documents, mais pas leurs clés.

Créez une clé avec `openssl rand -hex 32`, et donnez la même à tous les démons. **Gardez-en une copie hors du serveur : sans elle, les données chiffrées sont perdues**, sauvegardes comprises.

Pour chiffrer une base existante, ou changer de clé :

1. Sauvegardez la base.
2. Mettez la nouvelle clé dans `SHINKEN_DB_ENCRYPTION_KEY` et l'ancienne, s'il y en a une, dans `SHINKEN_DB_PREVIOUS_ENCRYPTION_KEYS`, sur tous les démons. Redémarrez-les.
3. Lancez `shinken db-encrypt` avec les mêmes variables. PostgreSQL accepte que les démons tournent. Pour les autres bases, arrêtez-les d'abord et attendez une minute : la commande refuse de démarrer sinon.
4. Retirez l'ancienne clé quand la commande a réussi. Si elle signale des valeurs illisibles, elle les a laissées intactes : il manque une ancienne clé.

## Vérifier ce que vous installez

Les binaires sont fournis avec des sommes de contrôle signées par le processus de publication : voyez [binaires](./install.md#binaires). Les images sont analysées avant d'être publiées.
