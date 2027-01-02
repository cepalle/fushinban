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
- **Filtres enregistrés** (*Filtres enregistrés*) : mémorisez la recherche, le périmètre et le tri courants sur *Explorateur*, *Problèmes racines*, *Hôtes* ou *Services* pour vous-même, ou partagez-les avec tout le monde (administrateurs).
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
| *Hôtes* | Inventaire paginé des hôtes avec accessibilité, filtres realm et groupe d'hôtes, et sélection multiple (*Recontrôler*, *Acquitter*, *Mettre en maintenance*) |
| *Services* | Inventaire paginé des contrôles actifs, passifs et `bp_rule` avec filtre *Règles métier seulement* et actions groupées |
| *Maintenances et commentaires* | Vue globale des maintenances actives ou prévues, commentaires opérateur et acquittements en cours avec annulation ou suppression en un clic |

### Analyser

| Page | Rôle |
| --- | --- |
| *Tableaux de bord* | Tableaux libres sur 12 colonnes avec 4 modèles, 6 types d'éléments, Annuler/Rétablir, affichage en grand, fréquence d'actualisation/pause, rotation TV en mode mural, éditeur JSON, surcharges URL et partage par groupe de contacts. Voyez [Tableaux de bord](./dashboards.md) |
| *Météo des services* | Tuiles météo synthétiques (*Orage*, *Couvert*, *Éclaircies*, sain) regroupées par realm, groupe d'hôtes, groupe de services ou impact métier |
| *Indicateurs métier* | Constructeur *Construire une règle* pour écrire, normaliser, tester en direct (`POST /api/v1/bp-rules/preview`) et mettre en brouillon des services `bp_rule`, avec liste des indicateurs actifs |
| *Topologie et graphe* | Deux onglets : *6 démons* (santé Arbiter/Scheduler/Poller/Reactionner/Receiver/Broker, synchronisation `config_hash` avec badges ambre `DRIFT`, alertes retenues ou non confirmées) et *Graphe d’impact* (DAG interactif avec filtres `realm` et `problems_only`, recherche de nœud, *Ajuster*, mini-carte et *Liste accessible des nœuds*) |
| *Historique et audit* | *Changements d’état*, *Notifications* et (pour les administrateurs) *Journal d’audit* paginés avec recherche sur hôtes, auteurs, actions et sorties |
| *Rapports et SLA* | Quatre onglets synchronisés dans l'URL : *Disponibilité* (calcul Nagios 4, option *Inclure les états SOFT*), *Résumé des alertes*, *Histogramme* (transitions par heure ou par jour) et *Respect des SLA* (barres mesuré/objectif quotidiennes, budget d'erreur, liens *Incidents* → *Historique*, export CSV et simulation d'objectif par défaut) |

### Configurer

| Page | Rôle |
| --- | --- |
| *Configuration* | Atelier de configuration avec *Recharger l’Arbiter* et six onglets : *Fichiers* (*Écrire* / *Aperçu des différences*, validation à blanc *Valider*, `Ctrl+S`, insertion de blocs, saut direct à la ligne en erreur, retour arrière confirmé avec *Diff. vs actuelle*), *Formulaires* (formulaires guidés, origine d'héritage, modification groupée), *Brouillons* (diffs colorisés, valider, soumettre, approuver et appliquer), *Validation d’essai*, *Import* et *Objets compilés* (saut *Ouvrir le fichier source*) |
| *Packs de supervision* | Parcourez les 15 packs intégrés (et vos packs `--packs-dir`), prévisualisez chaque `.cfg` avant installation et installez ou réinstallez en un clic (administrateurs) |
| *Découverte* | Trois panneaux pour les administrateurs : *Lancer une analyse* (scan CIDR/ports, règles et aperçu `.cfg`), *Sources d’inventaire planifiées* (état `define fushinban_source`, écarts, *Lancer* et révision des brouillons) et *Analyse d’un hôte* (SNMPv2c / WinRM) |

### Administrer

| Page | Rôle |
| --- | --- |
| *Exploitation* | *Absences de contacts* (couper les alertes d'une personne en congé), *Commandes externes Nagios et Shinken* (tube brut avec modèles rapides) et *Conservation des données et agrégation horaire* (compteurs SQL, durées TTL et purge à la demande pour les administrateurs) |
| *Livestatus* | *Console de requêtes Livestatus* interactive avec requêtes prêtes (*Hôtes en problème racine*, *Services CRITICAL ou WARNING*, *Services à règle métier*, *Nombre de services par état*, *État du cluster*) et *Vue en tableau* / *Vue JSON* |
| *Utilisateurs et droits* | Gestion des comptes réservée aux administrateurs : créer, modifier ou supprimer un compte, choisir le rôle `viewer`/`operator`/`admin`, lier un `contact_name` et accorder l'édition déléguée |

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

## Triage d'incidents au clavier et actions groupées

*Problèmes racines* regroupe les pannes ayant le même symptôme : le même contrôle produisant le même type de sortie. Un serveur NTP qui s'arrête devient une seule ligne au lieu de trois cents. Vous pouvez aussi regrouper par *Contrôle*, *Hôte*, *Groupe d’hôtes*, *Groupe de services*, *Realm*, ou afficher *Un par un*.

![Page Problèmes racines de la Console web avec le panneau latéral Détail et diagnostic, la sourdine rapide et la courbe de perte de paquets avec seuils](console:problems "Problèmes racines isole chaque cause avec ses raccourcis de triage clavier, ses bordures d'urgence, sa sourdine en un clic et le panneau Détail et diagnostic ancré.")

- **Triage d'incidents au clavier** : sur *Problèmes racines* comme sur la *Console d’événements*, appuyez sur `j` et `k` pour déplacer la sélection, `Enter` pour ouvrir la ligne active dans le panneau *Détail*, `a` pour acquitter, `d` pour planifier une maintenance et `r` pour forcer un recontrôle (rôles opérateur/admin uniquement ; inactif dans les champs texte et modales).
- **Sourdine rapide en un clic** : cliquez sur *Sourdine* sur une ligne de problème ou dans l'Inspecteur d'objet pour poser un acquittement persistant à expiration (`30m`, `2h` ou `8h`, paramètre `expire_time` de `POST /api/v1/commands/acknowledge`) sans ouvrir de formulaire.
- **Bordures d'urgence et fraîcheur StateAge** : les problèmes non traités `CRITICAL`/`DOWN`, `WARNING` et `UNKNOWN` affichent une bordure gauche très contrastée tandis que les éléments déjà traités s'effacent visuellement. `StateAge` met en relief les incidents frais (`< 15m`) face aux problèmes récents (`15m` à `24h`) et chroniques (`>= 24h`) afin de repérer immédiatement les nouvelles pannes.
- **Actions groupées unifiées sur la Console d'événements** : sélectionnez plusieurs lignes dans la *Console d’événements* pour lancer *Recontrôler*, *Acquitter* ou *Mettre en maintenance* avec déduplication automatique des cibles pour ne pas envoyer deux fois la même commande.
- **Actions de groupe** : *Tout acquitter* et *Tout mettre en maintenance* appellent `POST /api/v1/commands/problems` sur tout le groupe filtré. Les acquittements gèrent les options `sticky`, `persistent`, `notify` et `include_acknowledged` ; les maintenances durent 2 heures par défaut ou sur une fenêtre personnalisée. Chaque objet reçoit néanmoins sa propre commande auditée et alerte normalement. Une action groupée couvre jusqu'à **5 000** problèmes (affinez les filtres au-delà).
- **Export CSV et épinglage** : *Exporter en CSV* télécharge jusqu'à 5 000 problèmes racines correspondants, et *Ajouter à un tableau de bord* enregistre le regroupement et le périmètre actifs directement dans un tableau de bord modifiable.

## Graphe d'impact interactif et détection de dérive

*Topologie et graphe* réunit la santé en direct du cluster et un explorateur causal interactif alimenté par `GET /api/v1/impact-graph` :

![Graphe d’impact interactif de la Console web avec filtres realm et problèmes uniquement, recherche de nœud, mini-carte et couches causales jusqu’au service métier](console:impact "Topologie et graphe → Graphe d'impact suit une panne via les liens de parenté, dépendances de service et bp_rule avec filtres realm/problèmes uniquement, recherche de nœud, Ajuster et mini-carte.")

- **Clic pour inspecter et ajustement automatique** : un clic sur un nœud l'ouvre dans le panneau *Détail* ancré avec un halo de sélection sur le canevas (`Ctrl+Click` ouvre la fiche complète de l'hôte ou du service). Le graphe s'ajuste automatiquement au chargement ; cliquez sur *Ajuster* à tout moment pour recentrer.
- **Recherche de nœud et mini-carte** : tapez dans *Chercher un nœud…* puis appuyez sur `Enter` / `Shift+Enter` (ou les flèches précédent/suivant) pour centrer et surligner les nœuds correspondants dans les grands graphes. Activez *Mini-carte* dans la barre d'outils pour cliquer ou glisser sur l'ensemble de la topologie.
- **Filtres synchronisés dans l'URL et légende des liens** : filtrez le sous-graphe par *Racine :*, *Rayon :*, *Nœuds max. :*, *Realm :* (`realm`) ou *Problèmes uniquement* (`problems_only`) — tous ces filtres sont conservés dans l'URL. La légende distingue les liens de parenté, les liens `bp_rule` et les *Dépendance de service* en pointillés, en plus de la *Liste accessible des nœuds* pour la navigation clavier.
- **Badges `DRIFT` du cluster** : dans l'onglet *6 démons*, tout démon dont le `config_hash` diffère de celui de l'Arbiter actif affiche un badge ambre `DRIFT` (avec bandeau récapitulatif et compteur sur l'onglet) afin de détecter aussitôt un écart après rechargement.

## Tableaux de bord

La page *Tableaux de bord* permet à chaque opérateur et chaque équipe de composer des vues NOC sur mesure à partir de 4 modèles et 6 types d'éléments (*Statut*, *Problèmes*, *Mesures*, *Événements*, *Respect des SLA* et *Note*), de les éditer visuellement avec Annuler/Rétablir ou en JSON `version: 2` (*En texte*), d'afficher un élément en grand, de piloter la fréquence d'actualisation ou la rotation TV en mode mural, de surcharger périmètre et période via l'URL et de partager par groupe de contacts.

![Tableau de bord libre Global NOC Control Room avec indicateurs globaux, causes racines actives, courbe de latence HTTP avec badges de seuils et santé par realm](console:dashboards "Tableau de bord libre sur 12 colonnes réunissant indicateurs du parc, groupes de symptômes actifs, courbe de latence HTTP multi-séries avec badges de seuils cliquables et santé par realm.")

Lisez le [guide des tableaux de bord](./dashboards.md) pour l'édition visuelle, la rotation TV en mode mural, la spécification JSON complète, des recettes prêtes à coller et les scripts d'automatisation `/api/v1/views`.

## Avec une grande installation

Ce qui compte et regroupe toute l'installation est précalculé par le Broker, et relu au plus toutes les 5 secondes (ou moins souvent quand la requête est longue). Les tableaux de bord et vues Explorateur ouverts sur des dizaines d'écrans partagent ce même calcul en cache. Après une commande, son effet apparaît en quelques secondes.
