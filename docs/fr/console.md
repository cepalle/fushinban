# Console web

Du chiffre affiché au mur jusqu'à la ligne de sortie qui l'explique. Tout ce qui s'affiche dans la Console web est cliquable, se met à jour en direct par Server-Sent Events (SSE) et respecte votre rôle ainsi que votre périmètre contact.

## Navigation globale et outils de travail

La barre supérieure et le pied de la barre latérale restent accessibles sur les 19 pages :

- **Pastille de flux SSE** (`LIVE SSE` / `RECONNECTING` / `DISCONNECTED`) : indique si le navigateur reçoit les événements en direct ou bascule sur un rafraîchissement périodique.
- **Badge des problèmes non traités** : compteur rouge à côté de *Problèmes racines* (et dans le titre de l'onglet) donnant le nombre de causes racines non acquittées et hors maintenance.
- **Recherche rapide** (`Ctrl+K`, `Cmd+K` ou `/`) : sautez vers n'importe quelle page, hôte ou service avec les flèches et `Enter`.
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
| *Problèmes racines* | Causes racines triées par impact métier réel, regroupées par symptôme, contrôle, hôte, groupe ou realm, ou listées *Un par un*, avec actions groupées et export CSV |
| *Explorateur* | Descente hiérarchique par realms, groupes d'hôtes, groupes de services, impacts métier, contrôles, hôtes et services en *Carrés*, *Cartes* ou *Lignes* |
| *Console d’événements* | Bac unifié épinglant les problèmes racines ouverts en haut devant les changements d'état et notifications paginés, avec acquittement groupé |
| *Hôtes* | Inventaire paginé des hôtes avec accessibilité, filtres realm et groupe d'hôtes, et sélection multiple (*Recontrôler*, *Acquitter*, *Mettre en maintenance*) |
| *Services* | Inventaire paginé des contrôles actifs, passifs et `bp_rule` avec filtre *Règles métier seulement* et actions groupées |
| *Maintenances et commentaires* | Vue globale des maintenances actives ou prévues, commentaires opérateur et acquittements en cours avec annulation ou suppression en un clic |

### Analyser

| Page | Rôle |
| --- | --- |
| *Tableaux de bord* | Tableaux libres sur 12 colonnes avec 4 modèles, 6 types d'éléments, éditeur JSON, surcharges URL de périmètre/période et partage par groupe de contacts. Voyez [Tableaux de bord](./dashboards.md) |
| *Météo des services* | Tuiles météo synthétiques (*Orage*, *Couvert*, *Éclaircies*, sain) regroupées par realm, groupe d'hôtes, groupe de services ou impact métier |
| *Indicateurs métier* | Constructeur *Construire une règle* pour écrire, normaliser, tester en direct (`POST /api/v1/bp-rules/preview`) et mettre en brouillon des services `bp_rule`, avec liste des indicateurs actifs |
| *Topologie et graphe* | Deux onglets : *6 démons* (santé Arbiter/Scheduler/Poller/Reactionner/Receiver/Broker, synchronisation `config_hash`, alertes retenues ou non confirmées) et *Graphe d’impact* (DAG interactif zoomable + *Liste accessible des nœuds* au clavier) |
| *Historique et audit* | *Changements d’état*, *Notifications* et (pour les administrateurs) *Journal d’audit* paginés avec recherche sur hôtes, auteurs, actions et sorties |
| *Rapports et SLA* | Quatre onglets : *Disponibilité* (calcul Nagios 4, option *Inclure les états SOFT*), *Résumé des alertes*, *Histogramme* (transitions par heure ou par jour) et *Respect des SLA* (tendance quotidienne, budget d'erreur, export CSV et simulation d'objectif par défaut) |

![Graphe d'impact de la Console web, d'une passerelle de paiement en panne au service de commande](console:impact "Topologie et graphe → Graphe d'impact suit une panne de la cause racine à travers les impacts sans alerte jusqu'au service métier composite.")

### Configurer

| Page | Rôle |
| --- | --- |
| *Configuration* | Atelier de configuration avec *Recharger l’Arbiter* et six onglets : *Fichiers* (verrou SHA optimiste, historique en diff, retour arrière en un clic), *Formulaires* (formulaires guidés, origine d'héritage, modification groupée), *Brouillons* (valider, soumettre, approuver et appliquer), *Validation d’essai*, *Import* et *Objets compilés* |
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
  - Sortie en direct, courbes de performance avec seuils warning/critical et notes/liens issus de la [configuration](./configuration.md#liens-et-notes-pour-les-opérateurs).

Depuis l'Inspecteur d'objet, vous pouvez cliquer sur *Contrôler*, *Acquitter*, *Maintenance*, ouvrir la *Page complète* ou cliquer sur *Copier le résumé* pour copier l'état, le diagnostic et le lien direct en texte brut pour un ticket ou une messagerie.

> [!NOTE]
> Les résultats du diagnostic automatique sont des indices corrélés à partir des états en direct, événements récents, seuils et historique de configuration. Vérifiez toujours sur la machine cible avant toute action destructive.

![Page d'un service dans la Console web, avec son état, ses actions et une courbe de latence](console:service "Page complète d'un service avec état courant, interrupteurs d'exécution, barre de commandes et courbe de performance interactive avec zoom et export CSV.")

## Répondre à beaucoup de problèmes à la fois

*Problèmes racines* regroupe les pannes ayant le même symptôme : le même contrôle produisant le même type de sortie. Un serveur NTP qui s'arrête devient une seule ligne au lieu de trois cents. Vous pouvez aussi regrouper par *Contrôle*, *Hôte*, *Groupe d’hôtes*, *Groupe de services*, *Realm*, ou afficher *Un par un*.

![Page des problèmes de la Console web : deux causes, chacune avec les hôtes et services qu'elle touche](console:problems "Problèmes racines isole chaque cause avec ses impacts aval silencieux et permet d'ouvrir le panneau latéral ou d'agir sur tout un groupe de symptômes.")

- **Actions de groupe** : *Tout acquitter* et *Tout mettre en maintenance* appellent `POST /api/v1/commands/problems` sur tout le groupe filtré. Les acquittements gèrent les options `sticky`, `persistent`, `notify` et `include_acknowledged` ; les maintenances durent 2 heures par défaut ou sur une fenêtre personnalisée. Chaque objet reçoit néanmoins sa propre commande auditée et alerte normalement. Une action groupée couvre jusqu'à **5 000** problèmes (affinez les filtres au-delà).
- **Export CSV** : *Exporter en CSV* télécharge jusqu'à 5 000 problèmes racines correspondants pour les rapports ou bilans post-incident.
- **Épingler sur un tableau de bord** : *Ajouter à un tableau de bord* enregistre le regroupement et le périmètre actifs directement dans un tableau de bord modifiable.

## Tableaux de bord

La page *Tableaux de bord* permet à chaque opérateur et chaque équipe de composer des vues sur mesure à partir de 4 modèles et 6 types d'éléments (*Statut*, *Problèmes*, *Mesures*, *Événements*, *Respect des SLA* et *Note*), de les éditer visuellement ou en JSON `version: 2` (*En texte*), de surcharger périmètre et période par lecteur via l'URL et de les partager par groupe de contacts.

Lisez le [guide des tableaux de bord](./dashboards.md) pour la spécification JSON complète, des recettes prêtes à coller et les scripts d'automatisation `/api/v1/views`.

## Avec une grande installation

Ce qui compte et regroupe toute l'installation est précalculé par le Broker, et relu au plus toutes les 5 secondes (ou moins souvent quand la requête est longue). Les tableaux de bord et vues Explorateur ouverts sur des dizaines d'écrans partagent ce même calcul en cache. Après une commande, son effet apparaît en quelques secondes.
