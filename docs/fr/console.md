# Console web

Du chiffre affiché au mur jusqu'à la ligne de sortie qui l'explique. Tout ce qui s'affiche dans la Console web est cliquable, se met à jour en direct par Server-Sent Events (SSE) et respecte votre rôle ainsi que votre périmètre contact.

## Navigation globale et outils de travail

La barre supérieure et le pied de la barre latérale restent accessibles sur les 19 pages :

- **Pastille de flux SSE** (`LIVE SSE` / `RECONNECTING` / `DISCONNECTED`) : indique si le navigateur reçoit les événements en direct ou bascule sur un rafraîchissement périodique.
- **Badge des problèmes non traités** : compteur rouge à côté de *Problèmes racines* (et dans le titre de l'onglet) donnant le nombre de causes racines non acquittées et hors maintenance.
- **Palette de commandes opérateur** (`Ctrl+K`, `Cmd+K` ou `/`) : lanceur global enrichi cherchant dans les pages, hôtes, services, tableaux de bord, realms, groupes et problèmes racines ouverts, avec une section *Récents* quand la recherche est vide. Tapez un préfixe pour cibler instantanément :
  - `>` — *Actions rapides* (basculer le thème clair/sombre, basculer le *Mode mural*, changer la langue EN/FR, replier ou déplier la barre latérale, ou *Actualiser les données*).
  - `!` — *Problèmes non traités* (filtrer en direct les causes racines non traitées depuis n'importe quelle page).
  - `g:` — *Groupes et domaines* (ouvrir directement un realm, groupe d'hôtes ou groupe de services dans l'*Explorateur*).
  - `d:` — *Tableaux de bord* (sauter directement vers n'importe quel tableau de bord visible).
  - Appuyez sur `Enter` pour ouvrir la page complète, ou `Shift+Enter` pour ouvrir l'objet ou le groupe trouvé directement dans le panneau *Détail* ancré sans quitter la page courante.
- **Filtres enregistrés** (*Filtres enregistrés*) : mémorisez la recherche, le périmètre et le tri courants sur *Explorateur*, *Problèmes racines*, *Hôtes* ou *Services* pour vous-même, ou partagez-les avec tout le monde (administrateurs). Le menu affiche le nom de la vue active dès qu'un filtre enregistré est appliqué.
- **Listes de filtres avec recherche** : les champs de realm, groupe d'hôtes, groupe de services, cible hôte/service et contact utilisent une liste déroulante ARIA adaptée au thème clair/sombre avec navigation au clavier (`ArrowUp` / `ArrowDown` / `Enter` / `Esc`), mise en surbrillance des correspondances, effacement en un clic et indication *Aucune correspondance*.
- **Mode mural** (*Mode mural*) : masque la barre latérale et l'en-tête pour les écrans de supervision au mur.
- **Format de date, thème et langue** : choisissez le format d'horodatage Nagios (*Format de date*), basculez entre thème clair et sombre, changez entre français et anglais ou ouvrez l'*Interface Nagios classique* (`/nagios/cgi-bin/tac.cgi`) depuis le bas du menu.

Voyez les [Guides opérateur](./playbooks.md#raccourcis-clavier) pour la liste complète des raccourcis clavier.

## Groupes du menu et les 19 pages

La barre latérale organise la Console web par usage, du triage en direct en haut jusqu'à l'administration en bas. Chaque groupe peut être replié et conserve son état.

### Surveiller

| Page | Rôle |
| --- | --- |
| *Vue d’ensemble* | Synthèse tactique des hôtes, services, problèmes racines, impacts sans alerte, démons du cluster, principaux symptômes et *Flux en direct* SSE |
| *Problèmes racines* | Causes racines triées par impact métier réel, regroupées par symptôme, contrôle, hôte, groupe ou realm, ou listées *Un par un*, avec triage clavier, *Sourdine* en un clic, actions groupées et export CSV |
| *Explorateur* | Descente hiérarchique par realms, groupes d'hôtes, groupes de services, impacts métier, contrôles, hôtes et services en *Carrés*, *Cartes* ou *Lignes* |
| *Console d’événements* | Bac unifié épinglant les problèmes racines ouverts en haut devant les changements d'état et notifications paginés, avec triage clavier et actions groupées dédupliquées (*Recontrôler*, *Acquitter*, *Mettre en maintenance*) |
| *Hôtes* | Inventaire paginé des hôtes avec triage clavier (`j`/`k`/`Space`/`Enter`/`a`/`d`/`r`), filtres riches synchronisés dans l'URL (*Problèmes uniquement*, *Non traités seulement*, *Instable*, *En maintenance*, *Acquitté*, *Contrôles désactivés*, *Alertes désactivées*, *Type d’état* `HARD`/`SOFT`), listes avec recherche, densité *Compact*/*Confortable*, bordures d'urgence, actions au survol, commandes groupées en un appel (`POST /api/v1/commands/bulk`) et export CSV en flux jusqu'à 50 000 lignes (`GET /api/v1/hosts/export.csv`) |
| *Services* | Inventaire paginé des contrôles actifs, passifs et `bp_rule` avec triage clavier, listes *Groupe d’hôtes…* et *Groupe de services…*, filtres riches synchronisés dans l'URL (*Problèmes uniquement*, *Non traités seulement*, *Règles métier seulement*, *Instable*, *En maintenance*, *Acquitté*, *Contrôles désactivés*, *Alertes désactivées*, *Type d’état* `HARD`/`SOFT`), densité *Compact*/*Confortable*, actions au survol, commandes groupées en un appel (`POST /api/v1/commands/bulk`) et export CSV en flux jusqu'à 50 000 lignes (`GET /api/v1/services/export.csv`) |
| *Maintenances et commentaires* | Vue globale des maintenances, commentaires opérateur et acquittements avec *Frise des maintenances* Gantt `24h`/`7d`, modales *Planifier une maintenance* et *Ajouter un commentaire*, badges d'expiration d'acquittement et annulation/suppression groupée confirmée |

### Analyser

| Page | Rôle |
| --- | --- |
| *Tableaux de bord* | Tableaux libres sur 12 colonnes avec 4 modèles, 6 types d'éléments, Annuler/Rétablir, affichage en grand, fréquence d'actualisation/pause, rotation TV en mode mural, éditeur JSON, surcharges URL et partage par groupe de contacts. Voyez [Tableaux de bord](./dashboards.md) |
| *Météo des services* | Tuiles météo à l'échelle NOC avec bandeau récapitulatif cliquable (*Orage*, *Couvert*, *Éclaircies*, sain), recherche, *Problèmes uniquement*, tri, bouton d'inspection rapide en coin et densité *Compact*/*Confortable* |
| *Indicateurs métier* | Constructeur *Construire une règle* avec *Arbre logique visuel et simulateur d’incidents* (`LIVE → CRITICAL → WARNING → OK`), sélecteur en direct d'hôtes/services, `POST /api/v1/bp-rules/preview`, *Éditer / Simuler* et *Mettre en brouillon* |
| *Topologie et graphe* | Deux onglets : *6 démons* (santé Arbiter/Scheduler/Poller/Reactionner/Receiver/Broker, synchronisation `config_hash` avec badges ambre `DRIFT`, `exec_p95_ms` / `timeouts_1m` / *Emplacements workers* des Pollers, `latency_p95_ms` / `overdue_checks` des Schedulers, `needs_config_streak` et `last_push_error` satellites, bouton administrateur *Resynchroniser* en un clic et alertes retenues ou non confirmées) et *Graphe d’impact* (DAG interactif avec filtres `realm` et `problems_only`, recherche de nœud, *Ajuster*, mini-carte et *Liste accessible des nœuds*) |
| *Historique et audit* | *Changements d’état*, *Notifications* et (pour les administrateurs) *Journal d’audit* paginés avec plages rapides `1h`–`30d`, filtres d'état et `HARD`/`SOFT`, statut de livraison (*Livrée*/*Échec*) et *Commande*, et détails de sortie/JSON dépliables |
| *Rapports et SLA* | Quatre onglets synchronisés dans l'URL : *Disponibilité* (calcul Nagios 4, option *Inclure les états SOFT*), *Résumé des alertes*, *Histogramme* (transitions par heure ou par jour) et *Respect des SLA* (barres mesuré/objectif quotidiennes, budget d'erreur, *Consommation* multi-fenêtres et *Prévision* d'épuisement, liens *Incidents* → *Historique*, export CSV et simulation d'objectif par défaut) |

### Configurer

| Page | Rôle |
| --- | --- |
| *Configuration* | Atelier de configuration avec *Recharger l’Arbiter* et six onglets : *Fichiers* (*Écrire* / *Aperçu des différences*, validation à blanc *Valider*, `Ctrl+S`, insertion de blocs, saut direct à la ligne en erreur, retour arrière confirmé avec *Diff. vs actuelle*), *Formulaires* (formulaires guidés, origine d'héritage, modification groupée), *Brouillons* (diffs colorisés, valider, soumettre, approuver et appliquer), *Validation d’essai*, *Import* et *Objets compilés* (saut *Ouvrir le fichier source*) |
| *Packs de supervision* | Parcourez les 15 packs intégrés (et vos packs `--packs-dir`) avec badges de composition d'objets, filtre *Installé*/*Disponible*, aperçu `.cfg`, diff de confirmation avant réinstallation et liens post-installation (administrateurs) |
| *Découverte* | Quatre onglets synchronisés dans l'URL pour les administrateurs : *Analyse réseau* (profils de ports TCP, cases de sélection par hôte, *Voir les différences*, *Préparer en brouillon* et application), *Sources planifiées* (`define fushinban_source`), *Analyseur d’hôte* (SNMPv2c / WinRM) et *Règles et import JSON* |

### Administrer

| Page | Rôle |
| --- | --- |
| *Exploitation* | *Absences de contacts* (durées rapides, liste de contacts, *En cours seulement*), *Commandes externes Nagios et Shinken* (*Catalogue des commandes* de 19 commandes, `Ctrl+Enter`, historique cliquable), *Conservation des données et agrégation horaire* (carte `output_dictionary`, barre *Répartition des lignes en base* et modale *Confirmer la consolidation et la purge*) et *Simulateur de routage des notifications et diagnostic d’envoi* (`POST /api/v1/notifications/simulate` et `POST /api/v1/admin/notifications/test` réservé aux administrateurs) |
| *Livestatus* | *Console de requêtes Livestatus* interactive avec `Ctrl+Enter`, requêtes prêtes, *Aide au schéma LQL*, *Historique* persistant, export CSV/JSON, filtrage/tri côté client, liens d'inspection cliquables et *Vue en tableau* / *Vue JSON* |
| *Utilisateurs et droits* | Gestion des comptes réservée aux administrateurs avec cartes de rôle cliquables, colonne *Édition config*, recherche, liste de contacts associés, garde sur l'*Édition déléguée de la configuration* et aperçu *Périmètre effectif* en direct |

## De l'ensemble au détail (Explorateur)

L'*Explorateur* montre un niveau à la fois : realms, groupes d'hôtes, groupes de services, impacts métier, contrôles, hôtes et services. Cliquez sur un élément pour y entrer, ou sur l'icône de détail dans son coin pour l'inspecter sans quitter le niveau courant. Le fil d'Ariane en haut permet de remonter, et le pire apparaît en premier.

![Page Explorateur de la Console web affichant les groupes d’hôtes en vue Cartes avec barres de santé en direct et compteurs à traiter](console:explorer "L'Explorateur permet de naviguer par realms, groupes d'hôtes, groupes de services, impacts métier, contrôles, hôtes et services en Carrés, Cartes ou Lignes avec barres de santé en direct.")

| Pour voir | Choisissez |
| --- | --- |
| Des centaines d'éléments d'un coup | *Carrés* : un carré coloré par élément, survol pour voir l'état |
| Ce que chacun contient | *Cartes* : barre d'état, pourcentage sain, compteur à traiter |
| Des chiffres à comparer | *Lignes* : compteurs alignés et date du plus ancien problème |

Les filtres visibles limitent la vue à *Tout*, *En problème* ou *À traiter*, en plus de la recherche par nom, des filtres d'état et du tri (*Le pire d’abord*, *Le plus de problèmes d’abord*, *Le plus gros d’abord*, *Par nom*). Cliquez sur *Qu’est-ce qui ne va pas ici ?* pour ouvrir l'inspecteur du groupe courant, ou sur *Ajouter à un tableau de bord* pour épingler la vue en élément de statut. L'adresse contient tous ces choix : partagez le lien et un autre opérateur voit exactement la même chose.

## Le panneau de détails (Inspecteur) et le diagnostic

Un clic sur un groupe, un symptôme, un hôte ou un service ouvre le panneau *Détail* ancré à côté de la page sur grand écran (ou en panneau coulissant sur écran étroit), en conservant votre position et vos filtres. Appuyez sur `Esc` pour le fermer, et utilisez le bouton *Précédent* du navigateur pour revenir aux cibles précédentes dans le panneau.

L'Inspecteur s'adapte à trois types de cibles :

- **Inspecteur de groupe** : ouvert depuis *Qu’est-ce qui ne va pas ici ?* ou une carte de l'Explorateur — affiche les totaux (*à traiter*, *Pris en charge*, *Impacts*, *Hôtes tombés*), les principaux symptômes du périmètre et des liens vers *Ouvrir dans l’explorateur* ou *Ses problèmes*.
- **Inspecteur de symptôme** : ouvert depuis une ligne groupée de *Problèmes racines* — affiche la sortie partagée, les dates *Premier* / *Dernier*, les groupes ou realms partagés (*En commun :*), un graphique *Où* par groupe d'hôtes, la liste paginée des objets touchés et les actions *Tout acquitter* / *Tout mettre en maintenance*.
- **Inspecteur d'objet** : ouvert depuis un hôte ou un service — lance le *Diagnostic* automatique (`GET /api/v1/diagnosis`) et affiche :
  - **D'où ça vient** : causes, indices et faits classés (parent ou hôte amont en panne, échecs simultanés sur le même hôte, seuils dépassés, binaire ou droits manquants, fichier de configuration modifié peu avant avec son auteur, ou récurrence sur 7 jours).
  - **De la cause jusqu'ici** : chaîne causale reliant le problème racine amont à cet objet.
  - **Autour du début** : chronologie des changements d'état et modifications de configuration juste avant et après le début de la panne.
  - **Ce qui en souffre**, **Même symptôme ailleurs** et **A commencé au même moment**.
  - Sortie en direct, courbes SRE avec seuils warning/critical et notes/liens issus de la [configuration](./configuration.md#liens-et-notes-pour-les-opérateurs).

Depuis l'Inspecteur d'objet, vous pouvez cliquer sur *Contrôler*, *Acquitter*, *Sourdine* en un clic (`30m` / `2h` / `8h`), *Maintenance*, ouvrir la *Page complète* ou cliquer sur *Copier le résumé* pour copier l'état, le diagnostic et le lien direct en texte brut pour un ticket ou une messagerie.

> [!NOTE]
> Les résultats du diagnostic automatique sont des indices corrélés à partir des états en direct, événements récents, seuils et historique de configuration. Vérifiez toujours sur la machine cible avant toute action destructive.

## Courbes SRE, Rapports et SLA, et chronologie d'états

Les fiches hôte et service, l'Inspecteur d'objet ancré et *Rapports et SLA* partagent des outils de télémétrie interactifs pensés pour l'analyse d'incident :

![Page de détail d’un service dans la Console web montrant la latence HTTP, les interrupteurs d’exécution, les actions opérateur et une courbe SRE avec bandes WARN et CRIT](console:service "Page complète d'un service avec état courant, interrupteurs d'exécution, barre de commandes et courbe SRE affichant les bandes de seuils WARN/CRIT, les statistiques min/moy/p95/max/dernier et les contrôles de zoom.")

- **Échelle de l'axe Y et bandes de seuils** : basculez entre *Données*, *Seuils* et *Zéro* sur chaque graphique. Quand les seuils `WARN` ou `CRIT` entrent dans la vue, des bandes colorées matérialisent les zones de dépassement ; lorsqu'un seuil est hors échelle, un badge cliquable `WARN` / `CRIT` apparaît en en-tête pour passer aussitôt en mode *Seuils*.
- **Statistiques SRE et agrégats horaires** : chaque en-tête de courbe calcule en direct `min`, `avg`, `p95`, `max` et `last` (affichés en français : *min.*, *moy.*, *p95*, *max.*, *dernier*), complétés par le badge `hourly min/max band` (*min. et max. par heure*) sur les plages agrégées de plusieurs jours.
- **Zoom par glisser et parcours au clavier** : glissez horizontalement sur la courbe pour zoomer sur une fenêtre exacte `from` / `to` (revenez avec *Réinitialiser le zoom*), ou donnez le focus au graphique et parcourez les points avec `ArrowLeft`, `ArrowRight`, `Home`, `End` et `Esc`.
- **Superposition multi-métriques** : sur les fiches hôte et service, cochez plusieurs métriques pour les superposer — les séries sont automatiquement regroupées par unité afin d'éviter de mélanger des échelles incompatibles. Cliquez sur *Métrique unique* pour revenir à une seule série.
- **Chronologie d'états navigable au clavier** : la barre horizontale *Chronologie des états* affiche au survol ou au focus l'état, le type `HARD`/`SOFT`, la durée, l'horodatage et la sortie du contrôle. Parcourez les segments avec `ArrowLeft`, `ArrowRight`, `Home`, `End` et `Esc`, puis appuyez sur `Enter` ou `Space` (ou cliquez un segment) pour surligner et atteindre directement la ligne correspondante.
- **Rapports et SLA synchronisés dans l'URL** : chaque onglet, plage `from` / `to`, filtre d'hôte et de service, `include_soft`, pas `bucket` d'histogramme et simulation `sla_target` sont conservés dans l'URL. Dans *Respect des SLA*, le graphique quotidien compare chaque journée à la ligne d'objectif en pointillés, exprime le budget d'erreur restant en durée lisible et propose un bouton *Historique* dans la colonne *Incidents* pour ouvrir directement *Historique et audit* filtré sur cet objet et cette période.
- **Taux de consommation SLO multi-fenêtres et prévision d'épuisement** : sur les fenêtres SLA en cours (`GET /api/v1/reports/sla-compliance`), *Respect des SLA* ajoute les colonnes *Consommation* et *Prévision* selon les seuils du chapitre 5 du Google SRE Workbook — *Consommation rapide* (`fast_burn`, infobulle *Consommation rapide (Astreinte)* : `1h` et `6h` >= `14.4x`), *Consommation lente* (`slow_burn`, infobulle *Consommation lente (Ticket)* : `6h` et `24h` >= `6.0x`) et *Budget épuisé* (badge *Épuisé*, `exhausted`). Chaque ligne affiche les multiplicateurs `1h` / `6h` / `24h` avec infobulles de disponibilité par fenêtre ainsi que la prévision d'épuisement (*Épuisement dans …* ou *Budget épuisé*, omise lorsque la consommation est nulle, dépasse 365 jours ou concerne une période passée). Les SLO en consommation remontent automatiquement en tête (`exhausted` → `fast_burn` → `slow_burn`), et une carte KPI cliquable *Consommation et prévision* (*Filtrer les SLO en consommation*) isole les cibles en danger. L'élément *Respect des SLA* des tableaux de bord (`sla_summary` / `SLASummaryWidget`) reprend ce classement avec un bandeau de SLO en consommation, des badges compacts et la prévision en direct.

## Triage d'incidents au clavier et actions groupées

*Problèmes racines* regroupe les pannes ayant le même symptôme : le même contrôle produisant le même type de sortie. Un serveur NTP qui s'arrête devient une seule ligne au lieu de trois cents. Vous pouvez aussi regrouper par *Contrôle*, *Hôte*, *Groupe d’hôtes*, *Groupe de services*, *Realm*, ou afficher *Un par un*.

![Page Problèmes racines de la Console web avec le panneau latéral Détail et diagnostic, la sourdine rapide et la courbe de perte de paquets avec seuils](console:problems "Problèmes racines isole chaque cause avec ses raccourcis de triage clavier, ses bordures d'urgence, sa sourdine en un clic et le panneau Détail et diagnostic ancré.")

- **Triage d'incidents au clavier** : sur *Problèmes racines* comme sur la *Console d’événements*, appuyez sur `j` et `k` pour déplacer la sélection, `Enter` pour ouvrir la ligne active dans le panneau *Détail*, `a` pour acquitter, `d` pour planifier une maintenance et `r` pour forcer un recontrôle (rôles opérateur/admin uniquement ; inactif dans les champs texte et modales).
- **Sourdine rapide en un clic** : cliquez sur *Sourdine* sur une ligne de problème ou dans l'Inspecteur d'objet pour poser un acquittement persistant à expiration (`30m`, `2h` ou `8h`, paramètre `expire_time` de `POST /api/v1/commands/acknowledge`) sans ouvrir de formulaire.
- **Bordures d'urgence et fraîcheur StateAge** : les problèmes non traités `CRITICAL`/`DOWN`, `WARNING` et `UNKNOWN` affichent une bordure gauche très contrastée tandis que les éléments déjà traités s'effacent visuellement. `StateAge` met en relief les incidents frais (`< 15m`) face aux problèmes récents (`15m` à `24h`) et chroniques (`>= 24h`) afin de repérer immédiatement les nouvelles pannes.
- **Actions groupées unifiées sur la Console d'événements** : sélectionnez plusieurs lignes dans la *Console d’événements* pour lancer *Recontrôler*, *Acquitter* ou *Mettre en maintenance* avec déduplication automatique des cibles pour ne pas envoyer deux fois la même commande.
- **Actions de groupe** : *Tout acquitter* et *Tout mettre en maintenance* appellent `POST /api/v1/commands/problems` sur tout le groupe filtré. Les acquittements gèrent les options `sticky`, `persistent`, `notify` et `include_acknowledged` ; les maintenances durent 2 heures par défaut ou sur une fenêtre personnalisée. Chaque objet reçoit néanmoins sa propre commande auditée et alerte normalement. Une action groupée couvre jusqu'à **5 000** problèmes (affinez les filtres au-delà).
- **Export CSV et épinglage** : *Exporter en CSV* télécharge jusqu'à 5 000 problèmes racines correspondants, et *Ajouter à un tableau de bord* enregistre le regroupement et le périmètre actifs directement dans un tableau de bord modifiable.

### Triage d'inventaire sur Hôtes et Services

*Hôtes* et *Services* partagent la même ergonomie de triage rapide sur de grands inventaires paginés par curseur :

- **Triage clavier complet** : appuyez sur `j` et `k` pour déplacer la sélection active (suivie par identifiant d'objet malgré les rafraîchissements en direct), `Space` pour cocher ou décocher une ligne en vue d'une action groupée, `Enter` pour ouvrir l'objet dans le panneau *Détail* ancré, `a` pour acquitter un problème, `d` pour planifier une maintenance et `r` pour forcer un recontrôle (rôles opérateur/admin).
- **Filtres riches synchronisés dans l'URL et listes avec recherche** : combinez *Problèmes uniquement*, *Non traités seulement* et (sur *Services*) *Règles métier seulement* avec 7 filtres riches conservés dans l'URL et dans les *Filtres enregistrés* (exécutés nativement sur les 6 moteurs de base de données) : *Instable* (`flapping`), *En maintenance* (`in_downtime`), *Acquitté* (`acknowledged`), *Contrôles désactivés* (`checks_disabled`), *Alertes désactivées* (`notifications_disabled`), le sélecteur segmenté *Type d’état* (`state_type` : *Tout* / `HARD` / `SOFT`) et la liste déroulante *Groupe d’hôtes…* (`hostgroup`) sur *Services* juste à côté de *Groupe de services…* (`servicegroup`). Les filtres actifs affichent un compteur (*1 filtre actif* / *N filtres actifs*) à côté de *Réinitialiser les filtres*, et les pastilles d'état sur les lignes affichent `CHK OFF` et `MUTED` en plus de `ACK`, `DT` et `FLAP`.
- **Densité, bordures d'urgence et actions au survol** : basculez entre densité de lignes *Compact* et *Confortable* (mémorisée dans `localStorage`). Les lignes en problème affichent une bordure gauche de 3 px codée par gravité (atténuée une fois prise en charge), des infobulles sur les sorties tronquées et des boutons d'action rapide au survol (*Forcer la vérification*, *Acquitter*, *Planifier une maintenance* et ouverture dans *Détail*).
- **Commandes groupées en un seul appel** : la sélection de lignes ouvre la barre d'actions groupées alimentée par `POST /api/v1/commands/bulk` (jusqu'à **500** cibles dédupliquées par appel, avec contrôle du périmètre contact cible par cible et une seule entrée d'audit `BULK_COMMAND`) : *Recontrôler*, *Acquitter*, *Mettre en maintenance*, *Désactiver alertes*, *Activer alertes*, *Désactiver contrôles* et *Activer contrôles*. Les désactivations passent par une fenêtre de confirmation (*Confirmer la désactivation groupée des alertes* ou *Confirmer la désactivation groupée des contrôles*) avant envoi.
- **Export CSV en flux côté serveur protégé contre les formules** : *Exporter en CSV* diffuse directement depuis `GET /api/v1/hosts/export.csv` ou `GET /api/v1/services/export.csv` par blocs paginés par curseur jusqu'à **50 000** lignes, en respectant tous les filtres actifs, le périmètre contact, le masquage des secrets selon le rôle et la neutralisation CWE-1236 des formules de tableur. Lorsque le plafond de sécurité de 50 000 lignes est atteint, le serveur renvoie `X-Export-Truncated: true` et la console affiche un avertissement invitant à affiner les filtres. L'export reste annulable en cours de téléchargement ou automatiquement au changement de page.

## Indicateurs métier, maintenances et commentaires

### Indicateurs métier : arbre logique et simulateur d'incidents

La page *Indicateurs métier* transforme l'écriture de règles `bp_rule` en un atelier de modélisation interactif :

- **Arbre logique visuel et simulateur d'incidents** : après un clic sur *Évaluer en direct* (`POST /api/v1/bp-rules/preview`), *Arbre logique visuel et simulateur d’incidents* représente les portes imbriquées `AND`, `OR`, `NOT` et de quorum (`N of:`) avec le décompte `OK` en direct et des feuilles cliquables ouvrant le panneau *Détail*.
- **Simulation locale de bascule (What-If)** : cliquez sur la bascule d'une feuille (`LIVE` / *Simulé*) pour faire tourner son état local dans l'ordre `LIVE → CRITICAL → WARNING → OK` et vérifier le quorum sans modifier les états réels. Les surcharges actives signalent les branches touchées par un badge *Simulé* et s'effacent en un clic via *Réinitialiser la simulation*.
- **Sélecteur de références en direct et mise en brouillon** : cliquez sur *Insérer un hôte / service* pour rechercher des hôtes et services réels et les insérer au curseur, cliquez sur *Éditer / Simuler* sur une ligne d'*Indicateurs métier en service* pour la charger dans *Construire une règle*, puis cliquez sur *Mettre en brouillon* pour envoyer le bloc `.cfg` généré dans *Brouillons* (`POST /api/v1/config/drafts`).

### Maintenances et commentaires : frise Gantt et actions groupées

*Maintenances et commentaires* associe les tableaux d'annotations à une frise chronologique des maintenances :

- **Frise Gantt des maintenances 24h / 7d** : la *Frise des maintenances* affiche les fenêtres qui se chevauchent sur un horizon commutable de `24h` ou `7d` avec un repère vertical *Maintenant*, des barres colorées *Actif*, *Planifié* et *Terminé*, des infobulles au survol ou au focus et l'inspection au clic. Les pastilles de statut avec compteurs filtrent la vue sur *Tout*, *Actif*, *Planifié*, *Terminé* ou *Annulé*.
- **Modales de création directe** : les opérateurs peuvent cliquer sur *Planifier une maintenance* ou *Ajouter un commentaire* depuis l'en-tête avec recherche dynamique d'hôtes et de services.
- **Expiration d'acquittement et actions groupées confirmées** : les acquittements actifs affichent les badges *Jusqu’au retour à la normale* et *Persistant* ainsi que le compte à rebours d'expiration (*Expire dans …* / *Expiré*). Sélectionnez plusieurs lignes pour exécuter *Annuler la sélection* (maintenances actives ou planifiées uniquement) ou *Retirer la sélection* (commentaires et acquittements) après confirmation, avec concurrence bornée.

## Historique, Météo des services et console Livestatus

### Analyse de l'Historique et audit

*Historique et audit* offre une recherche paginée par curseur dans *Changements d’état*, *Notifications* et (pour les administrateurs) *Journal d’audit* :

- **Plages rapides et filtres d'état** : filtrez chaque onglet avec les plages synchronisées dans l'URL (`1h`, `6h`, `24h`, `7d`, `30d`, *Tout*), filtrez *Changements d’état* et *Notifications* par état (`CRITICAL`, `WARNING`, `DOWN`, `UNREACHABLE`, `UNKNOWN`, `OK`, `UP`), et isolez `HARD` ou `SOFT` sur *Changements d’état*. Cliquez sur une ligne de sortie pour afficher le message complet et le numéro de tentative.
- **Suivi de livraison des notifications** : *Notifications* affiche un badge *Livrée* ou *Échec* à côté de l'état, du contact et de la colonne *Commande* exécutée par le Reactionner.
- **Détails JSON d'audit dépliables** : sur le *Journal d’audit*, filtrez la page courante par *Acteur* ou *Action* et cliquez sur une cellule de détails pour afficher les champs structurés clé/valeur et le JSON mis en forme.

### Météo des services à l'échelle NOC

*Météo des services* regroupe la santé du parc par realm, groupe d'hôtes, groupe de services ou niveau d'impact métier (`BI 5`–`BI 0`) pour les écrans NOC :

- **Bandeau météo cliquable** : filtrez les tuiles en un clic sur *Orage*, *Couvert*, *Éclaircies* ou les tuiles saines (ainsi que *En attente* le cas échéant), avec le décompte en direct de chaque catégorie.
- **Recherche, tri, inspection rapide et densité** : combinez la recherche par nom synchronisée dans l'URL, le bouton *Problèmes uniquement* et le tri (*Le pire d’abord*, *Causes racines*, *Santé %*, *Nom*). Chaque tuile dispose d'un bouton d'inspection en coin ouvrant l'Inspecteur de groupe sans quitter la grille, et la densité *Compact* / *Confortable* est conservée dans `localStorage`.

### Atelier de requêtes Livestatus

La page *Livestatus* transforme les requêtes LQL en un véritable atelier interactif respectant votre rôle et votre périmètre contact :

- **Exécution rapide et Aide au schéma LQL** : appuyez sur `Ctrl+Enter` (`Cmd+Enter` sur macOS) pour lancer la requête, ou dépliez *Aide au schéma LQL* pour parcourir 8 tables (`hosts`, `services`, `hostgroups`, `servicegroups`, `contacts`, `downtimes`, `comments`, `status`) et insérer en un clic des colonnes et extraits `Filter:` / `Stats:` / `Limit:`.
- **Historique persistant des requêtes** : *Historique* conserve les 15 dernières requêtes dans `localStorage` avec nombre de lignes, temps d'exécution et horodatage — cliquez une entrée pour la recharger, ou videz la liste avec *Effacer l’historique*.
- **Export, filtrage, tri et inspection** : téléchargez les résultats via *Exporter en CSV* (protégé contre les formules) ou *Exporter en JSON*, filtrez instantanément les lignes retournées côté client, triez chaque colonne (`aria-sort`), basculez entre *Vue en tableau* et *Vue JSON* et cliquez sur les cellules hôte/service détectées automatiquement pour ouvrir le panneau *Détail*.

## Packs, Découverte, Exploitation et Utilisateurs

### Packs de supervision

- **Composition des objets et filtres de statut** : chaque carte de pack résume les objets `.cfg` fournis (commandes, modèles déclarés avec `register 0`, services, hôtes, règles de découverte et déclencheurs) avec un filtre *Tout* / *Installé* / *Disponible*, les catégories et la recherche.
- **Diff avant réinstallation et liens post-installation** : cliquer sur *Réinstaller* ouvre la fenêtre *Réinstaller le pack de supervision*, qui charge le fichier installé `packs/pack-<name>.cfg` et affiche un diff colorisé avec le décompte d'ajouts/suppressions avant d'écraser le fichier et de recharger l'Arbiter. Après installation, le bandeau de confirmation propose les liens directs *Ouvrir dans l’éditeur de configuration* et *Aller à la découverte*.

### Découverte réseau

- **Quatre onglets synchronisés dans l'URL** : passez proprement entre *Analyse réseau*, *Sources planifiées* (avec badges *Activé*/*Désactivé*, intervalle de synchronisation et indicateur d'exécution par source), *Analyseur d’hôte* et *Règles et import JSON*, l'onglet actif restant dans l'URL.
- **Profils de ports et sélection d'hôtes** : choisissez un des *Profils de ports :* TCP en un clic (*Web*, *Linux / Infra*, *Bases de données*, profil Windows), puis cochez uniquement les hôtes voulus dans *Résultats de l’analyse* pour filtrer dynamiquement l'aperçu `.cfg` généré.
- **Aperçu des différences et brouillons** : cliquez sur *Voir les différences* pour comparer le `.cfg` généré au fichier cible existant, vérifiez avec *Valider à l’essai*, préparez en revue avec *Préparer en brouillon* ou écrivez directement avec *Appliquer à la configuration*.

### Exploitation et maintenance

- **Absences de contacts** : sélectionnez un contact via la liste déroulante avec recherche alimentée par les contacts compilés, choisissez une durée rapide (`30m`, `2h`, `8h`, `24h` ou *Personnalisé*) et filtrez le tableau avec *En cours seulement*.
- **Tube de commandes externes et Catalogue des commandes** : ouvrez le *Catalogue des commandes* consultable de 19 commandes (hôtes, services, contacts et notifications), exécutez sur `POST /api/v1/commands/raw` avec `Ctrl+Enter`, appuyez-vous sur les modèles préremplis avec de vrais hôtes/services du cluster ou cliquez une ligne de *Commandes récentes* pour la recharger.
- **Répartition du stockage et purge sécurisée** : *Conservation des données et agrégation horaire* affiche les compteurs en direct des six tables de télémétrie — dont `output_dictionary` (*Dictionnaire de sorties*) — ainsi qu'une barre empilée *Répartition des lignes en base* (`perfdata_points`, `perfdata_hourly`, `state_history`, `notifications`, `audit_log`, `output_dictionary`). Un clic sur *Agréger et purger maintenant* ouvre la modale *Confirmer la consolidation et la purge* présentant la politique effective réelle du serveur (`effective_policy`) ainsi que vos éventuelles surcharges *Modifier les durées*, avec un avertissement dès qu'une surcharge est plus courte que la politique du serveur.
- **Simulateur de routage des notifications** (`POST /api/v1/notifications/simulate`) : dans la section *Simulateur de routage des notifications et diagnostic d’envoi* (aussi accessible en un clic via le bouton *Simuler les alertes* sur chaque fiche hôte ou service), tout utilisateur `viewer`+ peut simuler un hôte ou un service (*Type de cible*, *Hôte cible*, *Service cible*, *État simulé*, *Type de notification*, *N° de notification (escalade)* et le champ optionnel *À la date/heure (facultatif — tester hors astreinte ou absence)*) en cliquant sur *Simuler le routage* sans modifier l'état réel. Le verdict détaille chaque filtre de suppression au niveau de l'objet (`notifications_disabled`, `in_downtime`, `acknowledged`, `flapping`, `is_impact`, `host_down`, `dependency_suppressed`, `outside_notification_period`, `first_notification_delay`, `state_option_not_enabled`, `problems_held`, `no_eligible_contacts`), liste les *Escalades correspondantes :* et détaille chaque contact résolu (*Éligible* / *Bloqué*, *Motifs et filtres* tels que `contact_downtime`, `outside_contact_period`, `min_business_impact`, `option_mismatch`, `minimum_importance`, ainsi que les *Voies et commandes de notification*, avec arguments de commande masqués pour les non-administrateurs).
- **Test d'envoi d'alerte en direct** (`POST /api/v1/admin/notifications/test`) : juste sous le simulateur, les administrateurs peuvent cliquer sur *Envoyer une alerte test* sur une ligne de contact éligible ou remplir le formulaire dédié (*Contact cible*, *Canal (facultatif)*, *Message de test personnalisé (facultatif)*) pour envoyer une alerte synthétique `[FUSHINBAN TEST]` exclusivement via des canaux intégrés compilés et protégés contre SSRF (`notify_log`, `notify_webhook` ou `notify_smtp`, routés via `netguard.SafeDialer` — aucun binaire externe ni shell arbitraire n'est autorisé). Chaque essai est journalisé dans l'audit sous `TEST_NOTIFICATION` et renvoie le statut d'envoi, le canal et la commande résolus, la latence mesurée ainsi que la sortie ou l'erreur nettoyée ; les comptes non administrateurs voient un bandeau lecture seule tout en conservant l'accès complet au simulateur.

### Utilisateurs et droits

- **Cartes de rôle cliquables et recherche** : cliquez sur les cartes KPI `admin`, `operator` ou `viewer` pour filtrer les comptes par rôle, en combinaison avec la recherche par identifiant, nom affiché ou contact.
- **Colonne d'édition de configuration et aperçu du périmètre effectif** : la colonne *Édition config* affiche d'un coup d'œil *Complet (Admin)* ou *Éditeur config*. Dans la fenêtre de création ou d'édition, *Contact associé (facultatif)* propose une liste avec recherche issue des contacts compilés (avec alerte si le contact saisi n'existe pas dans la configuration), désactive automatiquement *Édition déléguée de la configuration* pour les comptes `admin` ou sans contact avec explication, et affiche en direct le résumé *Périmètre effectif*.

## Graphe d'impact interactif et détection de dérive

*Topologie et graphe* réunit la santé en direct du cluster et un explorateur causal interactif alimenté par `GET /api/v1/impact-graph` :

![Graphe d’impact interactif de la Console web avec filtres realm et problèmes uniquement, recherche de nœud, mini-carte et couches causales jusqu’au service métier](console:impact "Topologie et graphe → Graphe d'impact suit une panne via les liens de parenté, dépendances de service et bp_rule avec filtres realm/problèmes uniquement, recherche de nœud, Ajuster et mini-carte.")

- **Clic pour inspecter et ajustement automatique** : un clic sur un nœud l'ouvre dans le panneau *Détail* ancré avec un halo de sélection sur le canevas (`Ctrl+Click` ouvre la fiche complète de l'hôte ou du service). Le graphe s'ajuste automatiquement au chargement ; cliquez sur *Ajuster* à tout moment pour recentrer.
- **Recherche de nœud et mini-carte** : tapez dans *Chercher un nœud…* puis appuyez sur `Enter` / `Shift+Enter` (ou les flèches précédent/suivant) pour centrer et surligner les nœuds correspondants dans les grands graphes. Activez *Mini-carte* dans la barre d'outils pour cliquer ou glisser sur l'ensemble de la topologie.
- **Filtres synchronisés dans l'URL et légende des liens** : filtrez le sous-graphe par *Racine :*, *Rayon :*, *Nœuds max. :*, *Realm :* (`realm`) ou *Problèmes uniquement* (`problems_only`) — tous ces filtres sont conservés dans l'URL. La légende distingue les liens de parenté, les liens `bp_rule` et les *Dépendance de service* en pointillés, en plus de la *Liste accessible des nœuds* pour la navigation clavier.
- **Badges `DRIFT`, télémétrie p95 des démons et resynchronisation en un clic** : dans l'onglet *6 démons*, chaque carte de démon expose la télémétrie SRE en fenêtre glissante et les diagnostics de synchronisation :
  - **Pollers** : pastille *exéc p95* affichant le 95e centile d'exécution sur 1 min et 5 min (`exec_p95_ms`, `exec_p95_5m_ms`), pastille *timeouts (1 min)* (`timeouts_1m`) et barre de progression *Emplacements workers* comparant les contrôles en cours (`checks_in_flight`) au plafond `max_slots`.
  - **Schedulers** : pastille *latence p95* affichant le 95e centile de retard d'ordonnancement sur 1 min et 5 min (`latency_p95_ms`, `latency_p95_5m_ms`) et pastille *en retard* (`overdue_checks`) pour les contrôles actifs ayant dépassé leur échéance.
  - **Dérive satellite et resynchronisation ciblée** : tout démon dont le `config_hash` diffère de celui de l'Arbiter actif affiche un badge ambre `DRIFT` (avec bandeau récapitulatif et compteur sur l'onglet). Les tentatives répétées de resynchronisation affichent une pastille *essai sync* (`needs_config_streak`) accompagnée d'un encadré *Dernière erreur de diffusion de configuration :* (`last_push_error`). Les administrateurs disposent d'un bouton *Resynchroniser* en un clic sur chaque démon non Arbiter (`POST /api/v1/topology/daemons/{name}/resync`) qui contourne les délais de backoff pour pousser immédiatement sa tranche de configuration (ou mettre en file une synchronisation immédiate pour un satellite DMZ passif) et consigne une entrée d'audit `RESYNC_DAEMON`.

## Tableaux de bord

La page *Tableaux de bord* permet à chaque opérateur et chaque équipe de composer des vues NOC sur mesure à partir de 4 modèles et 6 types d'éléments (*Statut*, *Problèmes*, *Mesures*, *Événements*, *Respect des SLA* et *Note*), de les éditer visuellement avec Annuler/Rétablir ou en JSON `version: 2` (*En texte*), d'afficher un élément en grand, de piloter la fréquence d'actualisation ou la rotation TV en mode mural, de surcharger périmètre et période via l'URL et de partager par groupe de contacts.

![Tableau de bord libre Global NOC Control Room avec indicateurs globaux, causes racines actives, courbe de latence HTTP avec badges de seuils et santé par realm](console:dashboards "Tableau de bord libre sur 12 colonnes réunissant indicateurs du parc, groupes de symptômes actifs, courbe de latence HTTP multi-séries avec badges de seuils cliquables et santé par realm.")

Lisez le [guide des tableaux de bord](./dashboards.md) pour l'édition visuelle, la rotation TV en mode mural, la spécification JSON complète, des recettes prêtes à coller et les scripts d'automatisation `/api/v1/views`.

## Avec une grande installation

Ce qui compte et regroupe toute l'installation est précalculé par le Broker, et relu au plus toutes les 5 secondes (ou moins souvent quand la requête est longue). Les tableaux de bord et vues Explorateur ouverts sur des dizaines d'écrans partagent ce même calcul en cache. À l'échelle de 250 000 services, la descente de filtres PostgreSQL `LastStateChanges`, l'évaluation SLA par lots avec cache `config_hash`, le filtrage SSE par contact sans désérialisation, les chemins rapides Livestatus `StatesOnly` + instantané et la descente du périmètre contact en base sur les maintenances, commentaires et acquittements maintiennent la réactivité des écrans. Voyez [Chemins rapides de requête et de périmètre à 250 000 services](./scaling.md#chemins-rapides-de-requête-et-de-périmètre-à-250-000-services) pour les détails d'architecture. Après une commande, son effet apparaît en quelques secondes.
