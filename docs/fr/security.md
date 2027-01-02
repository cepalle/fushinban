# Sécurité

Ce qu'il faut régler avant d'ouvrir Fushinban à d'autres, et comment fonctionnent les comptes, le chiffrement et les règles réseau.

## Avant la production

- [ ] Changez le mot de passe de `admin`, ou définissez `FUSHINBAN_ADMIN_PASSWORD`.
- [ ] Donnez à `FUSHINBAN_JWT_SECRET` (32 caractères au moins) et à `FUSHINBAN_RPC_TOKEN` des valeurs aléatoires : `openssl rand -hex 32`.
- [ ] Vérifiez que `FUSHINBAN_DEV_MODE` n'est pas à `true`.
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

Dans *Utilisateurs et droits*, un administrateur peut autoriser un compte lié à un contact à modifier la configuration de ses propres hôtes et services. La colonne *Édition config* affiche directement les droits *Complet (Admin)* et *Éditeur config*, tandis que la fenêtre utilisateur vérifie *Contact associé (facultatif)* par rapport aux contacts compilés, désactive *Édition déléguée de la configuration* lorsqu'aucun contact n'est associé et présente un aperçu en direct du *Périmètre effectif*. Ce compte :

- ne lit et ne modifie que les fichiers dont tous les objets sont à son contact ;
- ne peut pas toucher aux objets partagés : modèles, commandes, contacts, groupes, périodes, dépendances et escalades des autres ;
- choisit un `check_command` parmi les commandes qui contrôlent déjà quelque chose. Pour en ouvrir une nouvelle, utilisez-la d'abord vous-même. Ses arguments restent libres : n'utilisez pas comme contrôle une commande dont les arguments peuvent nuire ;
- ne peut ni changer `event_handler`, `snapshot_command`, `maintenance_check_command`, `fushinban_triggers`, `poller_tag`, `service_overrides` et les modulations, ni utiliser les macros `$USERn$`, qui contiennent souvent des mots de passe.

## Connexion unique

Fushinban fonctionne avec les fournisseurs OpenID Connect comme Keycloak, Okta, Entra ID ou Authentik. Définissez ces variables sur le `broker`, ou sur `all-in-one` :

```ini
FUSHINBAN_OIDC_ISSUER_URL=https://auth.example.com/realms/ops
FUSHINBAN_OIDC_CLIENT_ID=fushinban
FUSHINBAN_OIDC_CLIENT_SECRET=...
FUSHINBAN_OIDC_REDIRECT_URL=https://monitoring.example.com/api/v1/auth/oidc/callback
FUSHINBAN_OIDC_ADMIN_GROUPS=monitoring-admins
FUSHINBAN_OIDC_OPERATOR_GROUPS=on-call,noc
FUSHINBAN_OIDC_DEFAULT_ROLE=viewer
FUSHINBAN_OIDC_DISPLAY_NAME=Company account
```

Si le fournisseur a une adresse privée, ajoutez-la à `FUSHINBAN_OIDC_ALLOWED_CIDRS`. Avec Helm, utilisez les valeurs `oidc.*`.

## Fichier htpasswd existant

`--htpasswd-file` accepte les comptes d'un fichier Apache (bcrypt, `$apr1$` ou `{SHA}`). Chaque utilisateur est le contact du même nom. Un utilisateur sans contact ne voit rien, sauf si `--htpasswd-default-role` vaut `admin`.

## HTTPS

Laissez un proxy inverse terminer le HTTPS / TLS, ou donnez directement un certificat TLS à l'API avec `FUSHINBAN_API_TLS_CERT` et `FUSHINBAN_API_TLS_KEY`.

Derrière un proxy, listez ses adresses dans `FUSHINBAN_TRUSTED_PROXIES`, pour que les vraies adresses des utilisateurs soient connues.

## Entre les démons

`FUSHINBAN_RPC_TOKEN` est partagé par tous les démons. Pour mieux vous protéger :

- **TLS mutuel** : `FUSHINBAN_RPC_TLS_CERT`, `FUSHINBAN_RPC_TLS_KEY` et `FUSHINBAN_RPC_TLS_CA` sur chaque démon. Les certificats sont relus quand ils changent.
- **Un jeton par rôle** : `FUSHINBAN_RPC_ROLE_TOKENS=arbiter=...,scheduler=...`, pour qu'un jeton volé ne donne qu'un seul rôle.

## Règles réseau

| Quoi | Par défaut | Réglage |
| --- | --- | --- |
| Livestatus | Cette machine seulement | `FUSHINBAN_LIVESTATUS_ALLOWED_CIDRS`, ou des certificats avec `FUSHINBAN_LIVESTATUS_TLS_CA` |
| NSCA | Cette machine seulement | `FUSHINBAN_NSCA_ALLOWED_CIDRS`, `FUSHINBAN_NSCA_TLS_CERT` |
| Traps SNMP | Non reçus | `FUSHINBAN_SNMP_TRAP_ADDR`, `FUSHINBAN_SNMP_TRAP_ALLOWED_CIDRS` |
| Alertes vers des adresses privées | Refusées | `FUSHINBAN_NOTIFIER_ALLOWED_CIDRS` |
| Découverte et tests de contrôle en direct vers des adresses privées | Refusés | `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` |
| Contrôles de la machine du Poller | Refusés | `FUSHINBAN_ALLOW_LOOPBACK_PROBES` |
| `/metrics` de l'API | Ouvert | `FUSHINBAN_PROTECT_METRICS`, `FUSHINBAN_METRICS_TOKEN` |

Les contrôles ne peuvent jamais joindre l'adresse de métadonnées des fournisseurs cloud, qui donne des identifiants.

## Vos plugins

Les programmes externes sont refusés tant que vous ne désignez pas leur dossier. Voyez [vos propres plugins](./checks.md#vos-propres-plugins).

Dans la Console web et l'API, le diagnostic des contrôles en direct applique un cloisonnement strict : `POST /api/v1/checks/inspect` vérifie le périmètre contact *avant* l'existence de l'objet (`403` hors périmètre), masque les macros `$USERn$`, variables personnalisées secrètes, options sensibles et arguments enregistrés hors admin (`[REDACTED]`), et réserve `command_override` aux administrateurs et éditeurs de configuration délégués. `POST /api/v1/admin/checks/test` est réservé aux `admin`, interdit strictement les binaires externes et shells (`AllowExternal: false`, sondes intégrées `builtin://` uniquement), applique la politique SSRF `netguard` du serveur (nécessitant `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` pour les cibles sur réseau privé), limite la concurrence à 4 et le délai à `15s`, n'écrit aucun état et consigne une entrée d'audit `TEST_CHECK` sans secret.

## Changer un secret

- **JWT** : mettez l'ancienne valeur dans `FUSHINBAN_JWT_PREVIOUS_SECRET` et la nouvelle dans `FUSHINBAN_JWT_SECRET`. Les sessions restent ouvertes. Retirez l'ancienne plus tard.
- **Jeton RPC** : changez-le sur chaque démon, puis redémarrez-les.

## Chiffrer la base

Avec `FUSHINBAN_DB_ENCRYPTION_KEY`, les données sont chiffrées avant d'être écrites. PostgreSQL chiffre les fichiers de configuration et leurs versions, les brouillons, les commentaires (y compris ceux des maintenances et maintenances récurrentes), le journal d'audit et les découvertes, et `FUSHINBAN_DB_ENCRYPT_OUTPUTS` y ajoute le texte des contrôles dans l'historique. L'état en cours, les mesures et les notifications restent en clair. Les autres bases chiffrent tout le contenu des documents, mais pas leurs clés.

> [!CAUTION]
> Créez une clé avec `openssl rand -hex 32`, et donnez la même à tous les démons. **Gardez-en une copie hors du serveur : sans elle, les données chiffrées sont perdues**, sauvegardes comprises.

Pour chiffrer une base existante, ou changer de clé :

1. Sauvegardez la base.
2. Mettez la nouvelle clé dans `FUSHINBAN_DB_ENCRYPTION_KEY` et l'ancienne, s'il y en a une, dans `FUSHINBAN_DB_PREVIOUS_ENCRYPTION_KEYS`, sur tous les démons. Redémarrez-les.
3. Lancez `fushinban db-encrypt` avec les mêmes variables. PostgreSQL accepte que les démons tournent. Pour les autres bases, arrêtez-les d'abord et attendez une minute : la commande refuse de démarrer sinon.
4. Retirez l'ancienne clé quand la commande a réussi. Si elle signale des valeurs illisibles, elle les a laissées intactes : il manque une ancienne clé.

## Vérifier ce que vous installez

Les binaires sont fournis avec des sommes de contrôle signées par le processus de publication : voyez [binaires](./install.md#binaires). Les images sont analysées avant d'être publiées.
