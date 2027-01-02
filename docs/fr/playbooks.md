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

1. Pour prendre en charge un symptôme multi-hôtes, cliquez sur *Tout acquitter* (ou *Tout mettre en maintenance* pendant l'intervention) en indiquant le numéro de ticket. Activez `sticky` pour que l'acquittement disparaisse automatiquement au rétablissement.
2. Cliquez sur *Copier le résumé* dans l'Inspecteur d'objet pour coller l'état, les indices de diagnostic et le lien direct dans votre salon d'incident ou votre ticket.
3. Pour les pannes complexes, ouvrez *Topologie et graphe* → *Graphe d’impact* et filtrez par nœud *Racine* pour vérifier quels services métier sont impactés.

### Minute 4–5 : Vérifier le rétablissement et boucler

1. Après correction sur le serveur concerné, cliquez sur *Contrôler* (ou *Forcer un contrôle*) pour confirmer le retour à la normale sans attendre le prochain `check_interval`.
2. Consultez *Historique et audit* pour vérifier que les alertes sont bien parties (et repérer d'éventuelles notifications non confirmées après une coupure réseau).
3. Consultez *Rapports et SLA* → *Respect des SLA* pour évaluer la consommation restante du budget d'erreur du service touché.

## Raccourcis clavier

Naviguez dans la Console web sans quitter le clavier :

| Contexte | Raccourci | Action |
| --- | --- | --- |
| Partout | `Ctrl+K` ou `Cmd+K` | Ouvrir ou fermer la *Recherche rapide* (pages, hôtes et services) |
| Partout (hors champ texte) | `/` | Ouvrir la *Recherche rapide* |
| Partout (hors champ texte) | `?` | Ouvrir l'aide-mémoire des raccourcis clavier |
| Fenêtre de recherche rapide | `ArrowUp` / `ArrowDown` | Parcourir les pages, hôtes et services trouvés |
| Fenêtre de recherche rapide | `Enter` | Ouvrir le résultat sélectionné |
| Recherche rapide / boîtes de dialogue | `Esc` | Fermer la fenêtre active et rendre le focus |
| Panneau de détail (Inspecteur) | `Esc` | Fermer le panneau latéral *Détail* |
| Panneau de détail / Explorateur | *Précédent* du navigateur (`Alt+Left`) | Revenir à l'objet, symptôme ou niveau d'Explorateur précédent |
| Éditeur de tableau (coin de taille) | `ArrowLeft` / `ArrowRight` | Réduire ou élargir l'élément ciblé d'une colonne (`2`–`12`) |
| Éditeur de tableau (coin de taille) | `ArrowUp` / `ArrowDown` | Réduire ou agrandir la hauteur d'un cran (`80px`, `0` = auto) |
| Éditeur de fichier de config | `Tab` | Insérer 2 espaces au curseur |
| Éditeur de fichier de config | `Esc` | Quitter la zone d'édition |

### Astuces avancées

- **Partager exactement une vue par URL** : *Explorateur*, *Problèmes racines*, *Hôtes*, *Services*, *Configuration* et *Tableaux de bord* (`?scope=...&range=...`) reflètent leur état dans l'URL. Envoyez l'adresse telle quelle.
- **Enregistrer des filtres récurrents** : Utilisez *Filtres enregistrés* sur les listes pour mémoriser les filtres de votre équipe (par exemple `realm=Europe` + `unhandled=true`) en un clic.
- **Épingler une vue dans un tableau** : Cliquez sur *Ajouter à un tableau de bord* depuis *Explorateur* ou *Problèmes racines* pour transformer le filtre courant en élément dynamique.
- **Dédier un écran mural** : Activez le *Mode mural* sur *Explorateur*, *Problèmes racines* ou tout *Tableau de bord* pour masquer la navigation sur les écrans NOC.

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

Testez vos expressions en direct avant d'enregistrer sur la page *Indicateurs métier* (`POST /api/v1/bp-rules/preview`).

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
- Utilisez `maintenance_period` pour les créneaux récurrents ou `maintenance_check_command` pour lier automatiquement la maintenance à votre chaîne de déploiement. Voyez [Configurer](./configuration.md#maintenances-planifiées).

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

Fushinban suit la disponibilité en continu, crée un contrôle `SLA` compagnon qui avertit lorsque le budget d'erreur s'épuise et trace la tendance quotidienne dans *Rapports et SLA* → *Respect des SLA*.

> [!TIP]
> Vous pouvez simuler des objectifs SLA sur tout votre parc avant de modifier les fichiers `.cfg` en activant *Simuler un objectif par défaut pour les objets sans SLA* dans *Rapports et SLA* → *Respect des SLA*.
