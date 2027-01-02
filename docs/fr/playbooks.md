# Guides opérateur

Méthodes pratiques pour l'exploitation quotidienne : trier un incident en cinq minutes, piloter la Console web au clavier et bâtir un modèle d'alertes peu bruyant fondé sur l'impact métier et les budgets d'erreur.

## Guide de triage d'incident en 5 minutes

Lorsqu'une astreinte sonne ou que le compteur de problèmes non traités bondit, suivez cet enchaînement reproductible pour isoler la cause racine au lieu de courir après les symptômes :

### Minute 0–1 : Mesurer le rayon d'impact

1. Ouvrez *Vue d’ensemble* (ou le tableau *Astreinte* de votre équipe) et vérifiez les problèmes racines non traités en tête ainsi que la santé des *Démons du cluster*.
2. Si de nombreux hôtes sont touchés, ouvrez *Explorateur*, filtrez sur *À traiter* et basculez entre *Carrés* (vue globale du parc) et *Cartes* (synthèse par realm ou groupe d'hôtes). Cliquez sur *Qu’est-ce qui ne va pas ici ?* pour inspecter le périmètre le plus touché sans quitter la grille.

### Minute 1–2 : Réduire les tempêtes d'alertes par symptôme

1. Ouvrez *Problèmes racines* et conservez le regroupement par défaut *Regrouper par* *Symptôme*, avec *Seulement ce dont personne ne s’occupe* coché.
2. Les pannes partagées (démon NTP arrêté, certificat expiré, lien réseau coupé) fusionnent en une seule ligne montrant le nombre d'hôtes touchés, les impacts aval silencieux et les realms ou groupes en commun.

### Minute 2–3 : Lire le diagnostic automatique

1. Cliquez sur le symptôme ou la cause racine au plus fort impact pour ouvrir le panneau latéral *Détail*.
2. Parcourez les indices de haut en bas :
   - **D'où ça vient** : indique si un hôte parent est tombé, si d'autres contrôles du même hôte ont échoué au même moment, si un seuil est franchi ou si un fichier `.cfg` vient d'être modifié.
   - **De la cause jusqu'ici** : confirme que vous regardez la vraie cause et non un enfant impacté.
   - **Autour du début** : compare l'horodatage exact des transitions d'état avec les révisions récentes de configuration.
   - **Même symptôme ailleurs** : montre si l'incident reste isolé sur une machine ou touche tout un groupe.

### Minute 3–4 : Stabiliser et communiquer

1. Pour prendre en charge un symptôme multi-hôtes, utilisez dans l'Inspecteur de symptôme *Tout acquitter*, *Tout mettre en sourdine*, *Tout recontrôler* ou *Tout mettre en maintenance* (en indiquant le numéro de ticket ; activez `sticky` pour que l'acquittement disparaisse automatiquement au rétablissement). Depuis un périmètre d'Explorateur, l'Inspecteur de groupe propose directement *Acquitter les non traités*, *Forcer le contrôle* et *Planifier une maintenance*. Pour un incident unitaire en cours de correction, utilisez *Sourdine* en un clic (`30m` / `2h` / `8h`) ou appuyez sur `a` / `s` / `d` / `r` au clavier.
2. Ouvrez *Exporter la fiche* dans l'Inspecteur d'objet, de groupe ou de symptôme (ou sur la carte *Diagnostic* des pages complètes) pour *Copier en Markdown* (prêt pour Slack/GitHub/Jira), *Copier en texte brut* ou *Télécharger le postmortem (.md)* avec rayon d'impact, éléments de diagnostic, chronologie, annotations et liste de suivi, ou cliquez sur *Copier le lien* dans l'en-tête *Détail* pour partager la vue exacte du panneau.
3. Pour les pannes complexes, ouvrez *Topologie et graphe* → *Graphe d’impact* et filtrez par *Racine :*, *Realm :* ou *Problèmes uniquement* pour vérifier quels services métier sont impactés.

### Minute 4–5 : Vérifier le rétablissement et boucler

1. Après correction sur le serveur concerné, cliquez sur *Contrôler* (ou *Forcer un contrôle*) pour confirmer le retour à la normale sans attendre le prochain `check_interval`.
2. Consultez *Historique et audit* pour vérifier que les alertes sont bien parties (et repérer d'éventuelles notifications non confirmées après une coupure réseau).
3. Consultez *Rapports et SLA* → *Respect des SLA* pour évaluer la consommation restante du budget d'erreur, la *Consommation* multi-fenêtres (`1h` / `6h` / `24h`) et la *Prévision* d'épuisement du service touché.

## Raccourcis clavier

Naviguez dans la Console web sans quitter le clavier :

| Contexte | Raccourci | Action |
| --- | --- | --- |
| Partout | `Ctrl+K` ou `Cmd+K` | Ouvrir ou fermer la *Palette de commandes* (*Recherche rapide*) |
| Partout (hors champ texte) | `/` | Ouvrir la *Palette de commandes* |
| Partout (hors champ texte) | `?` | Ouvrir l'aide-mémoire des *Raccourcis clavier* |
| Partout | `Esc` | Fermer la fenêtre active, le panneau *Détail*, un élément en grand ou le *Mode mural* |
| Palette de commandes | `>` | Filtrer les *Actions rapides* (thème, *Mode mural*, langue, barre latérale, *Actualiser les données*) |
| Palette de commandes | `!` | Filtrer les *Problèmes non traités* en cours |
| Palette de commandes | `g:` | Ouvrir *Groupes et domaines* dans l'*Explorateur* |
| Palette de commandes | `d:` ou `v:` | Aller directement vers les *Tableaux de bord* (les tableaux enregistrés remontent aussi dans la recherche globale) |
| Palette de commandes | `ArrowUp` / `ArrowDown` | Parcourir les résultats et les *Récents* |
| Palette de commandes | `Enter` | Ouvrir la page, l'hôte, le service ou le tableau sélectionné |
| Palette de commandes | `Shift+Enter` | Ouvrir l'objet ou le groupe trouvé directement dans le panneau *Détail* ancré |
| *Explorateur* | `j` / `k` | Déplacer la sélection sur les nœuds visibles (*Carrés*, *Cartes*, *Lignes*) |
| *Explorateur* | `Enter` / `i` | Descendre ou ouvrir le nœud actif (`Enter`), ou l'inspecter dans le panneau *Détail* (`i`) |
| *Problèmes racines*, *Console d’événements*, *Hôtes* et *Services* | `j` / `k` | Déplacer la sélection active vers le bas ou le haut |
| *Hôtes* et *Services* | `Space` | Cocher ou décocher la ligne active pour les actions groupées |
| *Problèmes racines*, *Console d’événements*, *Hôtes* et *Services* | `Enter` | Ouvrir l'élément actif dans le panneau *Détail* |
| *Problèmes racines*, *Console d’événements*, *Hôtes* et *Services* | `a` | Acquitter l'élément en problème actif (`operator`+) |
| *Console d’événements* | `s` | Ouvrir le menu *Sourdine* en un clic sur le problème actif (`operator`+) |
| *Problèmes racines*, *Console d’événements*, *Hôtes* et *Services* | `d` | Planifier une maintenance pour l'élément actif (`operator`+) |
| *Problèmes racines*, *Console d’événements*, *Hôtes* et *Services* | `r` | Forcer le contrôle de l'élément actif (`operator`+) |
| Panneau de détail (poignée) | `ArrowLeft` / `ArrowRight` | Redimensionner le panneau *Détail* ancré |
| Panneau de détail (poignée) | `Home` | Réinitialiser la largeur par défaut du panneau *Détail* |
| Panneau de détail / Explorateur | *Précédent* du navigateur (`Alt+Left`) | Revenir à l'objet, symptôme ou niveau d'Explorateur précédent |
| Courbes SRE | Glisser au pointeur | Zoomer sur une plage horaire précise (*Réinitialiser le zoom* annule) |
| Mesures, tendance SLA et chronologie | `ArrowLeft` / `ArrowRight` / `Home` / `End` / `Esc` | Parcourir les points, barres SLA quotidiennes ou segments de la *Chronologie des états* |
| Chronologie des états | `Enter` ou `Space` | Surligner et atteindre directement la ligne de transition ciblée |
| Graphe d'impact (*Chercher un nœud…*) | `Enter` / `Shift+Enter` | Centrer sur le nœud correspondant suivant ou précédent |
| Graphe d'impact (nœud) | `Ctrl+Click` | Ouvrir la fiche complète de l'hôte ou du service au lieu du panneau *Détail* |
| Éditeur de tableau de bord | `Ctrl+Z` | Annuler la dernière modification (jusqu'à 30 étapes ; `Cmd+Z` sur macOS) |
| Éditeur de tableau de bord | `Ctrl+Shift+Z` ou `Ctrl+Y` | Rétablir la modification (`Cmd+Shift+Z` sur macOS) |
| Éditeur de tableau (coin de taille) | `ArrowLeft` / `ArrowRight` | Réduire ou élargir l'élément ciblé d'une colonne (`2`–`12`) |
| Éditeur de tableau (coin de taille) | `ArrowUp` / `ArrowDown` | Réduire ou agrandir la hauteur d'un cran (`80px`, `0` = auto) |
| Éditeur de fichier de config | `Ctrl+S` ou `Cmd+S` | Lancer *Enregistrer et recharger* |
| Éditeur de fichier de config | `Tab` | Insérer 2 espaces au curseur |
| Éditeur de fichier de config | `Esc` | Quitter la zone d'édition |
| *Livestatus* et *Exploitation* (*Commandes externes*) | `Ctrl+Enter` | Exécuter la requête LQL ou la commande externe (`Cmd+Enter` sur macOS) |

### Astuces avancées

- **Partager exactement une vue par URL** : *Explorateur*, *Problèmes racines*, *Hôtes*, *Services*, *Maintenances et commentaires*, *Météo des services*, *Historique et audit*, *Topologie et graphe*, *Rapports et SLA*, *Configuration*, *Découverte* et *Tableaux de bord* (`?scope=...&range=...`) reflètent leur état dans l'URL. Envoyez l'adresse telle quelle.
- **Enregistrer des filtres récurrents** : Utilisez *Filtres enregistrés* sur les listes pour mémoriser les filtres de votre équipe (par exemple `realm=Europe` + `unhandled=true`) en un clic.
- **Épingler une vue dans un tableau** : Cliquez sur *Ajouter à un tableau de bord* depuis *Explorateur* ou *Problèmes racines* pour transformer le filtre courant en élément dynamique.
- **Dédier un écran mural** : Activez le *Mode mural* sur *Explorateur*, *Problèmes racines*, *Topologie et graphe* ou tout *Tableau de bord* pour masquer la navigation sur les écrans NOC.

## Rotation TV sur écran mural NOC

Transformez n'importe quel écran navigateur en mur NOC rotatif sans script externe :

1. Créez deux tableaux de bord ou plus dans *Tableaux de bord* (par exemple une *Salle de supervision*, un portail d'équipe ou de realm et un tableau *SLA et performance*).
2. Depuis *Tous les tableaux de bord*, cliquez sur *Rotation TV* pour passer en *Mode mural* et alterner tous les tableaux visibles toutes les 30 secondes (`/portals?playlist=all&every=30`), ou mettez en favori une sélection dédiée avec un délai personnalisé (`5`–`600` secondes) :

```text
https://monitoring.example.com/portals?playlist=<view-id-1>,<view-id-2>&every=30
```

3. Bougez la souris lors d'un incident pour faire apparaître le bandeau bas escamotable et cliquez sur *Mettre la rotation en pause* (ou naviguez avec *Tableau de bord précédent* / *Tableau de bord suivant*), puis reprenez la rotation après résolution. Voyez [Tableaux de bord](./dashboards.md#fréquence-dactualisation-et-rotation-tv-en-mode-mural) pour les détails.

## Réduire la fatigue d'alerte et modéliser l'impact métier

Les configurations Nagios par défaut réveillent souvent les équipes des dizaines de fois pour une seule panne. Combinez six fonctions de Fushinban pour ramener le bruit à une alerte utile par incident réel :

### 1. Supprimer les symptômes en aval grâce à la topologie

Reliez chaque hôte à son routeur, commutateur ou hyperviseur amont avec `parents`, et déclarez les dépendances applicatives inter-hôtes avec `define servicedependency` (activez `soft_state_dependencies` si besoin). Quand `core-router-eu` passe `DOWN`, tous les hôtes derrière deviennent des impacts silencieux sans alerte propre.

### 2. Hiérarchiser les incidents par `business_impact`

Attribuez `business_impact` de `0` (informatif) à `5` (critique pour l'activité) sur les services métier et les briques centrales. Fushinban relève automatiquement l'impact métier réel d'une cause racine au plus haut impact de ce qu'elle casse : un commutateur défaillant derrière un service de commande en `business_impact 5` remonte immédiatement en tête des *Problèmes racines*.

### 3. Modéliser la redondance avec `bp_rule`

Ne réveillez pas l'astreinte lorsqu'un seul nœud d'une grappe sans état de quatre serveurs redémarre. Agrégez les couches redondantes dans un service `bp_rule` avec `N of:`, `50% of:` ou `-1 of:`, et activez `business_rule_smart_notifications` ainsi que `business_rule_downtime_as_ack` :

```cfg
define service {
    host_name                         business-services
    service_description               Web Frontend Pool
    check_command                     bp_rule!3,1,2 of: g:web-servers,HTTP
    business_impact                   5
    business_rule_smart_notifications 1
    business_rule_downtime_as_ack     1
    business_rule_output_template     $STATUS$: $($FULLNAME$ is $SHORTSTATUS$ )$
}
```

Testez vos expressions en direct avant d'enregistrer sur la page *Indicateurs métier* (`POST /api/v1/bp-rules/preview`) : insérez des hôtes ou services réels avec *Insérer un hôte / service*, vérifiez le quorum de bascule localement dans l'*Arbre logique visuel et simulateur d’incidents* (`LIVE → CRITICAL → WARNING → OK`), puis envoyez le bloc généré avec *Mettre en brouillon*.

### 4. Router les alertes selon l'importance avec `notificationway`

Séparez les canaux de chaque contact afin que les avertissements mineurs partent par e-mail aux heures ouvrées tandis que les incidents `min_business_impact 4` et `5` déclenchent l'astreinte 24h/24 :

```cfg
define notificationway {
    notificationway_name          pager-urgent
    host_notification_period      24x7
    service_notification_period   24x7
    host_notification_options     d,u,r
    service_notification_options  c,r
    host_notification_commands    notify-chat
    service_notification_commands notify-chat
    min_business_impact           4
}

define notificationway {
    notificationway_name          email-daytime
    host_notification_period      workhours
    service_notification_period   workhours
    host_notification_options     d,u,r
    service_notification_options  w,c,u,r
    host_notification_commands    notify-mail
    service_notification_commands notify-mail
    min_business_impact           1
}
```

Combinez ceci avec une escalade temporelle `define escalation` (`first_notification_time 30m`) pour escalader automatiquement les incidents critiques non acquittés.

### 5. Absorber le bruit prévu avec modulations et contrôles de maintenance

- Utilisez `define resultmodulation` (`fushinban_critical_is_warning 1`) ou `define macromodulation` pour assouplir les seuils pendant les traitements nocturnes au lieu de couper la supervision.
- Utilisez `define businessimpactmodulation` pour relever `business_impact` aux heures de pointe et l'abaisser la nuit.
- Utilisez `maintenance_period` ou `maintenance_check_command` dans vos fichiers `.cfg` (voyez [Configurer](./configuration.md#maintenances-planifiées)), ou planifiez des maintenances groupées ou propagées (`POST /api/v1/downtimes/group`) et des *Maintenances récurrentes* protégées contre les changements d'heure (*Maintenances et commentaires* → *Maintenances récurrentes*, `/api/v1/recurring-downtimes`) directement depuis la Console web ou l'API sans modifier la configuration.

### 6. Alerter sur le budget d'erreur SLA plutôt que sur les micro-coupures

Pour les services soumis à des engagements de disponibilité, déclarez les directives `fushinban_sla_*` directement sur le service ou le `bp_rule` :

```cfg
define service {
    use                          critical-service
    host_name                    business-services
    service_description          Checkout Revenue Flow
    check_command                bp_rule!payment-gw-01,Gateway Link & cache-01,Redis Hit Ratio
    fushinban_sla_target         99.9
    fushinban_sla_window         30d
    fushinban_sla_period         24x7
    fushinban_sla_warning_margin 0.05
}
```

Fushinban suit la disponibilité en continu, crée un contrôle `SLA` compagnon et calcule les taux de consommation multi-fenêtres du chapitre 5 du Google SRE Workbook sur les fenêtres actives :

- **Consommation rapide** (`fast_burn` : `1h` et `6h` >= `14.4x`) ou **Budget épuisé** (`exhausted`) fait passer le contrôle `SLA` compagnon en `CRITICAL` pour une astreinte immédiate.
- **Consommation lente** (`slow_burn` : `6h` et `24h` >= `6.0x`) fait passer le contrôle `SLA` compagnon en `WARNING` pour un traitement par ticket.
- Les données de performance ajoutent `burn_rate_1h`, `burn_rate_6h` et `burn_rate_24h`, tandis que *Rapports et SLA* → *Respect des SLA* et l'élément *Respect des SLA* des tableaux de bord (`sla_summary`) remontent les cibles en consommation en tête avec leur prévision d'épuisement (*Épuisement dans …*).

> [!TIP]
> Vous pouvez simuler des objectifs SLA sur tout votre parc avant de modifier les fichiers `.cfg` en activant *Simuler un objectif par défaut pour les objets sans SLA* dans *Rapports et SLA* → *Respect des SLA*.

## Diagnostiquer une alerte manquante et une dérive satellite

Lorsqu'une alerte attendue n'est jamais partie — ou qu'une astreinte inattendue a sonné — tracez méthodiquement le routage et la synchronisation du cluster avant de modifier vos fichiers de configuration.

### 1. Simuler le routage avec le Simulateur de routage des notifications

1. Ouvrez la fiche de l'hôte ou du service et cliquez sur *Simuler les alertes* (ou ouvrez *Exploitation* → *Simulateur de routage des notifications et diagnostic d’envoi*).
2. Choisissez l'*État simulé*, le *Type de notification*, le *N° de notification (escalade)* (par exemple `2` ou `3` pour tester les paliers d'escalade) et éventuellement *À la date/heure (facultatif — tester hors astreinte ou absence)* pour rejouer un incident de nuit ou une absence de contact, puis cliquez sur *Simuler le routage*.
3. Lisez le bandeau de verdict et les *Filtres de suppression sur l’objet* : vérifiez si `notifications_disabled`, `in_downtime`, `acknowledged`, `flapping`, `is_impact`, `host_down`, `dependency_suppressed`, `outside_notification_period`, `first_notification_delay`, `state_option_not_enabled` ou `problems_held` a bloqué l'alerte.
4. Consultez les *Escalades correspondantes :* et le tableau par contact (*Éligible* ou *Bloqué*) pour identifier le filtre de contact (`contact_downtime`, `outside_contact_period`, `min_business_impact`, `option_mismatch`, `minimum_importance`, `contact_notifications_disabled` ou `no_matching_notification_way`) qui a écarté un destinataire ainsi que les *Voies et commandes de notification* retenues.

### 2. Vérifier l'envoi en direct en toute sécurité (admin)

Dès qu'un contact ressort *Éligible*, un administrateur peut cliquer sur *Envoyer une alerte test* directement sur la ligne du contact (ou remplir le formulaire *Test d’envoi d’alerte en direct*) pour émettre une alerte synthétique `[FUSHINBAN TEST]` via le canal intégré compilé du contact (`notify_log`, `notify_webhook` ou `notify_smtp`, filtré par `netguard.SafeDialer`). Contrôlez le statut retourné, le canal, la latence et la sortie ou l'erreur nettoyée sans modifier l'état en direct ni exécuter de shell externe.

### 3. Résorber immédiatement une dérive satellite (admin)

Si une modification appliquée à l'Arbiter ne se reflète pas sur un Poller, Scheduler, Reactionner, Receiver ou Broker :

1. Ouvrez *Topologie et graphe* → *6 démons* et repérez les badges ambre `DRIFT`, les compteurs *essai sync* (`needs_config_streak`) et tout encadré *Dernière erreur de diffusion de configuration :* (`last_push_error`).
2. Corrigez la cause réseau ou système (certificat TLS, règle pare-feu ou processus satellite arrêté).
3. Cliquez sur *Resynchroniser* sur la carte du satellite en écart pour contourner les délais de backoff de l'Arbiter et diffuser immédiatement sa tranche de configuration (pour un satellite DMZ passif, la synchronisation est mise en file pour le prochain tirage).

```bash
# Simuler le routage d'un service à une heure précise hors astreinte
curl -s -X POST http://localhost:8090/api/v1/notifications/simulate \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"host_name":"web-01","service_desc":"HTTP Latency","state":"CRITICAL","notification_type":"PROBLEM","notification_number":1,"timestamp":"2026-04-15T02:30:00Z"}'

# Envoyer une alerte de test synthétique vers un contact éligible (admin)
curl -s -X POST http://localhost:8090/api/v1/admin/notifications/test \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"contact_name":"oncall-sre","channel":"notify_webhook","message":"On-call delivery check"}'

# Forcer une diffusion ciblée immédiate vers un satellite désynchronisé (admin)
curl -s -X POST http://localhost:8090/api/v1/topology/daemons/poller-eu-01/resync \
  -H "Authorization: Bearer $TOKEN"
```

## Diagnostiquer un contrôle et planifier une maintenance récurrente

### 1. Inspecter les commandes résolues et la provenance des macros

Lorsqu'un contrôle renvoie `UNKNOWN`, échoue à s'authentifier ou applique un seuil inattendu :

1. Ouvrez la fiche de l'hôte ou du service et cliquez sur *Inspecter le contrôle* (qui ouvre directement *Exploitation* → `#check-diagnostics`), ou appelez `POST /api/v1/checks/inspect`.
2. Examinez le nom de la commande active (incluant toute surcharge `checkmodulation` ou `macromodulation` en cours), la ligne de commande masquée copiable, les métadonnées d'ordonnancement/réessai/poller et le tableau *Provenance des macros* (`host`, `service`, `host_custom_var`, `service_custom_var`, `macro_modulation`, `arg`, `user_macro`, `on_demand`, `unresolved`). Les valeurs sensibles (`$USERn$`, variables personnalisées secrètes, options sensibles) restent masquées en `[REDACTED]`.
3. Les administrateurs et éditeurs de configuration délégués peuvent renseigner *Surcharge de commande (optionnel)* (`command_override`) pour prévisualiser un réglage de seuil ou d'argument avant de modifier les fichiers `.cfg`.

### 2. Exécuter une sonde intégrée en direct sans effet de bord (admin)

Si le contrôle effectif utilise un plugin intégré `builtin://`, un administrateur peut cliquer sur *Lancer le test en direct* (`POST /api/v1/admin/checks/test`) avec un délai compris entre `1` et `15` secondes pour exécuter une sonde ponctuelle non mutante soumise à la politique SSRF `netguard` du serveur (binaires externes et shells désactivés, concurrence plafonnée à 4, aucune écriture sur l'état en direct, l'historique, les perfdata ou les notifications et entrée d'audit `TEST_CHECK` sans secret). Contrôlez le code de sortie, la latence, la sortie / *Sortie détaillée* masquée et le tableau *Perfdata et évaluation des seuils* Nagios (`ok` / `warning` / `critical`).

### 3. Planifier des maintenances groupées, propagées et récurrentes

- **Maintenance ponctuelle par groupe ou propagée** : sur *Maintenances et commentaires*, cliquez sur *Planifier une maintenance* et sélectionnez une cible `hostgroup`, `servicegroup` ou `realm` (`POST /api/v1/downtimes/group`, jusqu'à 5 000 cibles dans le périmètre), avec en option *Inclure les services des hôtes correspondants* (`include_services`) et *Propager aux hôtes enfants* (`propagate`, parcours parent→enfant protégé contre les cycles).
- **Maintenances récurrentes natives** : ouvrez *Maintenances et commentaires* → *Maintenances récurrentes* (`?tab=recurring`) pour définir des fenêtres *Quotidienne*, *Hebdomadaire* ou *Mensuelle* dans un fuseau horaire IANA explicite (sûr face aux changements d'heure, mode *Fixe* ou *Flexible*), vérifiez l'aperçu des *5 prochaines occurrences* (`POST /api/v1/recurring-downtimes/preview`) puis enregistrez (`POST /api/v1/recurring-downtimes`). Le Broker actif matérialise automatiquement les fenêtres 48 heures à l'avance sous bail HA sans jamais recréer une occurrence annulée.

```bash
# Inspecter la commande effective, les modulations et la provenance des macros (viewer+)
curl -s -X POST http://localhost:8090/api/v1/checks/inspect \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"host_name":"web-01","service_desc":"HTTP Latency"}'

# Lancer une sonde intégrée ponctuelle sans effet de bord avec un délai de 10 s (admin)
curl -s -X POST http://localhost:8090/api/v1/admin/checks/test \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"host_name":"web-01","service_desc":"HTTP Latency","timeout_sec":10}'

# Planifier une maintenance sur un groupe d'hôtes avec propagation et services (operator+)
curl -s -X POST http://localhost:8090/api/v1/downtimes/group \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"target_type":"hostgroup","target_name":"db-cluster","include_services":true,"propagate":true,"comment":"Planned storage patching"}'

# Prévisualiser et créer une maintenance récurrente hebdomadaire sûre face au changement d'heure (operator+)
curl -s -X POST http://localhost:8090/api/v1/recurring-downtimes/preview \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"schedule_kind":"weekly","weekdays":[0],"start_hour":2,"start_minute":0,"duration_minutes":120,"timezone":"Europe/Paris","count":5}'

curl -s -X POST http://localhost:8090/api/v1/recurring-downtimes \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"Weekly DB Patching","target_type":"hostgroup","target_name":"db-cluster","include_services":true,"schedule_kind":"weekly","weekdays":[0],"start_hour":2,"start_minute":0,"duration_minutes":120,"timezone":"Europe/Paris","fixed":true,"comment":"Sunday patching window","enabled":true}'
```
