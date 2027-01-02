// SPDX-License-Identifier: AGPL-3.0-or-later

import type { Catalog } from './i18n';

/**
 * French catalog: the English message, then its translation, under the first file that uses it.
 * `catalog.test.ts` fails when a message is missing, unused, or has lost one of its {values}.
 *
 * Vocabulary: acknowledge = acquitter, check = contrôle, downtime = maintenance (absence for a
 * contact), draft = brouillon, root problem = problème racine, realm = realm.
 */
export const fr = {
  // App.tsx
  'Loading view…': 'Chargement de la vue…',
  'API temporarily unavailable': 'API momentanément indisponible',
  'Reconnecting to the Fushinban Broker. Your session will resume automatically as soon as the API responds.':
    'Reconnexion au Broker Fushinban. Votre session reprendra d’elle-même dès que l’API répondra.',
  'Reconnecting…': 'Reconnexion…',
  'Retry now': 'Réessayer maintenant',
  'Restoring session…': 'Reprise de la session…',
  'Fushinban Console Error': 'Erreur de la console Fushinban',

  // api/requestTimeout.ts
  'The server did not answer within {seconds} s. The action may have been carried out: check before you try again.':
    'Le serveur n’a pas répondu en {seconds} s. L’action a peut-être été effectuée : vérifiez avant de réessayer.',
  'The server did not answer within {seconds} s.': 'Le serveur n’a pas répondu en {seconds} s.',

  // components/BulkActionBar.tsx
  '{count} {objectLabel} selected': '{count} {objectLabel} sélectionné(s)',
  'Bulk Recheck': 'Recontrôler',
  'None of the selected objects has a problem': 'Aucun des objets sélectionnés n’a de problème',
  'Bulk Ack': 'Acquitter',
  'Bulk Downtime': 'Mettre en maintenance',
  Clear: 'Désélectionner',

  // components/BulkActionModal.tsx
  'Bulk Acknowledge': 'Acquitter la sélection',
  'Bulk Schedule Downtime': 'Planifier une maintenance pour la sélection',
  '{count} selected {objectLabel}': '{count} {objectLabel} sélectionné(s)',
  'Bulk downtime duration': 'Durée de la maintenance de la sélection',
  Note: 'Note',
  'Reason or ticket reference...': 'Raison ou numéro de ticket…',
  '{count} selected {objectLabel} already acknowledged.':
    '{count} {objectLabel} de la sélection déjà acquitté(s).',
  '{count} selected {objectLabel} already acknowledged will be left as they are.':
    '{count} {objectLabel} de la sélection déjà acquitté(s) : rien ne changera pour eux.',
  'Acknowledge them again (notifies their contacts again)':
    'Les acquitter de nouveau (prévient encore leurs contacts)',
  'Acknowledge them again': 'Les acquitter de nouveau',
  '{count} selected {objectLabel} without any problem will be skipped.':
    '{count} {objectLabel} de la sélection sans problème seront ignoré(s).',
  Cancel: 'Annuler',
  'Applying…': 'Application…',
  'Apply to {count}': 'Appliquer à {count}',

  // components/CommandModals.tsx
  'Acknowledge Problem': 'Acquitter le problème',
  'Schedule Downtime': 'Planifier une maintenance',
  'Add Operator Comment': 'Ajouter un commentaire',
  'Send Custom Notification': 'Envoyer une notification',
  'Submit Passive Check Result': 'Envoyer un résultat passif',
  'Command failed': 'Échec de la commande',
  'Already acknowledged by {author}.': 'Déjà acquitté par {author}.',
  'Already acknowledged.': 'Déjà acquitté.',
  'The contacts will be notified again.': 'Les contacts seront prévenus de nouveau.',
  'The contacts will not be notified again.': 'Les contacts ne seront pas prévenus de nouveau.',
  'Exit State': 'État de sortie',
  Output: 'Sortie',
  'Perfdata (optional)': 'Données de performance (facultatif)',
  Comment: 'Commentaire',
  'Broadcast (all contacts)': 'Diffuser (tous les contacts)',
  'Forced (ignore downtime/period)': 'Forcer (ignorer maintenances et périodes)',
  Persistent: 'Persistant',
  'Sending…': 'Envoi…',
  Submit: 'Envoyer',

  // components/ConfigFileEditor.tsx
  'Failed to save configuration file': 'Impossible d’enregistrer le fichier de configuration',
  'Failed to delete file': 'Impossible de supprimer le fichier',
  'Rollback failed for revision #{id}': 'Impossible de revenir à la révision nº {id}',
  'Config File Editor and Revisions': 'Éditeur de configuration et révisions',
  'Config File Editor & Revisions': 'Éditeur de configuration et révisions',
  'Edit live Arbiter .cfg files with optimistic locking, dry-run validation, diff preview, hot reload, and confirmed rollback.':
    'Modifiez les fichiers .cfg en service : verrou optimiste, validation à blanc, aperçu des différences, rechargement à chaud et retour arrière confirmé.',
  'Refresh Files': 'Actualiser les fichiers',
  'New .cfg File': 'Nouveau fichier .cfg',

  // components/ErrorBoundary.tsx
  'Something went wrong in this view': 'Cette vue a rencontré un problème',
  'An unexpected rendering error occurred. You can retry rendering this view or reload the console.':
    'Une erreur d’affichage est survenue. Réessayez, ou rechargez la console.',
  'Try Again': 'Réessayer',
  'Reload Console': 'Recharger la console',

  // components/ExtInfoCard.tsx
  'Extended Info & Runbooks': 'Informations et procédures',
  'coords: {coords}': 'coordonnées : {coords}',
  'Notes / Runbook': 'Notes et procédure',

  // components/FilterCombobox.tsx
  '"{value}" is not in the configuration': '« {value} » n’est pas dans la configuration',

  // components/GlobalSearchModal.tsx & components/commandPalette.ts
  Recent: 'Récents',
  'Unhandled Problems': 'Problèmes non traités',
  'Quick Actions': 'Actions rapides',
  Pages: 'Pages',
  'Groups & Realms': 'Groupes et realms',
  action: 'action',
  problem: 'problème',
  page: 'page',
  dashboard: 'tableau de bord',
  realm: 'realm',
  hostgroup: 'groupe d’hôtes',
  servicegroup: 'groupe de services',
  host: 'hôte',
  service: 'service',
  'Toggle Dark / Light Theme': 'Basculer le thème clair / sombre',
  'Toggle full-screen NOC Wall Mode': 'Basculer le mode mural plein écran',
  'Switch language to English': 'Passer la langue en anglais',
  'Switch language to French': 'Passer la langue en français',
  'Switch EN / FR': 'Basculer EN / FR',
  'Toggle sidebar rail': 'Replier ou déplier la barre latérale',
  'Refresh Data': 'Actualiser les données',
  'Reload active monitoring queries': 'Recharger les vues de supervision actives',
  'Host search failed': 'Échec de la recherche d’hôtes',
  'Service search failed': 'Échec de la recherche de services',
  'Problem search failed': 'Échec de la recherche de problèmes',
  'Group search failed': 'Échec de la recherche de groupes',
  'Dashboard search failed': 'Échec de la recherche de tableaux de bord',
  'Global quick search': 'Recherche rapide',
  'Search pages, hosts, and services': 'Chercher une page, un hôte ou un service',
  'Jump to page, host, service, or type >, !, g:, d:, v:…':
    'Aller à une page, un hôte, un service, ou taper >, !, g:, d:, v:…',
  'Searching…': 'Recherche…',
  'Close global search': 'Fermer la recherche',
  'Live object search failed: {error}': 'Échec de la recherche d’objets : {error}',
  'Quick search results': 'Résultats de la recherche rapide',
  'No unhandled root problems match.': 'Aucun problème racine non traité ne correspond.',
  'No pages, hosts, or services matching "{query}".':
    'Aucune page, aucun hôte ni service pour « {query} ».',
  'Type to search pages, hosts, and services.':
    'Tapez pour chercher une page, un hôte ou un service.',
  'Open in details panel (Shift+Enter)': 'Ouvrir dans le panneau de détails (Maj+Entrée)',
  '↑↓ navigate · Enter open · Shift+Enter inspect · Esc close':
    '↑↓ parcourir · Entrée ouvrir · Maj+Entrée inspecter · Échap fermer',

  // components/HelpLink.tsx
  'Documentation: {topic}': 'Documentation : {topic}',

  // components/ImpactGraph.tsx
  'Showing top {shown} of {total} cluster nodes (root problems and impacts prioritized). Set a {root} node filter to focus on a specific subgraph.':
    '{shown} nœuds affichés sur {total} (problèmes racines et impacts d’abord). Filtrez par {root} pour voir un sous-graphe précis.',
  Root: 'racine',
  'Causal impact dependency graph with {nodes} nodes and {edges} edges. Drag to pan, scroll to zoom, click a node to inspect, or open the Accessible Node List for keyboard navigation.':
    'Graphe d’impact de {nodes} nœuds et {edges} liens. Glissez pour vous déplacer, utilisez la molette pour zoomer, cliquez sur un nœud pour l’ouvrir, ou ouvrez la liste accessible des nœuds au clavier.',
  'Business Impact {bi}': 'Impact métier {bi}',
  'Root Problem': 'Problème racine',
  Impact: 'Impact',
  'Click to inspect · Ctrl+Click for full page':
    'Cliquer pour inspecter · Ctrl+Clic pour la page complète',
  'Graph overview minimap — click or drag to pan':
    'Mini-carte d’aperçu du graphe — cliquer ou glisser pour se déplacer',

  // components/LanguageSelect.tsx
  Language: 'Langue',

  // components/Layout.tsx
  CONNECTING: 'CONNEXION',
  'LIVE SSE': 'EN DIRECT SSE',
  RECONNECTING: 'RECONNEXION',
  DISCONNECTED: 'DÉCONNECTÉ',
  'SIGNED OUT': 'SESSION EXPIRÉE',
  '{count} unhandled': '{count} non traité(s)',
  'API unreachable': 'API injoignable',
  'Storage Connected': 'Stockage connecté',
  '6-Daemon Monitoring': 'Supervision à 6 démons',
  'Close navigation menu': 'Fermer le menu',
  'Expand sidebar': 'Déplier la barre latérale',
  'Collapse sidebar': 'Replier la barre latérale',
  Documentation: 'Documentation',
  'Nagios Classic UI': 'Interface Nagios classique',
  'About Fushinban': 'À propos de Fushinban',
  'Skip to content': 'Aller au contenu',
  Sidebar: 'Barre latérale',
  'Navigation menu': 'Menu',
  'Close navigation backdrop': 'Fermer le menu',
  'Open navigation menu': 'Ouvrir le menu',
  'Search… Ctrl+K (open global quick search)': 'Chercher… Ctrl+K (ouvre la recherche rapide)',
  'Quick search (Ctrl+K or /)': 'Recherche rapide (Ctrl+K ou /)',
  'Search…': 'Chercher…',
  'Keyboard Shortcuts': 'Raccourcis clavier',
  'Keyboard Shortcuts (?)': 'Raccourcis clavier (?)',
  'Date format': 'Format de date',
  'Nagios date_format': 'date_format de Nagios',
  'Switch to light theme': 'Passer au thème clair',
  'Switch to dark theme': 'Passer au thème sombre',
  'Toggle theme': 'Changer de thème',
  'Sign out': 'Se déconnecter',
  'Close about dialog': 'Fermer la fenêtre À propos',
  'Distributed 6-daemon monitoring platform written in Go with root-cause business impact analysis, live SSE telemetry, pure-Go checks, and drop-in legacy compatibility.':
    'Supervision distribuée en 6 démons, écrite en Go : analyse des causes et de l’impact métier, données en direct (SSE), contrôles en Go pur et compatibilité avec l’existant.',
  'Nagios 3/4 & Shinken 2.x Compatibility': 'Compatibilité Nagios 3/4 et Shinken 2.x',
  'Direct {extension} drop-in loading with legacy auto-converter':
    'Chargement direct des {extension}, avec conversion des anciens formats',
  'Nested host/service/contact groups, globs, wildcards, and timeperiods':
    'Groupes d’hôtes, de services et de contacts imbriqués, jokers et périodes',
  'Standard & on-demand macros plus Nagios range thresholds':
    'Macros standard et à la demande, seuils en intervalles Nagios',
  '{count} {pipe} external commands & raw command pipe':
    '{count} commandes externes {pipe} et tube de commandes',
  'Nagios 4.6 HTML & JSON CGIs under {path} with {file}':
    'CGI HTML et JSON de Nagios 4.6 sous {path}, avec {file}',
  'NSCA v3 passive intake, NRPE v2–v4 probes, SNMP traps, and Livestatus LQL queries':
    'Résultats passifs NSCA v3, sondes NRPE v2 à v4, traps SNMP et requêtes Livestatus LQL',
  Close: 'Fermer',

  // components/LegacyConfigImporter.tsx
  'Migration failed': 'Échec de la conversion',
  '{name}: only .cfg files are supported': '{name} : seuls les fichiers .cfg sont acceptés',
  '{name}: exceeds 4 MB upload limit': '{name} : dépasse la limite de 4 Mo',
  '{name}: failed to read file ({error})': '{name} : lecture impossible ({error})',
  'read error': 'erreur de lecture',
  'Legacy Config Importer and Auto-Converter': 'Import et conversion d’une ancienne configuration',
  'Legacy Shinken 2.x / Nagios Auto-Converter & Importer':
    'Import et conversion Shinken 2.x ou Nagios',
  'Drop existing client {extension} files (Shinken 2.x or Nagios 3/4): Fushinban supports them natively and auto-converts {interval}, {criticity}, host-template services, {duplicate}, legacy modules, and standard Nagios plugins into pure-Go {builtin} checks.':
    'Déposez vos fichiers {extension} existants (Shinken 2.x ou Nagios 3/4) : Fushinban les lit tels quels et convertit {interval}, {criticity}, les services portés par un modèle d’hôte, {duplicate}, les anciens modules et les plugins Nagios courants en contrôles {builtin} en Go pur.',
  'Upload legacy cfg files': 'Envoyer d’anciens fichiers cfg',
  'Upload .cfg Files': 'Envoyer des .cfg',
  'Load Shinken 2.x Sample': 'Charger un exemple Shinken 2.x',
  'Uploaded bundle ({count} file):': 'Envoi ({count} fichier) :',
  'Uploaded bundle ({count} files):': 'Envoi ({count} fichiers) :',
  'Remove {name}': 'Retirer {name}',
  'Legacy Shinken / Nagios Configuration Input': 'Ancienne configuration Shinken ou Nagios',
  'Legacy configuration input': 'Ancienne configuration',
  'Paste legacy Nagios/Shinken .cfg or upload multiple .cfg files above...':
    'Collez un .cfg Nagios ou Shinken, ou envoyez plusieurs fichiers ci-dessus…',
  'Auto-convert standard Nagios plugins to pure-Go':
    'Convertir les plugins Nagios courants en Go pur',
  'Analyze & Convert': 'Analyser et convertir',
  'Conversion Report & Canonical Fushinban Output': 'Rapport de conversion et résultat Fushinban',
  'Download .cfg': 'Télécharger le .cfg',
  'Click {button} to inspect automatic directives, module mappings, and pure-Go plugin rewrites.':
    'Cliquez sur {button} pour voir les directives ajoutées, les modules remplacés et les plugins réécrits.',
  'Source: {format}': 'Source : {format}',
  '{count} conversions': '{count} conversions',
  '{count} warning(s)': '{count} avertissement(s)',
  Valid: 'Valide',
  'Import target path': 'Chemin du fichier importé',
  'Import into Live Arbiter': 'Importer dans l’Arbiter',

  // components/ListCardControls.tsx
  'Business impact': 'Impact métier',
  State: 'État',
  'Sort by': 'Trier par',
  'Select all': 'Tout sélectionner',

  // components/ModalDialog.tsx
  'Close modal': 'Fermer',

  // components/ObjectAnnotationsSection.tsx
  'Action failed': 'Échec de l’action',
  'Active Acknowledgements ({count})': 'Acquittements en cours ({count})',
  'Remove Ack': 'Retirer l’acquittement',
  'Acknowledged (no detailed entry recorded).': 'Acquitté (sans détail enregistré).',
  'No active acknowledgements.': 'Aucun acquittement en cours.',
  sticky: 'tenace',
  persistent: 'persistant',
  Acknowledged: 'Acquitté',
  'Downtimes ({count})': 'Maintenances ({count})',
  'No active or scheduled downtimes.': 'Aucune maintenance en cours ou prévue.',
  'Cancel Downtime': 'Annuler la maintenance',
  'Scheduled maintenance': 'Maintenance prévue',
  'Comments ({count})': 'Commentaires ({count})',
  'No operator comments yet.': 'Aucun commentaire.',
  'Delete Comment': 'Supprimer le commentaire',

  // components/PaginationBar.tsx
  items: 'éléments',
  '{count} total': '{count} au total',
  'Showing {count} {label} · page {page}': '{count} {label} affichés · page {page}',
  'Updating…': 'Mise à jour…',
  'Load More': 'Charger la suite',
  'Previous page': 'Page précédente',
  Previous: 'Précédente',
  'Next page': 'Page suivante',
  Next: 'Suivante',

  // components/PerfdataChart.tsx
  'Waiting for perfdata samples for {metric}…': 'En attente de données pour {metric}…',
  metric: 'la métrique',
  'hourly min/max band': 'min. et max. par heure',
  Data: 'Données',
  Thresholds: 'Seuils',
  Zero: 'Zéro',
  'Y-axis scale': 'Échelle de l’axe Y',
  'Click to include thresholds in Y-axis': 'Cliquer pour inclure les seuils sur l’axe Y',
  'min:': 'min. :',
  'last:': 'dernier :',
  'avg:': 'moy. :',
  'p95:': 'p95 :',
  'max:': 'max. :',
  'Performance chart for {metric}': 'Graphique de performance de {metric}',
  'min {min} · max {max}{uom}': 'min {min} · max {max}{uom}',

  // components/PreferencesPopover.tsx
  'User preferences and menu ({username})': 'Préférences et menu ({username})',
  Preferences: 'Préférences',
  Theme: 'Thème',
  Light: 'Clair',
  Dark: 'Sombre',

  // components/QueryStateGuard.tsx
  'It may have been renamed or removed from the configuration.':
    'Il a peut-être été renommé ou retiré de la configuration.',
  'The API answered but refused this request: correct it, then try again.':
    'L’API a répondu mais refuse cette demande : corrigez-la, puis réessayez.',
  'Live cluster health cannot be confirmed until the Broker API recovers.':
    'L’état réel du cluster reste inconnu tant que l’API du Broker ne répond pas.',
  'API request failed ({status})': 'Échec de la requête à l’API ({status})',
  error: 'erreur',
  'Upstream monitoring API returned an error.': 'L’API de supervision a renvoyé une erreur.',
  'Monitoring API unavailable': 'API de supervision indisponible',
  'Unable to retrieve live cluster state from Broker API.':
    'Impossible d’obtenir l’état du cluster auprès de l’API du Broker.',
  'Loading telemetry…': 'Chargement des données…',
  'Degraded refresh:': 'Actualisation impossible :',
  '{error} — showing last known snapshot.': '{error} — dernières données connues affichées.',

  // components/RuntimeControlsStrip.tsx
  'Failed to toggle {feature}': 'Impossible de changer {feature}',
  'Checks Enabled': 'Contrôles activés',
  'Checks Disabled': 'Contrôles désactivés',
  'Notifications Enabled': 'Notifications activées',
  'Notifications Disabled': 'Notifications désactivées',
  'Passive Enabled': 'Résultats passifs acceptés',
  'Passive Disabled': 'Résultats passifs refusés',
  'Event Handler Enabled': 'Gestionnaire d’événements activé',
  'Event Handler Disabled': 'Gestionnaire d’événements désactivé',
  'Flap:': 'Instabilité :',
  On: 'Oui',
  Off: 'Non',
  'Event Handler': 'Gestionnaire d’événements',
  active: 'actif',
  disabled: 'désactivé',
  'Active Modulations': 'Modulations en cours',

  // components/SavedFiltersMenu.tsx
  'Saved filters': 'Filtres enregistrés',
  'Loading…': 'Chargement…',
  'No saved filters for this list yet.': 'Aucun filtre enregistré pour cette liste.',
  'Name for the current filters': 'Nom des filtres actuels',
  Replace: 'Remplacer',
  Save: 'Enregistrer',
  'Share with everyone': 'Partager avec tout le monde',
  'Filter or sort the list, then come back here to save it.':
    'Filtrez ou triez la liste, puis revenez l’enregistrer ici.',
  'Saved filters are not available': 'Filtres enregistrés indisponibles',

  // components/ShortcutsModal.tsx
  'Global Navigation': 'Navigation globale',
  'Open global quick search': 'Ouvrir la recherche rapide',
  'Show keyboard shortcuts': 'Afficher les raccourcis clavier',
  Esc: 'Échap',
  'Close modal, details panel, or Wall Mode': 'Fermer la fenêtre, le panneau de détails ou le mode mural',
  'Command Palette': 'Palette de commandes',
  'Run quick actions (theme, wall mode, language, sidebar, refresh)':
    'Lancer une action rapide (thème, mode mural, langue, barre latérale, actualiser)',
  'Filter unhandled root problems': 'Filtrer les problèmes racines non traités',
  'Jump to realms, host groups, or service groups':
    'Aller à un realm, un groupe d’hôtes ou de services',
  'Jump to dashboards': 'Aller à un tableau de bord',
  'Shift+Enter': 'Maj+Entrée',
  'Open matched object or group in details panel':
    'Ouvrir l’objet ou le groupe trouvé dans le panneau de détails',
  'Incident Triage': 'Tri d’incidents',
  'Move active highlight on Root Problems & Event Console':
    'Déplacer la sélection dans Problèmes racines et Console d’événements',
  'Open active item in details panel': 'Ouvrir l’élément actif dans le panneau de détails',
  'Acknowledge active item': 'Acquitter l’élément actif',
  'Schedule downtime for active item': 'Planifier une maintenance pour l’élément actif',
  'Force recheck on active item': 'Forcer le contrôle de l’élément actif',
  'Details Panel': 'Panneau de détails',
  'Resize docked details panel (when handle is focused)':
    'Redimensionner le panneau ancré (poignée sélectionnée)',
  Home: 'Début',
  'Reset details panel width to default': 'Réinitialiser la largeur du panneau de détails',
  Back: 'Retour',
  'Return to previous inspected item': 'Revenir à l’élément inspecté précédent',
  'Tabs & Views': 'Onglets et vues',
  'Move between tabs in a tab bar': 'Passer d’un onglet à l’autre',
  End: 'Fin',
  'Jump to first or last tab': 'Aller au premier ou au dernier onglet',
  Enter: 'Entrée',
  'Navigate and open search results': 'Parcourir et ouvrir les résultats de recherche',
  'Dashboards (Edit Mode)': 'Tableaux de bord (édition)',
  'Resize widget when its resize handle is focused':
    'Redimensionner le bloc lorsque sa poignée est sélectionnée',
  'Navigate Fushinban without leaving the keyboard.':
    'Naviguez dans Fushinban sans quitter le clavier.',
  'Close keyboard shortcuts': 'Fermer les raccourcis clavier',

  // components/SidebarNav.tsx
  'Primary navigation': 'Navigation principale',

  // components/SnoozeMenu.tsx
  'Quick snooze {name}': 'Mettre en sourdine {name}',
  'Snoozing…': 'Mise en sourdine…',
  Snooze: 'Sourdine',
  'Quick snooze duration': 'Durée de mise en sourdine',
  'Snooze {duration}': 'Sourdine {duration}',
  'Snoozed {label} for {duration}.': '{label} mis en sourdine pendant {duration}.',
  'Quick snooze failed': 'Échec de la mise en sourdine',

  // components/SortableHeader.tsx
  'Sorted: {order}': 'Trié : {order}',
  'Sort: {order}': 'Trier : {order}',

  // components/StateBadge.tsx
  'Effective BI {value} (escalated from {base})': 'Impact réel {value} (relevé depuis {base})',
  'Business Impact {value}/5': 'Impact métier {value}/5',

  // components/Timestamp.tsx
  'Since {date}': 'Depuis le {date}',

  // components/ToastBanner.tsx
  'Dismiss notification': 'Fermer le message',

  // components/WallModeHud.tsx
  'Wall Mode status bar': 'Barre d’état du mode mural',

  // components/WallModeButton.tsx
  'Exit Wall Mode': 'Quitter le mode mural',
  'Wall Mode': 'Mode mural',

  // components/commands/AckOptionsFields.tsx
  Sticky: 'Jusqu’au retour à la normale',
  'Notify contacts': 'Prévenir les contacts',
  'Expire at (optional, uses ACKNOWLEDGE_*_EXPIRE)':
    'Expire le (facultatif, utilise ACKNOWLEDGE_*_EXPIRE)',

  // components/commands/DowntimeWindowFields.tsx
  'Downtime duration': 'Durée de la maintenance',
  'Start Time': 'Début',
  'End Time': 'Fin',
  Duration: 'Durée',

  // components/commands/commandModalMachine.ts
  Custom: 'Personnalisé',
  'No command modal is active.': 'Aucune commande n’est ouverte.',
  'Comment text is required.': 'Le commentaire est obligatoire.',
  'Comment is required for custom notifications.':
    'Le commentaire est obligatoire pour une notification.',
  'Output is required for passive check results.':
    'La sortie est obligatoire pour un résultat passif.',

  // components/config/ConfigCodeEditor.tsx
  'New .cfg File Path': 'Chemin du nouveau fichier .cfg',
  'Select a .cfg file': 'Choisissez un fichier .cfg',
  'Unsaved changes': 'Modifications non enregistrées',
  'updated {date}': 'modifié le {date}',
  'Deleting…': 'Suppression…',
  'Confirm Delete': 'Confirmer la suppression',
  'Delete File': 'Supprimer le fichier',
  'Config file content': 'Contenu du fichier de configuration',
  'Loading file content…': 'Chargement du fichier…',
  'Select a file on the left or click New .cfg File.':
    'Choisissez un fichier à gauche ou cliquez sur Nouveau fichier .cfg.',
  'Line {line}': 'Ligne {line}',
  'Editor view mode': 'Mode d’affichage de l’éditeur',
  Write: 'Écrire',
  'Diff Preview': 'Aperçu des différences',
  'Insert snippet': 'Insérer un bloc',
  'Configuration block snippets': 'Modèles de blocs de configuration',
  'Unsaved file': 'Fichier non enregistré',
  'No unsaved changes to preview.': 'Aucune modification non enregistrée à prévisualiser.',
  'Keyboard: press {save} to save, {tab} to insert 2 spaces, or {escape} to exit the editor.':
    'Clavier : {save} enregistre, {tab} insère 2 espaces, {escape} quitte l’éditeur.',
  'Dry-run validation passed': 'Validation à blanc réussie',
  'Dry-run validation found {count} error(s)':
    'La validation à blanc a trouvé {count} erreur(s)',
  'Host block': 'Bloc hôte',
  'Service block': 'Bloc service',
  'Command block': 'Bloc commande',
  'Contact block': 'Bloc contact',
  'Timeperiod block': 'Bloc période',
  'Service dependency': 'Dépendance de service',
  'BP Rule service': 'Service à règle métier',
  'Commit Message': 'Message de modification',
  'Describe this configuration change…': 'Décrivez cette modification…',
  'Validating & Reloading…': 'Validation et rechargement…',
  'Save & Hot Reload': 'Enregistrer et recharger',
  'Admin or delegated config editor role required to save changes.':
    'Il faut être administrateur ou éditeur délégué pour enregistrer.',
  'Discard unsaved changes': 'Abandonner les modifications',
  'You have unsaved changes. Discard them and {pendingIntent}?':
    'Des modifications ne sont pas enregistrées. Les abandonner et {pendingIntent} ?',
  'Discard & Continue': 'Abandonner et continuer',
  'Keep Editing': 'Continuer l’édition',
  'Concurrent modification conflict detected': 'Le fichier a été modifié par quelqu’un d’autre',
  'Arbiter rejected configuration change': 'L’Arbiter a refusé la modification',
  'Reload Latest Version': 'Recharger la dernière version',

  // components/config/ConfigFileListSidebar.tsx
  'Managed Files ({count})': 'Fichiers gérés ({count})',
  'Administrator or delegated config editor access required to inspect or edit config files.':
    'Il faut être administrateur ou éditeur délégué pour voir ou modifier les fichiers de configuration.',
  'Loading .cfg files…': 'Chargement des fichiers .cfg…',
  'Unable to load config files': 'Impossible de charger les fichiers de configuration',
  'No editable .cfg files found.': 'Aucun fichier .cfg modifiable.',

  // components/config/ConfigRevisionHistory.tsx
  'No line changes detected.': 'Aucune ligne modifiée.',
  'Revision History ({count})': 'Historique des révisions ({count})',
  'All Files': 'Tous les fichiers',
  'Administrator access is required to browse full configuration revision history.':
    'Il faut être administrateur pour parcourir tout l’historique de la configuration.',
  'Loading revision history…': 'Chargement de l’historique des révisions…',
  'Failed to load revision history': 'Impossible de charger l’historique des révisions',
  'No configuration revisions recorded yet. Save an edit above to create the first revision.':
    'Aucune révision pour l’instant. Enregistrez une modification ci-dessus pour créer la première.',
  'Config edit': 'Modification',
  'by {name}': 'par {name}',
  Diff: 'Différences',
  'Rolling back…': 'Retour en arrière…',
  Rollback: 'Revenir à cette version',
  'Comparing revision #{id} against current live file':
    'Comparaison de la révision nº {id} avec le fichier actuel',
  'Comparing revision #{id} against its parent':
    'Comparaison de la révision nº {id} avec sa version précédente',
  'Diff vs parent': 'Diff. vs précédente',
  'Diff vs current': 'Diff. vs actuelle',
  'Confirm configuration rollback': 'Confirmer le retour arrière',
  'Restore {path} to revision #{id} and hot-reload Arbiter immediately?':
    'Restaurer {path} à la révision nº {id} et recharger immédiatement l’Arbiter ?',
  'You have unsaved edits in the editor above; confirming will prompt before discarding them.':
    'Vous avez des modifications non enregistrées ci-dessus ; une confirmation sera demandée avant de les abandonner.',
  'Confirm Rollback': 'Confirmer le retour arrière',

  // components/config/ConfigTabs.ts
  Sun: 'dim.',
  Mon: 'lun.',
  Tue: 'mar.',
  Wed: 'mer.',
  Thu: 'jeu.',
  Fri: 'ven.',
  Sat: 'sam.',

  // components/config/DraftWorkbench.tsx
  applied: 'appliqué',
  'Apply & Reload': 'Appliquer et recharger',
  'pending review': 'à valider',
  'Approve & Apply': 'Approuver et appliquer',
  discarded: 'abandonné',
  draft: 'brouillon',
  'Draft validated cleanly against the live configuration.':
    'Brouillon valide avec la configuration en place.',
  'Validation failed with {count} error(s).': 'Validation refusée : {count} erreur(s).',
  'Validation failed': 'Validation refusée',
  'Draft "{title}" submitted for admin review.':
    'Brouillon « {title} » soumis à un administrateur.',
  'Submit failed': 'Échec de l’envoi',
  'Applied "{title}" ({paths}) and reloaded Arbiter.':
    '« {title} » ({paths}) appliqué et Arbiter rechargé.',
  'Apply failed': 'Échec de l’application',
  'Draft removed.': 'Brouillon supprimé.',
  'Failed to delete draft': 'Impossible de supprimer le brouillon',
  'Administrator or delegated config editor access is required to manage configuration drafts.':
    'Il faut être administrateur ou éditeur délégué pour gérer les brouillons de configuration.',
  'Loading configuration drafts…': 'Chargement des brouillons…',
  'Unable to load configuration drafts': 'Impossible de charger les brouillons',
  'No staged change drafts yet. Use the Object Forms tab, Business Indicators builder, or Scheduled Collectors to stage changes.':
    'Aucun brouillon pour l’instant. Préparez des modifications depuis l’onglet Formulaires, les indicateurs métier ou les collecteurs planifiés.',
  'author: {name}': 'auteur : {name}',
  '{count} file(s)': '{count} fichier(s)',
  'reviewed by {name}': 'relu par {name}',
  Validate: 'Valider',
  'Submit for Review': 'Soumettre à validation',
  'Awaiting admin approval': 'En attente d’un administrateur',
  'Delete draft {title}': 'Supprimer le brouillon {title}',
  'Validation passed': 'Validation réussie',

  // components/config/ObjectBrowser.tsx
  Hosts: 'Hôtes',
  Services: 'Services',
  Hostgroups: 'Groupes d’hôtes',
  Servicegroups: 'Groupes de services',
  Commands: 'Commandes',
  TimePeriods: 'Périodes',
  Contacts: 'Contacts',
  'Notification Ways': 'Modes de notification',
  Triggers: 'Déclencheurs',
  Modulations: 'Modulations',
  'Discovery Rules': 'Règles de découverte',
  Realms: 'Realms',
  'Dependencies & Escalations': 'Dépendances et escalades',
  'Compiled Object Browser': 'Objets compilés',
  'Inspect compiled Nagios/Shinken definitions active in the Arbiter snapshot.':
    'Définitions Nagios/Shinken compilées et en service dans l’Arbiter.',
  'Filter compiled objects': 'Filtrer les objets compilés',
  'Filter compiled objects…': 'Filtrer les objets compilés…',
  'Compiled object categories': 'Catégories d’objets compilés',
  'Locating source file…': 'Recherche du fichier source…',
  'Source file not available for {name}.': 'Fichier source indisponible pour {name}.',
  'Could not locate source file for {name}.':
    'Impossible de localiser le fichier source pour {name}.',
  'Open source file': 'Ouvrir le fichier source',
  'Open source file for {name}': 'Ouvrir le fichier source de {name}',

  // components/config/ObjectFormEditor.tsx
  'Render preview failed': 'Échec de l’aperçu',
  'Failed to stage draft': 'Impossible de créer le brouillon',
  'Object not found': 'Objet introuvable',
  'Bulk draft failed': 'Échec du brouillon groupé',
  'Administrator or delegated config editor access is required to use Structured Object Forms and Bulk Attribute Edit.':
    'Il faut être administrateur ou éditeur délégué pour utiliser les formulaires et la modification groupée.',
  'Delegated editor mode — staged drafts are scoped to your assigned contact objects and can be submitted for admin review.':
    'Édition déléguée : vos brouillons se limitent aux objets de votre contact et se soumettent à un administrateur.',
  'Structured Object Form': 'Formulaire d’objet',
  'Generates surgical .cfg edits while preserving surrounding comments and formatting.':
    'Ne modifie que le nécessaire dans le .cfg : commentaires et mise en forme sont conservés.',
  'Target .cfg file': 'Fichier .cfg cible',
  'Target config file': 'Fichier de configuration cible',
  'Draft title (optional)': 'Titre du brouillon (facultatif)',
  'e.g. Provision web-03 with SLA': 'par exemple Ajout de web-03 avec SLA',
  'Loading object form schema…': 'Chargement du formulaire…',
  'Unable to load object form schema': 'Impossible de charger le formulaire',
  'Available templates:': 'Modèles disponibles :',
  '— default —': '— par défaut —',
  'Preview Diff': 'Voir les différences',
  'Stage into Draft': 'Mettre en brouillon',
  'update existing block': 'modifie le bloc existant',
  'append new block': 'ajoute un bloc',
  '(no changes)': '(aucune modification)',
  'Inspect Inheritance Provenance': 'Origine des valeurs héritées',
  'Load an existing object to inspect which template supplies each directive.':
    'Chargez un objet existant pour voir quel modèle fournit chaque directive.',
  'Host name (e.g. web-01)': 'Nom de l’hôte (par exemple web-01)',
  'Service description': 'Nom du service',
  Load: 'Charger',
  'templates: {names}': 'modèles : {names}',
  'from {sourceName}': 'de {sourceName}',
  local: 'local',
  'Bulk Attribute Edit': 'Modification groupée',
  'Update one directive across many hosts at once inside a single validated draft.':
    'Modifie une directive sur plusieurs hôtes dans un seul brouillon validé.',
  'Bulk host targets': 'Hôtes concernés',
  'Bulk directive key': 'Nom de la directive',
  'Bulk directive value': 'Valeur de la directive',
  'Stage Bulk Edit Draft': 'Créer le brouillon groupé',

  // components/config/ValidationResultPanel.tsx
  'Valid configuration': 'Configuration valide',
  '{count} error(s)': '{count} erreur(s)',
  '{count} error(s) found': '{count} erreur(s) trouvée(s)',
  'line {line}': 'ligne {line}',

  // components/config/ValidatorSandbox.tsx
  'Nagios/Shinken .cfg Validator Sandbox': 'Validation d’essai d’un .cfg Nagios/Shinken',
  'Validating…': 'Validation…',
  'Validator sandbox configuration text': 'Configuration à valider',
  'Validation Output': 'Résultat de la validation',
  'Validation request failed': 'Échec de la demande de validation',
  'Click {button} to compile and verify inheritance, parent cycles, and check_command bp_rule!syntax.':
    'Cliquez sur {button} pour compiler et vérifier l’héritage, les cycles de parents et la syntaxe bp_rule! des check_command.',

  // components/config/configEditorMachine.ts
  'switch to {path}': 'passer à {path}',
  'create a new .cfg file': 'créer un fichier .cfg',
  'roll back to revision #{id}': 'revenir à la révision nº {id}',
  'Failed to load {path}': 'Impossible de charger {path}',
  'File path is required (e.g. custom.cfg).':
    'Le chemin du fichier est obligatoire (par exemple custom.cfg).',
  'Configuration file path must end with .cfg.': 'Le chemin du fichier doit finir par .cfg.',
  'Saved {path} & reloaded Arbiter{details}':
    '{path} enregistré et Arbiter rechargé{details}',
  'Deleted {path} and reloaded configuration.': '{path} supprimé et configuration rechargée.',
  'Rolled back {path} to revision #{revision}{details}':
    '{path} ramené à la révision nº {revision}{details}',

  // components/config/objectFormMachine.ts
  Host: 'Hôte',
  Service: 'Service',
  'Template (register 0)': 'Modèle (register 0)',
  'Host Group': 'Groupe d’hôtes',
  Contact: 'Contact',
  'Staged draft "{title}" ({id}).': 'Brouillon « {title} » créé ({id}).',
  'Bulk draft "{title}" created.': 'Brouillon groupé « {title} » créé.',

  // components/config/tabs/CommandsTab.tsx
  'No commands match the current filter.': 'Aucune commande ne correspond au filtre.',
  'Command Name': 'Nom de la commande',
  'Command Line': 'Ligne de commande',

  // components/config/tabs/ContactsTab.tsx
  'No contacts match the current filter.': 'Aucun contact ne correspond au filtre.',
  Email: 'E-mail',
  'Notification Periods': 'Périodes de notification',
  Groups: 'Groupes',

  // components/config/tabs/DepsEscalationsTab.tsx
  'Host Dependencies ({count})': 'Dépendances d’hôtes ({count})',
  'None matching filter.': 'Aucun résultat pour ce filtre.',
  Edge: 'Lien',
  'Criteria & Period': 'Critères et période',
  'Service Dependencies ({count})': 'Dépendances de services ({count})',
  'Host Escalations ({count})': 'Escalades d’hôtes ({count})',
  'Host & Range': 'Hôte et plage',
  'Period & Contacts': 'Période et contacts',
  'period={period} · contacts={contacts}': 'période={period} · contacts={contacts}',
  'Service Escalations ({count})': 'Escalades de services ({count})',
  'Service & Range': 'Service et plage',

  // components/config/tabs/DiscoveryRulesTab.tsx
  'No discovery rules match the current filter.':
    'Aucune règle de découverte ne correspond au filtre.',
  Rule: 'Règle',
  'Matches Ports': 'Ports reconnus',
  'Matches Banner': 'Bannière reconnue',
  'Host Template': 'Modèle d’hôte',
  'Adds Groups / Services': 'Groupes et services ajoutés',
  Realm: 'Realm',

  // components/config/tabs/GroupsTab.tsx
  'No hostgroups match the current filter.': 'Aucun groupe d’hôtes ne correspond au filtre.',
  Hostgroup: 'Groupe d’hôtes',
  Alias: 'Alias',
  Members: 'Membres',
  'Sub-Groups': 'Sous-groupes',
  'No servicegroups match the current filter.': 'Aucun groupe de services ne correspond au filtre.',
  Servicegroup: 'Groupe de services',

  // components/config/tabs/HostsTab.tsx
  'No hosts match the current filter.': 'Aucun hôte ne correspond au filtre.',
  Address: 'Adresse',
  'Check Command': 'Commande de contrôle',
  Interval: 'Intervalle',
  'Parents / Groups / Modulations': 'Parents, groupes et modulations',
  'handler: {command}': 'gestionnaire : {command}',

  // components/config/tabs/ModulationsTab.tsx
  'Check: {check}': 'Contrôle : {check}',
  'Result: {result}': 'Résultat : {result}',
  'Macro: {macro}': 'Macro : {macro}',
  'No modulations match the current filter.': 'Aucune modulation ne correspond au filtre.',
  Kind: 'Type',
  Name: 'Nom',
  Period: 'Période',
  Effect: 'Effet',

  // components/config/tabs/NotificationWaysTab.tsx
  'No notification ways match the current filter.':
    'Aucun mode de notification ne correspond au filtre.',
  'Notification Way': 'Mode de notification',
  'Min BI': 'Impact min.',
  Periods: 'Périodes',
  Options: 'Options',

  // components/config/tabs/RealmsTab.tsx
  'No realms match the current filter.': 'Aucun realm ne correspond au filtre.',
  Default: 'Par défaut',
  'Sub-Realms / Members': 'Sous-realms et membres',

  // components/config/tabs/ServicesTab.tsx
  'No services match the current filter.': 'Aucun service ne correspond au filtre.',
  'Check Command / BP Rule': 'Commande de contrôle ou règle métier',

  // components/config/tabs/TimePeriodsTab.tsx
  'No time periods match the current filter.': 'Aucune période ne correspond au filtre.',
  Windows: 'Plages',
  'Exceptions / Excludes': 'Exceptions et exclusions',
  'exclude: {names}': 'exclut : {names}',

  // components/config/tabs/TriggersTab.tsx
  'No triggers match the current filter.': 'Aucun déclencheur ne correspond au filtre.',
  Trigger: 'Déclencheur',
  Status: 'Statut',
  Condition: 'Condition',
  Action: 'Action',
  'Target / Value': 'Cible et valeur',

  // components/detail/LongOutputPanel.tsx
  'Extended Output': 'Sortie complète',
  line: 'ligne',
  lines: 'lignes',

  // components/detail/ObjectCommandBar.tsx
  'Checking…': 'Contrôle…',
  'Force Check': 'Forcer un contrôle',
  'Nothing to acknowledge: there is no problem': 'Rien à acquitter : il n’y a pas de problème',
  Ack: 'Acquitter',
  Downtime: 'Maintenance',
  'Custom Notify': 'Notifier',
  Passive: 'Résultat passif',

  // components/detail/PerfdataPanel.tsx
  'Perfdata metrics': 'Métriques',
  'Overlay {metric}': 'Superposer {metric}',
  'Single metric': 'Métrique unique',
  'Reset zoom': 'Réinitialiser le zoom',
  'Perfdata zoom controls': 'Zoom du graphique',
  'Zoom in time range': 'Réduire la période affichée',
  'Zoom in': 'Zoom avant',
  'Zoom out time range': 'Élargir la période affichée',
  'Zoom out': 'Zoom arrière',
  'Perfdata time range': 'Période du graphique',
  'Export CSV of perfdata': 'Exporter en CSV les données de performance',
  'Export CSV': 'Exporter en CSV',
  'Failed to load perfdata for {metric}: {error}':
    'Impossible de charger les données de {metric} : {error}',
  'request error': 'erreur de requête',
  Retry: 'Réessayer',

  // components/detail/StateHistoryCard.tsx
  'State transition timeline': 'Chronologie des états',
  'Hover or focus timeline to inspect and jump to a transition':
    'Survolez ou parcourez la chronologie pour inspecter et atteindre une transition',

  // components/diagnosis/DiagnosisCard.tsx
  Diagnosis: 'Diagnostic',
  'Unable to look for the cause': 'Impossible de chercher la cause',

  // components/diagnosis/DiagnosisPanel.tsx
  Cause: 'Cause',
  Clue: 'Indice',
  Fact: 'Fait',
  'Nothing around it explains the problem: start from the output of the check.': 'Rien autour n’explique le problème : partez de la sortie du contrôle.',
  'Warning from {value}': 'Alerte à partir de {value}',
  'Critical from {value}': 'Critique à partir de {value}',
  '{file} changed by {author}': '{file} modifié par {author}',
  '{file} changed': '{file} modifié',
  'and {count} more': 'et {count} de plus',

  // components/diagnosis/findingText.ts
  'The check itself cannot run: its command or a file is missing on the poller or on the host.': 'Le contrôle lui-même ne peut pas s’exécuter : sa commande ou un fichier manque sur le poller ou sur l’hôte.',
  'The check is refused access: review its rights or its credentials.': 'L’accès est refusé au contrôle : revoyez ses droits ou ses identifiants.',
  'The check ran out of time: the target is slow to answer, or something blocks the way to it.': 'Le contrôle a dépassé son délai : la cible répond lentement, ou quelque chose bloque le chemin.',
  'The check could not tell the state: its output says why.': 'Le contrôle n’a pas pu déterminer l’état : sa sortie dit pourquoi.',
  '{object} is {state}, and brings this one down: repair it first.': '{object} est {state} et entraîne celui-ci : réparez-le d’abord.',
  'The cause is an object you are not allowed to see: ask an administrator who looks after it.': 'La cause est un objet que vous n’avez pas le droit de voir : demandez à un administrateur qui s’en occupe.',
  'Its host {object} is {state}.': 'Son hôte {object} est {state}.',
  '{object}, which it is reached through, is {state}.': '{object}, par lequel on l’atteint, est {state}.',
  'Business rule: {name}': 'Règle métier : {name}',
  '{count} other objects have the same symptom, nearly all in {name}: look for what they share.': '{count} autres objets ont le même symptôme, presque tous dans {name} : cherchez ce qu’ils partagent.',
  '{object} failed at the same time on this host.': '{object} est tombé au même moment sur cet hôte.',
  '{count} other checks of this host failed at the same time, {object} among them.': '{count} autres contrôles de cet hôte sont tombés au même moment, dont {object}.',
  '{count} other problems began within five minutes in {name}.': '{count} autres problèmes ont commencé à moins de cinq minutes dans {name}.',
  'The configuration file {name} was changed shortly before, {when}.': 'Le fichier de configuration {name} a été modifié peu avant, {when}.',
  'A maintenance window ({name}) ended shortly before, {when}.': 'Une maintenance ({name}) s’est terminée peu avant, {when}.',
  'A maintenance window ended shortly before, {when}.': 'Une maintenance s’est terminée peu avant, {when}.',
  '{name} is at {value}, beyond its threshold of {limit}.': '{name} est à {value}, au-delà de son seuil de {limit}.',
  'It already happened {count} times over the last 7 days, last {when}.': 'C’est déjà arrivé {count} fois ces 7 derniers jours, la dernière {when}.',
  'Its state keeps changing.': 'Son état ne cesse de changer.',
  'Not confirmed yet: attempt {attempt} of {max}.': 'Pas encore confirmé : tentative {attempt} sur {max}.',
  'Its active checks are off: what it shows may be old.': 'Ses contrôles actifs sont désactivés : ce qu’il affiche peut être ancien.',
  '{count} objects suffer from it': '{count} objets en souffrent',

  // components/discovery/DiscoveryCfgPreview.tsx
  'Generated Nagios/Shinken .cfg Preview': 'Aperçu du .cfg Nagios/Shinken généré',
  Copied: 'Copié',
  Copy: 'Copier',
  'Validate in Sandbox': 'Valider à l’essai',
  'Apply to Config': 'Appliquer à la configuration',
  'Target Config File (.cfg)': 'Fichier de configuration cible (.cfg)',
  'Validate & Apply': 'Valider et appliquer',
  'Sandbox Valid': 'Essai valide',
  'Sandbox Failed': 'Essai refusé',
  '# No configuration generated for this run.':
    '# Aucune configuration générée pour cette analyse.',

  // components/discovery/DiscoveryRunHistorySidebar.tsx
  'Scan history': 'Historique des analyses',
  'Scan History ({count})': 'Historique des analyses ({count})',
  'Loading history…': 'Chargement de l’historique…',
  'No persisted scans yet.': 'Aucune analyse enregistrée.',
  '{count} found': '{count} trouvé(s)',

  // components/discovery/DiscoveryScanResultsTable.tsx
  'Scan Results': 'Résultats de l’analyse',
  'triggered by {name}': 'lancée par {name}',
  '{count} host found': '{count} hôte trouvé',
  '{count} hosts found': '{count} hôtes trouvés',
  'Open Ports': 'Ports ouverts',
  'HTTP Title': 'Titre HTTP',
  'Matched Rules': 'Règles reconnues',
  'Template & Services': 'Modèle et services',
  'No responsive hosts discovered for this run.': 'Aucun hôte n’a répondu pendant cette analyse.',
  'tpl: {name}': 'modèle : {name}',

  // components/discovery/HostAnalyzerPanel.tsx
  'Host analysis failed': 'Échec de l’analyse de l’hôte',
  'Run host analysis first': 'Lancez d’abord l’analyse de l’hôte',
  'Analyzed host {name} ({protocol})': 'Hôte {name} analysé ({protocol})',
  'Staged draft {id} — open Config → Change Drafts to validate & apply.':
    'Brouillon {id} créé : ouvrez Configuration → Brouillons pour le valider et l’appliquer.',
  'Draft staging failed': 'Impossible de créer le brouillon',
  'Host Analyzer (SNMPv2c / WinRM)': 'Analyse d’un hôte (SNMPv2c ou WinRM)',
  'Inspect a single server or network device to detect OS, disks, services, interfaces, and recommended packs.':
    'Examine un serveur ou un équipement réseau : système, disques, services, interfaces et packs conseillés.',
  'Host name (optional)': 'Nom de l’hôte (facultatif)',
  'Analyzer host name': 'Nom de l’hôte à analyser',
  'IP / FQDN or WinRM URL': 'IP, nom complet ou URL WinRM',
  'Analyzer address': 'Adresse à analyser',
  'Analyzer protocol': 'Protocole d’analyse',
  'WinRM (Windows WMI)': 'WinRM (Windows WMI)',
  'SNMP community': 'Communauté SNMP',
  'WinRM user': 'Utilisateur WinRM',
  'WinRM username': 'Nom d’utilisateur WinRM',
  Password: 'Mot de passe',
  'WinRM password': 'Mot de passe WinRM',
  'Analyze Host': 'Analyser l’hôte',
  'Packs:': 'Packs :',
  none: 'aucun',
  'Disks ({count})': 'Disques ({count})',
  'Services ({count})': 'Services ({count})',
  'Interfaces ({count})': 'Interfaces ({count})',

  // components/discovery/ScheduledSourcesPanel.tsx
  'Synced {name}: +{added} added, ~{changed} changed, {missing} missing (never auto-deleted).':
    '{name} synchronisé : +{added} ajouté(s), ~{changed} modifié(s), {missing} absent(s) (jamais supprimés d’office).',
  'Source run failed': 'Échec de la source',
  'Scheduled Inventory Sources': 'Sources d’inventaire planifiées',
  'VMware vSphere, AWS/Azure/GCP/OVH/Scaleway, Kubernetes, CSV/HTTP CMDB, chunked CIDR networks, and LDAP/AD inventory. Proposals stage into Change Drafts and never auto-delete missing hosts.':
    'VMware vSphere, AWS, Azure, GCP, OVH, Scaleway, Kubernetes, CMDB en CSV ou HTTP, réseaux CIDR et annuaires LDAP/AD. Les propositions arrivent en brouillon ; un hôte absent n’est jamais supprimé d’office.',
  Refresh: 'Actualiser',
  'Loading scheduled inventory sources…': 'Chargement des sources d’inventaire…',
  'Unable to load scheduled inventory sources': 'Impossible de charger les sources d’inventaire',
  'No {block} blocks compiled yet. Add one in your configuration (e.g. {example}, {others}) to schedule automated discovery.':
    'Aucun bloc {block} pour l’instant. Ajoutez-en un à votre configuration (par exemple {example}, {others}) pour planifier la découverte.',
  Source: 'Source',
  Type: 'Type',
  'Output File': 'Fichier produit',
  'Last Run': 'Dernier passage',
  Delta: 'Écart',
  Actions: 'Actions',
  '{status} ({count} seen)': '{status} ({count} vus)',
  'Never run': 'Jamais lancée',
  'Review Draft': 'Voir le brouillon',
  'Run Now': 'Lancer',
  'Latest sync: {name} — {added} added, {changed} changed, {missing} missing':
    'Dernière synchronisation : {name} — {added} ajouté(s), {changed} modifié(s), {missing} absent(s)',
  'Missing (flagged, NOT deleted): {names}': 'Absents (signalés, PAS supprimés) : {names}',
  'Staged draft': 'Brouillon créé :',
  'Open Change Drafts': 'Ouvrir les brouillons',

  // components/explore/NodeMosaic.tsx
  'Filter by state tone': 'Filtrer par état',
  'Clear filter': 'Effacer le filtre',
  'Nothing matches this state filter.': 'Rien ne correspond à ce filtre d’état.',
  Open: 'Ouvrir',
  Inspect: 'Inspecter',
  'Clear selection': 'Effacer la sélection',
  'Point at a square to see what it is.': 'Survolez un carré pour savoir ce que c’est.',

  // components/explore/NodeRow.tsx
  'All well': 'Tout va bien',

  // components/explore/NodeTable.tsx
  'To handle': 'À traiter',
  'Oldest problem': 'Plus ancien problème',
  'Details of {name}': 'Détail de {name}',

  // components/explore/NodeTile.tsx
  '{percent} healthy': '{percent} sain',

  // components/explore/ProblemGroupRow.tsx
  'In common:': 'En commun :',
  Handled: 'Pris en charge',

  // components/explore/SelectionTrail.tsx
  'Where you are': 'Où vous êtes',

  // components/explore/tone.ts
  Critical: 'Critique',
  Warning: 'Alerte',
  Unknown: 'Inconnu',
  'Suffers from another problem': 'Souffre d’un autre problème',

  // components/graph/ImpactGraphAccessibleList.tsx
  'Accessible impact graph node list': 'Liste accessible des nœuds du graphe d’impact',
  'Keyboard-Navigable Nodes ({count})': 'Nœuds accessibles au clavier ({count})',
  'Filter graph node list': 'Filtrer la liste des nœuds',
  'Filter nodes…': 'Filtrer les nœuds…',
  'No nodes match filter.': 'Aucun nœud ne correspond au filtre.',

  // components/graph/ImpactGraphToolbar.tsx
  'Root:': 'Racine :',
  'Root node filter': 'Filtrer par nœud racine',
  'All nodes': 'Tous les nœuds',
  'Radius:': 'Rayon :',
  'Subgraph radius': 'Rayon du sous-graphe',
  '{count} hop': '{count} lien',
  '{count} hops': '{count} liens',
  'Max Nodes:': 'Nœuds max. :',
  'Maximum nodes': 'Nombre maximal de nœuds',
  '{nodes} nodes · {edges} edges': '{nodes} nœuds · {edges} liens',
  'Clear root filter': 'Effacer le filtre racine',
  'Root node suggestions': 'Suggestions de nœuds racines',
  'Realm:': 'Realm :',
  'Filter graph by realm': 'Filtrer le graphe par realm',
  'All realms': 'Tous les realms',
  'Problems only': 'Problèmes uniquement',
  'Find node in graph': 'Chercher un nœud dans le graphe',
  'Find node…': 'Chercher un nœud…',
  'Previous matching node': 'Nœud correspondant précédent',
  'Next matching node': 'Nœud correspondant suivant',
  'Reset graph view': 'Ajuster le graphe à la vue',
  'Fit view': 'Ajuster',
  'Toggle overview minimap': 'Afficher ou masquer la mini-carte',
  'Overview minimap': 'Mini-carte',
  'Accessible Node List ({count})': 'Liste accessible des nœuds ({count})',

  // components/impactGraphLayout.ts
  'BP Rules': 'Règles métier',
  'Core Hosts': 'Hôtes centraux',
  'Tier {depth} Hosts': 'Hôtes de niveau {depth}',
  'Layer {depth}': 'Niveau {depth}',

  // components/inspector/GroupInspector.tsx
  'Whole installation': 'Toute l’installation',
  'Open in the explorer': 'Ouvrir dans l’explorateur',
  'Its problems': 'Ses problèmes',
  'to handle': 'à traiter',
  'Hosts down': 'Hôtes tombés',
  'What is wrong': 'Ce qui ne va pas',
  'See them all': 'Tout voir',

  // components/inspector/InspectorHeader.tsx
  'Wider views': 'Vues plus larges',

  // components/inspector/InspectorPanel.tsx
  'Close the details': 'Fermer le détail',
  'Close (Esc)': 'Fermer (Échap)',

  // components/inspector/MetricSection.tsx
  Measures: 'Mesures',

  // components/inspector/ObjectInspector.tsx
  'Check asked for: the result follows.': 'Contrôle demandé : le résultat suit.',
  'Looking for the cause…': 'Recherche de la cause…',
  'Unable to load {object}': 'Impossible de charger {object}',
  'No output': 'Aucune sortie',
  'Last check': 'Dernier contrôle',
  'Check now': 'Contrôler',
  Acknowledge: 'Acquitter',
  'Full page': 'Page complète',
  'Good to know': 'Bon à savoir',
  'Where it comes from': 'D’où ça vient',
  'From the cause to here': 'De la cause jusqu’ici',
  'What suffers from it': 'Ce qui en souffre',
  'Same symptom elsewhere': 'Même symptôme ailleurs',
  'Began at the same time': 'A commencé au même moment',
  'Around the start': 'Autour du début',

  // components/inspector/SymptomInspector.tsx
  '{problems} with the same symptom': '{problems} avec le même symptôme',
  'First one': 'Premier',
  'Latest one': 'Dernier',
  'Acknowledge them all': 'Tout acquitter',
  'Put them all in downtime': 'Tout mettre en maintenance',
  'Open in the problems': 'Ouvrir dans les problèmes',
  'Nobody has this symptom any more.': 'Plus rien n’a ce symptôme.',
  Where: 'Où',
  Problems: 'Problèmes',
  'Show more': 'En voir plus',
  'problem(s)': 'problème(s)',

  // components/inspector/inspectTarget.ts
  'Same symptom': 'Même symptôme',

  // components/inspector/useProblemCommand.ts
  'The command was not sent.': 'La commande n’a pas été envoyée.',

  // components/inspector/InspectorPanel.tsx
  'Resize details panel': 'Redimensionner le panneau de détails',
  'Drag to resize (double-click to reset)': 'Glisser pour redimensionner (double-clic pour réinitialiser)',

  // components/objects/ObjectListPage.tsx
  'Inspect {name}': 'Inspecter {name}',
  'Open in details panel': 'Ouvrir dans le panneau de détails',

  // components/legacyImporterMachine.ts
  'Imported converted configuration into {path} & hot-reloaded Arbiter (hash {hash}).':
    'Configuration convertie importée dans {path} et Arbiter rechargé (empreinte {hash}).',
  'Imported converted configuration into {path} & hot-reloaded Arbiter.':
    'Configuration convertie importée dans {path} et Arbiter rechargé.',

  // components/navigation.ts
  Monitor: 'Surveiller',
  Overview: 'Vue d’ensemble',
  'Root Problems': 'Problèmes racines',
  'Event Console': 'Console d’événements',
  'Downtimes & Comments': 'Maintenances et commentaires',
  Analyze: 'Analyser',
  'Service Weather': 'Météo des services',
  'Business Indicators': 'Indicateurs métier',
  'Topology & Graph': 'Topologie et graphe',
  'History & Audit': 'Historique et audit',
  'Reports & SLA': 'Rapports et SLA',
  Configure: 'Configurer',
  'Config & Validator': 'Configuration',
  'Monitoring Packs': 'Packs de supervision',
  Discovery: 'Découverte',
  Administer: 'Administrer',
  Operations: 'Exploitation',
  Livestatus: 'Livestatus',
  'Users & RBAC': 'Utilisateurs et droits',
  Explorer: 'Explorateur',
  Dashboards: 'Tableaux de bord',

  // components/operations/ContactDowntimesSection.tsx
  'Contact name is required.': 'Le nom du contact est obligatoire.',
  'Scheduled downtime for contact {name}.': 'Absence planifiée pour le contact {name}.',
  'Failed to schedule contact downtime': 'Impossible de planifier l’absence du contact',
  'Cancelled contact downtime {id}.': 'Absence {id} annulée.',
  'Failed to cancel contact downtime': 'Impossible d’annuler l’absence du contact',
  'Contact Downtimes ({count} active/scheduled)':
    'Absences de contacts ({count} en cours ou prévues)',
  'Read-only ({role}): Operator or Admin role required to manage contact downtimes':
    'Lecture seule ({role}) : il faut être operator ou admin pour gérer les absences de contacts',
  'Contact Name': 'Nom du contact',
  'Contact downtime duration': 'Durée de l’absence du contact',
  'On-call handoff / PTO window': 'Relève d’astreinte ou congés',
  'Silences Reactionner alert deliveries for the selected contact while preserving checks and state history.':
    'Le contact choisi ne reçoit plus d’alertes ; les contrôles et l’historique continuent.',
  'Scheduling…': 'Planification…',
  'Schedule Contact Downtime': 'Planifier l’absence',
  'Loading contact downtimes…': 'Chargement des absences de contacts…',
  'Unable to load contact downtimes': 'Impossible de charger les absences de contacts',
  Window: 'Période',
  Author: 'Auteur',
  'No contact downtimes scheduled.': 'Aucune absence de contact prévue.',
  'Cancelling…': 'Annulation…',

  // components/operations/RawCommandPipeSection.tsx
  'Add Host Comment': 'Commenter un hôte',
  'Force Host Check': 'Forcer le contrôle d’un hôte',
  'Passive Service Result': 'Résultat passif d’un service',
  'Acknowledge Host': 'Acquitter un hôte',
  'Contact Downtime': 'Absence d’un contact',
  'Enter an external command line.': 'Saisissez une commande externe.',
  'External command rejected': 'Commande externe refusée',
  'Nagios / Shinken External Command Pipe': 'Commandes externes Nagios et Shinken',
  'External Command Line': 'Commande externe',
  'Format:': 'Format :',
  'Dispatching…': 'Envoi…',
  'Execute Command': 'Exécuter la commande',
  'Command accepted': 'Commande acceptée',
  'Recent Pipe Commands': 'Commandes récentes',

  // components/operations/RetentionMaintenanceSection.tsx
  'Maintenance complete · rolled up {rolledUp} hourly bucket(s), pruned {pruned} expired row(s).':
    'Entretien terminé · {rolledUp} heure(s) agrégée(s), {pruned} ligne(s) expirée(s) supprimée(s).',
  'Maintenance prune failed': 'Échec de l’entretien de la base',
  'SQL Storage Retention & Hourly Rollup': 'Conservation des données et agrégation horaire',
  'Live row counts across telemetry tables, hourly downsampling buckets, and TTL pruning.':
    'Nombre de lignes par table, agrégats horaires et purge des données expirées.',
  'Hide TTL Overrides': 'Masquer les durées',
  'TTL Overrides': 'Modifier les durées',
  'Running Rollup & Prune…': 'Agrégation et purge…',
  'Run Rollup & Prune Now': 'Agréger et purger maintenant',
  'Read-only ({role}): Admin role required to run rollup & pruning':
    'Lecture seule ({role}) : il faut être admin pour agréger et purger',
  'Perfdata Days': 'Jours de données de performance',
  'Hourly Rollup Days': 'Jours d’agrégats horaires',
  'State History Days': 'Jours d’historique d’états',
  'Notification Days': 'Jours de notifications',
  'Audit Log Days': 'Jours de journal d’audit',
  'default ({days}d)': 'par défaut ({days} j)',
  'Loading SQL storage retention metrics…': 'Chargement des données de conservation…',
  'Unable to load retention stats': 'Impossible de charger les données de conservation',
  'Raw Perfdata': 'Données de performance brutes',
  'Hourly Rollups': 'Agrégats horaires',
  'State History': 'Historique d’états',
  Notifications: 'Notifications',
  'Audit Log': 'Journal d’audit',
  'Last Run:': 'Dernier passage :',
  Never: 'Jamais',
  'Rolled Up Last Run:': 'Agrégé au dernier passage :',
  'Pruned Last Run:': 'Purgé au dernier passage :',

  // components/operations/NotificationDiagnosticsSection.tsx
  'Notification routing simulation failed':
    'Échec de la simulation de routage des notifications',
  'Live test alert delivery failed': 'Échec de l’envoi de l’alerte de test',
  'Notification Routing Simulator & Live Delivery Diagnostics':
    'Simulateur de routage des notifications et diagnostic d’envoi',
  'Dry-run suppression gates, escalations, timeperiods, and contact notification ways without mutating live state.':
    'Simulez les filtres de suppression, escalades, périodes et voies de notification sans modifier l’état en direct.',
  'Target Type': 'Type de cible',
  'Simulation target type': 'Type de cible de la simulation',
  'Target Host': 'Hôte cible',
  'Target Service': 'Service cible',
  'e.g. HTTP Latency': 'ex. HTTP Latency',
  'Simulated State': 'État simulé',
  'Notification Type': 'Type de notification',
  'Notification # (Escalation)': 'N° de notification (escalade)',
  'Problem Duration (min)': 'Durée du problème (min)',
  'At Time (optional — test off-hours or contact downtime)':
    'À la date/heure (facultatif — tester hors astreinte ou absence)',
  'Clear time': 'Effacer la date',
  'Simulating…': 'Simulation…',
  'Simulate Routing': 'Simuler le routage',
  'Would Notify ({count} eligible contact(s))':
    'Une notification serait envoyée ({count} contact(s) éligible(s))',
  'Suppressed — No alert would be sent': 'Supprimée — Aucune alerte ne serait envoyée',
  'Object Suppression Gates ({count})': 'Filtres de suppression sur l’objet ({count})',
  'Matched Escalations:': 'Escalades correspondantes :',
  'No contacts resolved for this target.': 'Aucun contact résolu pour cette cible.',
  Escalated: 'Escaladé',
  Eligible: 'Éligible',
  Blocked: 'Bloqué',
  'Reasons & Gates': 'Motifs et filtres',
  'Matched via escalation rule': 'Sélectionné par une règle d’escalade',
  'All contact gates passed': 'Tous les filtres du contact sont passés',
  'Notification Ways & Commands': 'Voies et commandes de notification',
  'Send Test Alert': 'Envoyer une alerte test',
  'Live Test-Alert Delivery': 'Test d’envoi d’alerte en direct',
  'Dispatch a synthetic [FUSHINBAN TEST] alert through a safe built-in notifier channel (notify_log, notify_webhook, or notify_smtp).':
    'Envoyez une alerte synthétique [FUSHINBAN TEST] via un canal intégré sûr (notify_log, notify_webhook ou notify_smtp).',
  'Read-only ({role}): Admin role required to send live test alerts. Routing simulations above remain fully available.':
    'Lecture seule ({role}) : le rôle admin est requis pour envoyer des alertes de test en direct. Les simulations ci-dessus restent entièrement disponibles.',
  'Target Contact': 'Contact cible',
  'Channel (optional)': 'Canal (facultatif)',
  'Auto (contact default)': 'Auto (défaut du contact)',
  'Custom Test Message (optional)': 'Message de test personnalisé (facultatif)',
  '[FUSHINBAN TEST] On-call delivery check': '[FUSHINBAN TEST] Vérification d’envoi d’astreinte',
  'Dispatched alerts are prefixed with [FUSHINBAN TEST] and recorded in the audit log.':
    'Les alertes envoyées sont préfixées par [FUSHINBAN TEST] et consignées dans le journal d’audit.',
  'Latency: {value}': 'Latence : {value}',

  // components/operations/notifyDiagPure.ts
  'Notifications are disabled globally or on this object.':
    'Les notifications sont désactivées globalement ou sur cet objet.',
  'In Downtime': 'En maintenance',
  'An active downtime or maintenance period covers this object or parent host.':
    'Une maintenance planifiée ou une période de maintenance couvre cet objet ou son hôte parent.',
  'Problem is already acknowledged, suppressing further problem alerts.':
    'Le problème est déjà acquitté, ce qui supprime les nouvelles alertes.',
  Flapping: 'Instable (flapping)',
  'Object is flapping; problem and recovery alerts are muted until stable.':
    'L’objet oscille ; les alertes de problème et de rétablissement sont suspendues jusqu’à stabilisation.',
  'Root-Cause Impact': 'Impact d’une cause racine',
  'Suppressed because this object is a downstream impact of a root problem.':
    'Supprimée car cet objet est un impact en aval d’un problème racine.',
  'Parent Host Down': 'Hôte parent indisponible',
  'Service alert suppressed because its parent host is currently DOWN or UNREACHABLE.':
    'Alerte de service supprimée car son hôte parent est actuellement DOWN ou UNREACHABLE.',
  'Dependency Suppressed': 'Supprimée par dépendance',
  'A configured host or service dependency suppresses notifications for this target.':
    'Une dépendance d’hôte ou de service supprime les notifications pour cette cible.',
  'Outside Notification Period': 'Hors période de notification',
  'The simulated timestamp falls outside the object notification timeperiod.':
    'L’horodatage simulé se situe hors de la période de notification de l’objet.',
  'First Notification Delay': 'Délai avant première notification',
  'Problem duration has not yet passed the configured first_notification_delay.':
    'La durée du problème n’a pas encore dépassé first_notification_delay.',
  'State Option Disabled': 'Option d’état désactivée',
  'The simulated state or notification type is excluded by notification_options.':
    'L’état simulé ou le type de notification est exclu par notification_options.',
  'Problems Held (Failover)': 'Problèmes retenus (bascule)',
  'Scheduler failover hold window is temporarily deferring problem alerts.':
    'La fenêtre de retenue de bascule du scheduler diffère temporairement les alertes.',
  'No Eligible Contacts': 'Aucun contact éligible',
  'No resolved contact passed all delivery gates for this scenario.':
    'Aucun contact résolu n’a franchi tous les filtres d’envoi pour ce scénario.',
  'Suppressed ({reason})': 'Supprimée ({reason})',
  'Alert suppressed by gate "{code}".': 'Alerte supprimée par le filtre « {code} ».',
  'Contact has an active silence window at the simulated timestamp.':
    'Le contact a une absence active à l’horodatage simulé.',
  'Outside Contact Period': 'Hors période du contact',
  'Simulated timestamp is outside the contact or notification way timeperiod.':
    'L’horodatage simulé se situe hors de la période du contact ou de la voie de notification.',
  'Below Min Business Impact': 'Sous l’impact métier minimal',
  'Object effective business impact is lower than contact/way min_business_impact.':
    'L’impact métier réel de l’objet est inférieur au min_business_impact du contact ou de la voie.',
  'Option Mismatch': 'Option incompatible',
  'Contact notification options do not match this alert state or type.':
    'Les options de notification du contact ne correspondent pas à cet état ou type d’alerte.',
  'Below Minimum Importance': 'Sous l’importance minimale',
  'Object importance is below the contact minimum_importance threshold.':
    'L’importance de l’objet est inférieure au seuil minimum_importance du contact.',
  'Contact Alerts Disabled': 'Alertes désactivées pour le contact',
  'Host or service notifications are disabled on this contact.':
    'Les notifications d’hôte ou de service sont désactivées sur ce contact.',
  'Contact Not Found': 'Contact introuvable',
  'Referenced contact does not exist in the compiled configuration.':
    'Le contact référencé n’existe pas dans la configuration compilée.',
  'No Matching Way': 'Aucune voie correspondante',
  'None of the contact notification ways matched this scenario.':
    'Aucune voie de notification du contact ne correspond à ce scénario.',
  'Blocked ({reason})': 'Bloqué ({reason})',
  'Contact blocked by gate "{code}".': 'Contact bloqué par le filtre « {code} ».',
  'Service description is required when simulating a service.':
    'La description du service est obligatoire pour simuler un service.',
  'Notification number must be a positive whole number.':
    'Le numéro de notification doit être un entier positif.',
  'Problem duration must be a whole number of minutes between 0 and 43,200 (30 days).':
    'La durée du problème doit être un nombre entier de minutes entre 0 et 43 200 (30 jours).',
  'Invalid simulation timestamp.': 'Horodatage de simulation incorrect.',
  'Target contact is required.': 'Le contact cible est obligatoire.',

  // components/operations/retentionOverrides.ts
  'TTL overrides must be positive whole numbers (invalid: {fields}).':
    'Les durées doivent être des nombres entiers positifs (à corriger : {fields}).',

  // components/portal/AddToDashboard.tsx
  'Add to a dashboard': 'Ajouter à un tableau de bord',
  'Added to "{name}".': 'Ajouté à « {name} ».',
  'Stay here': 'Rester ici',
  'Open the dashboard': 'Ouvrir le tableau de bord',
  'Name of a new dashboard': 'Nom d’un nouveau tableau de bord',
  Create: 'Créer',

  // components/portal/CreateSavedViewForm.tsx
  'Description (optional)': 'Description (facultatif)',

  // components/portal/DashboardCard.tsx
  'Resize {title}: drag, or use the arrow keys': 'Redimensionner {title} : faites glisser, ou utilisez les flèches',
  'Drag to resize': 'Faites glisser pour redimensionner',
  'Duplicate {title}': 'Dupliquer {title}',
  Duplicate: 'Dupliquer',
  'Settings of "{title}"': 'Réglages de « {title} »',
  Settings: 'Réglages',
  'Open {title} in full': 'Ouvrir {title} en entier',
  'Open in full': 'Ouvrir en entier',
  'Drag to reorder': 'Glisser pour réorganiser',
  'Expand {title}': 'Agrandir {title}',
  'Focus fullscreen': 'Afficher en grand',
  '{w} cols × {h} rows': '{w} col. × {h} lignes',
  '{w} cols × Auto': '{w} col. × Auto',

  // components/portal/DashboardForm.tsx
  'Only me': 'Moi uniquement',
  'Some contact groups': 'Certains groupes de contacts',
  Everyone: 'Tout le monde',
  'Start from': 'Partir de',
  About: 'À propos de',
  'Choose at least one of them.': 'Choisissez-en au moins un.',
  'Leave it empty for the whole installation.': 'Laissez vide pour toute l’installation.',
  'Team (optional)': 'Équipe (facultatif)',
  'Who sees it': 'Qui le voit',
  'Only an administrator shares with everyone.': 'Seul un administrateur partage avec tout le monde.',
  'What they can do': 'Ce qu’ils peuvent faire',
  'Look at it': 'Le consulter',
  'Look at it and edit it': 'Le consulter et le modifier',
  'Contact groups': 'Groupes de contacts',
  'Pick from configured groups or press Enter to add a group.':
    'Choisissez dans les groupes configurés ou appuyez sur Entrée pour en ajouter un.',
  'Type or pick contact groups…': 'Saisissez ou choisissez des groupes…',
  'Add group…': 'Ajouter un groupe…',
  'Contact group suggestions': 'Suggestions de groupes de contacts',
  'Remove group {group}': 'Retirer le groupe {group}',
  'Open this one first': 'L’ouvrir en premier',
  'Create the dashboard': 'Créer le tableau de bord',

  // components/portal/EditorSide.tsx
  'As text': 'En texte',
  'Add an element': 'Ajouter un élément',
  'Expand editor panel': 'Déplier le panneau d’édition',
  'Collapse editor panel': 'Replier le panneau d’édition',
  Expand: 'Déplier',
  Collapse: 'Replier',

  // components/portal/LayoutText.tsx
  'This is not valid JSON.': 'Ce n’est pas du JSON valide.',
  'There is no list of "widgets" in it.': 'Il n’y a pas de liste « widgets » dedans.',
  'Element {position} has no known type.': 'L’élément {position} n’a pas de type connu.',
  'The dashboard as JSON': 'Le tableau de bord en JSON',
  'Change it here, paste that of another dashboard, or keep it with your configuration files.': 'Modifiez-le ici, collez celui d’un autre tableau de bord, ou gardez-le avec vos fichiers de configuration.',
  Apply: 'Appliquer',

  // components/portal/MeasurePicker.tsx
  'Measures shown': 'Mesures affichées',
  'None yet.': 'Aucune pour l’instant.',
  'Type a few letters…': 'Tapez quelques lettres…',
  'Matching hosts': 'Hôtes correspondants',
  'Pick a host first to see its available measures.':
    'Choisissez d’abord un hôte pour voir ses mesures disponibles.',
  added: 'ajoutée',
  'This check gives no measure.': 'Ce contrôle ne donne aucune mesure.',
  'Add {count} measures': 'Ajouter {count} mesures',
  'Add this measure': 'Ajouter cette mesure',
  'Write them as text': 'Les écrire en texte',
  'One measure per line': 'Une mesure par ligne',

  // components/portal/PortalDashboard.tsx
  'By Host Group': 'Par groupe d’hôtes',
  'By Service Group': 'Par groupe de services',
  'By Business Impact': 'Par impact métier',
  'owner: {owner}': 'propriétaire : {owner}',
  'Move {title} up': 'Monter {title}',
  'Move {title} down': 'Descendre {title}',
  'Remove {title}': 'Retirer {title}',
  'The dashboard could not be saved': 'Le tableau de bord n’a pas pu être enregistré',
  'Back to its own settings': 'Revenir à ses réglages',
  'Not saved yet': 'Pas encore enregistré',
  'No change yet': 'Aucun changement',
  'Choose a first element to add to this dashboard.': 'Choisissez un premier élément à ajouter à ce tableau de bord.',
  'This dashboard is empty: edit it to add its first element.': 'Ce tableau de bord est vide : modifiez-le pour ajouter son premier élément.',
  'This dashboard is empty.': 'Ce tableau de bord est vide.',
  'Measures and service levels are those chosen for this dashboard, whatever its scope.': 'Les mesures et les niveaux de service sont ceux choisis pour ce tableau de bord, quel que soit son périmètre.',
  Live: 'Direct',
  '15s': '15 s',
  '30s': '30 s',
  '60s': '60 s',
  'Undo layout change': 'Annuler la modification de mise en page',
  'Undo (Ctrl+Z)': 'Annuler (Ctrl+Z)',
  Undo: 'Annuler',
  'Redo layout change': 'Rétablir la modification de mise en page',
  'Redo (Ctrl+Shift+Z)': 'Rétablir (Ctrl+Maj+Z)',
  Redo: 'Rétablir',
  'Refresh cadence': 'Fréquence d’actualisation',
  'Resume auto-refresh': 'Reprendre l’actualisation automatique',
  'Pause auto-refresh': 'Mettre en pause l’actualisation automatique',
  'Refresh all widgets': 'Actualiser tous les éléments',

  // components/portal/SavedViewCard.tsx
  '· team: {team}': '· équipe : {team}',
  'Delete {name}': 'Supprimer {name}',
  'Opens first': 'S’ouvre en premier',
  '1 element': '1 élément',
  '{count} elements': '{count} éléments',

  // components/portal/WidgetSettings.tsx
  'A few figures, readable from afar.': 'Quelques chiffres, lisibles de loin.',
  'One bar: which part is well and which is not.': 'Une barre : quelle part va bien et laquelle non.',
  'One square each: hundreds of them at a glance.': 'Un carré chacun : des centaines d’un coup d’œil.',
  'One card each, with what there is to handle.': 'Une carte chacun, avec ce qu’il y a à traiter.',
  'One line each, with every figure.': 'Une ligne chacun, avec tous les chiffres.',
  'Open problems': 'Problèmes ouverts',
  Curves: 'Courbes',
  'How many at most': 'Combien au plus',
  'How fine': 'Finesse',
  Level: 'Niveau',
  'What comes right under the scope of the dashboard: narrow it, and this follows.': 'Ce qui vient juste sous le périmètre du tableau de bord : resserrez-le, et l’élément suit.',
  Automatic: 'Automatique',
  'Only what is left to handle': 'Seulement ce qui reste à traiter',
  Containing: 'Contenant',
  'Host, service or message': 'Hôte, service ou message',
  'That of the dashboard': 'Celle du tableau de bord',
  'That of each service level': 'Celle de chaque niveau de service',
  Text: 'Texte',
  '"# " starts a title and "- " an item of a list. Addresses become links.': '« # » commence un titre et « - » un élément de liste. Les adresses deviennent des liens.',
  Title: 'Titre',
  'Its own scope': 'Son propre périmètre',
  'Leave it empty to follow the dashboard.': 'Laissez vide pour suivre le tableau de bord.',
  'Width: {width} columns of {total}': 'Largeur : {width} colonnes sur {total}',
  'Height: as tall as needed': 'Hauteur : autant que nécessaire',
  'Height: {height} steps': 'Hauteur : {height} crans',

  // components/portal/dashboardTemplates.ts
  'Control room': 'Salle de supervision',
  'The whole installation at a glance, for a screen on the wall.': 'Toute l’installation d’un coup d’œil, pour un écran au mur.',
  'One team or one site': 'Une équipe ou un site',
  'One realm or one group: its hosts, its problems and what changed in it.': 'Un realm ou un groupe : ses hôtes, ses problèmes et ce qui y a changé.',
  'On call': 'Astreinte',
  'Only what nobody has taken care of yet, and the latest events.': 'Seulement ce que personne n’a encore pris en charge, et les derniers événements.',
  Blank: 'Vide',
  'Nothing yet: add the elements you want one by one.': 'Rien pour l’instant : ajoutez un à un les éléments que vous voulez.',

  // components/portal/portalWidgets.ts
  'SLA Compliance': 'Respect des SLA',
  Figures: 'Chiffres',
  Bar: 'Barre',
  'How a part of the installation is doing: one figure, a bar, squares, cards or lines.': 'Comment va une partie de l’installation : un chiffre, une barre, des carrés, des cartes ou des lignes.',
  'What is wrong, grouped by symptom or one by one.': 'Ce qui ne va pas, regroupé par symptôme ou un par un.',
  'Measures of any host or service: the last value, or its past as a curve.': 'Les mesures de n’importe quel hôte ou service : la dernière valeur, ou son passé en courbe.',
  Events: 'Événements',
  'The latest problems, state changes and notifications.': 'Les derniers problèmes, changements d’état et notifications.',
  'Which service levels are met, at risk or breached.': 'Quels niveaux de service sont tenus, menacés ou manqués.',
  'Instructions, contacts, links: whatever helps those who read the dashboard.': 'Des consignes, des contacts, des liens : tout ce qui aide ceux qui lisent le tableau de bord.',

  // components/portal/savedViewHelpers.ts
  view: 'lecture',
  edit: 'modification',
  Private: 'Privée',
  'Groups: {groups} ({access})': 'Groupes : {groups} ({access})',
  team: 'équipe',
  'All teams ({access})': 'Toutes les équipes ({access})',
  Dashboard: 'Tableau de bord',

  // components/portal/widgets/CountersWidget.tsx
  'Hosts UP': 'Hôtes UP',
  'Services OK': 'Services OK',

  // components/portal/widgets/EventsWidget.tsx
  'Loading events…': 'Chargement des événements…',
  'Unable to load recent events': 'Impossible de charger les événements récents',
  'No recent events.': 'Aucun événement récent.',

  // components/portal/widgets/MeasuresWidget.tsx
  'No measure in this period': 'Aucune mesure sur cette période',
  'No measure chosen yet. Choose some in the settings, or open any service and add one of its measures to this dashboard.': 'Aucune mesure choisie pour l’instant. Choisissez-en dans les réglages, ou ouvrez n’importe quel service et ajoutez une de ses mesures à ce tableau de bord.',
  'Loading measures…': 'Chargement des mesures…',
  'Unable to load the measures': 'Impossible de charger les mesures',
  'Only the first {count} measures are shown.': 'Seules les {count} premières mesures sont affichées.',

  // components/portal/widgets/NoteWidget.tsx
  'Nothing written yet.': 'Rien d’écrit pour l’instant.',

  // components/portal/widgets/ProblemsWidget.tsx
  'Loading root problems…': 'Chargement des problèmes racines…',
  'Unable to verify root problems': 'Impossible de vérifier les problèmes racines',
  'All clear — no open root problems.': 'Tout va bien : aucun problème racine en cours.',
  '{shown} of {total} shown: see them all': '{shown} affichés sur {total} : tout voir',

  // components/portal/widgets/SLASummaryWidget.tsx
  'Evaluating SLAs…': 'Calcul des SLA…',
  'Unable to load SLA summary': 'Impossible de charger le résumé des SLA',
  Met: 'Respectés',
  'At Risk': 'Menacés',
  Breached: 'Dépassés',
  '{count} burning/exhausted SLO': '{count} SLO en consommation ou épuisé',
  '{count} burning/exhausted SLOs': '{count} SLO en consommation ou épuisés',

  // components/portal/widgets/SeriesChart.tsx
  'Curves of {count} measures': 'Courbes de {count} mesures',
  'Last values': 'Dernières valeurs',
  'Fit to data': 'Ajuster aux données',
  'All series hidden': 'Toutes les séries sont masquées',
  'Inspect {label}': 'Inspecter {label}',

  // components/portal/widgets/StatusWidget.tsx
  'Nothing to show: all is well here.': 'Rien à afficher : tout va bien ici.',

  // components/portal/widgets/WeatherWidget.tsx
  'Unable to load service weather': 'Impossible de charger la météo des services',

  // components/problems/ProblemGroupList.tsx & ProblemList.tsx
  '{problems} in one group, {unhandled}': '{problems} en un seul groupe, {unhandled}',
  '{problems} in {groups} groups, {unhandled}': '{problems} en {groups} groupes, {unhandled}',
  groups: 'groupes',
  'Bulk problem actions': 'Actions groupées sur les problèmes',
  'Select all visible problems': 'Sélectionner tous les problèmes visibles',
  'Select all visible': 'Tout sélectionner',
  'j/k navigate · Enter inspect · a ack · d downtime · r recheck':
    'j/k parcourir · Entrée inspecter · a acquitter · d maintenance · r recontrôler',
  Less: 'Moins',
  More: 'Plus',

  // components/problems/problemFilters.ts
  Symptom: 'Symptôme',
  'One by one': 'Un par un',

  // components/reports/AlertSummaryTab.tsx
  'Aggregating alerts…': 'Calcul des alertes…',
  'Unable to load alert summary': 'Impossible de charger le résumé des alertes',
  Target: 'Cible',
  Total: 'Total',
  'Severity Breakdown': 'Répartition par gravité',
  'Last Alert': 'Dernière alerte',
  'No alerts recorded in this window.': 'Aucune alerte sur cette période.',

  // components/reports/AvailabilityTab.tsx
  'Include SOFT states': 'Inclure les états SOFT',
  'Computing availability…': 'Calcul de la disponibilité…',
  'Unable to load availability report': 'Impossible de charger la disponibilité',
  Breakdown: 'Répartition',
  Indeterminate: 'Indéterminé',
  'No monitored objects found in this window.': 'Aucun objet supervisé sur cette période.',

  // components/reports/HistogramTab.tsx
  'Bucket:': 'Regrouper par :',
  'Histogram bucket size': 'Regroupement de l’histogramme',
  Hour: 'Heure',
  Day: 'Jour',
  'Building histogram…': 'Calcul de l’histogramme…',
  'Unable to load histogram report': 'Impossible de charger l’histogramme',
  'Alert histogram chart': 'Histogramme des alertes',
  'Total transitions: {count}': 'Changements d’état : {count}',
  'No state transitions in this window.': 'Aucun changement d’état sur cette période.',

  // components/reports/SlaComplianceTab.tsx
  'Simulate default target for unconfigured objects':
    'Simuler un objectif par défaut pour les objets sans SLA',
  'Target (%)': 'Objectif (%)',
  'Export SLA CSV': 'Exporter en CSV les SLA',
  'Evaluating SLA compliance…': 'Calcul du respect des SLA…',
  'Unable to load SLA compliance': 'Impossible de charger le respect des SLA',
  Tracked: 'Suivis',
  'Loading daily SLA trend…': 'Chargement de la tendance quotidienne…',
  'Unable to load daily SLA trend': 'Impossible de charger la tendance quotidienne',
  'Daily SLA Trend & Error Budget Burn-down':
    'Tendance quotidienne et consommation du budget d’erreur',
  'All tracked objects': 'tous les objets suivis',
  'Show all': 'Tout afficher',
  'Daily SLA availability trend': 'Tendance quotidienne de la disponibilité',
  'Target: {pct}%': 'Objectif : {pct} %',
  'Unplanned downtime: {duration}': 'Indisponibilité non prévue : {duration}',
  'Active SLA Alerts ({count})': 'Alertes SLA en cours ({count})',
  Object: 'Objet',
  'Window / Period': 'Fenêtre et période',
  Actual: 'Mesuré',
  Margin: 'Marge',
  'Show the daily trend': 'Afficher la tendance quotidienne',
  'Error Budget Left': 'Budget d’erreur restant',
  Outages: 'Incidents',
  History: 'Historique',
  'Outage history for {object}': 'Historique des incidents pour {object}',
  'No host or service declares {directive}. Enable the simulation above or add it to the configuration.':
    'Aucun hôte ni service ne déclare {directive}. Activez la simulation ci-dessus ou ajoutez-la à la configuration.',
  'Burn Rate & Forecast': 'Consommation et prévision',
  'Filter burning/exhausted SLOs': 'Filtrer les SLO en consommation ou épuisés',
  'Showing burning/exhausted only · Click to show all':
    'SLO en consommation ou épuisés uniquement · Tout afficher',
  'Showing {shown} burning/exhausted of {total} tracked SLOs':
    '{shown} SLO en consommation ou épuisés sur {total} suivis',
  'Budget Exhausted (no active burn)': 'Budget épuisé (aucune consommation active)',
  'No active burn': 'Aucune consommation active',
  'Burn Rate': 'Consommation',
  Forecast: 'Prévision',
  'Burn rate unavailable for historical periods':
    'Taux de consommation indisponible pour les périodes passées',
  '1h window: {rate} ({avail}% availability)':
    'Fenêtre 1 h : {rate} ({avail} % de disponibilité)',
  '6h window: {rate} ({avail}% availability)':
    'Fenêtre 6 h : {rate} ({avail} % de disponibilité)',
  '24h window: {rate} ({avail}% availability)':
    'Fenêtre 24 h : {rate} ({avail} % de disponibilité)',
  'Estimated exhaustion: {timestamp}': 'Épuisement estimé : {timestamp}',
  'No error budget exhaustion projected': 'Aucun épuisement du budget d’erreur prévu',
  'Error budget consumed: {pct}%': 'Budget d’erreur consommé : {pct} %',

  // components/reports/sloBurnRatePure.ts
  'Budget Exhausted': 'Budget épuisé',
  Exhausted: 'Épuisé',
  'Fast Burn (Page)': 'Consommation rapide (Astreinte)',
  'Fast Burn': 'Consommation rapide',
  'Slow Burn (Ticket)': 'Consommation lente (Ticket)',
  'Slow Burn': 'Consommation lente',
  'Healthy Burn': 'Consommation saine',
  OK: 'OK',
  'Budget exhausted': 'Budget épuisé',
  'Exhausts in {duration}': 'Épuisement dans {duration}',

  // components/users/UserModals.tsx
  Username: 'Nom d’utilisateur',
  'Display Name': 'Nom affiché',
  Role: 'Rôle',
  'Contact scope (optional)': 'Contact associé (facultatif)',
  'oncall-sre (leave blank for unrestricted)': 'oncall-sre (vide : aucune restriction)',
  'Restrict visibility to hosts/services assigned to this contact.':
    'Ne montre que les hôtes et services de ce contact.',
  'Delegated config editing': 'Édition déléguée de la configuration',
  'Allows this contact-scoped user to edit host and service .cfg files within their own contact scope.':
    'Permet à cette personne de modifier les hôtes et services de son contact.',
  'Reset Password (optional)': 'Nouveau mot de passe (facultatif)',
  'Minimum 8 characters': '8 caractères au moins',
  'Leave blank to keep current password (8–72 chars)':
    'Vide : le mot de passe ne change pas (8 à 72 caractères)',
  'New User': 'Nouvel utilisateur',
  'Creating…': 'Création…',
  'Create User': 'Créer l’utilisateur',
  'Edit User': 'Modifier l’utilisateur',
  'Saving…': 'Enregistrement…',
  'Save Changes': 'Enregistrer',
  'Delete User': 'Supprimer l’utilisateur',
  'Permanently remove user {name}? Their active sessions will no longer be valid.':
    'Supprimer définitivement l’utilisateur {name} ? Ses sessions ouvertes ne seront plus valables.',

  // components/users/UsersTable.tsx
  'Contact Scope': 'Contact associé',
  Created: 'Créé le',
  'No users configured.': 'Aucun utilisateur.',
  you: 'vous',
  unrestricted: 'sans restriction',
  Edit: 'Modifier',
  'Cannot delete your own account': 'Vous ne pouvez pas supprimer votre propre compte',
  Delete: 'Supprimer',

  // explore/selection.ts
  'Host groups': 'Groupes d’hôtes',
  'Service groups': 'Groupes de services',
  'Business impacts': 'Impacts métier',
  Checks: 'Contrôles',
  'Host group': 'Groupe d’hôtes',
  'Service group': 'Groupe de services',
  Check: 'Contrôle',
  'Business impact {value}': 'Impact métier {value}',
  'No group': 'Sans groupe',

  // explore/targets.ts
  'Host check': 'Contrôle de l’hôte',

  // hooks/useClipboardCopy.ts
  'Unable to copy to clipboard. Please copy the generated .cfg manually.':
    'Copie impossible. Copiez le .cfg généré à la main.',
  'Clipboard API unavailable': 'Presse-papiers indisponible',
  'Unable to copy to clipboard: {error}': 'Copie impossible : {error}',

  // pages/BusinessIndicatorsPage.tsx
  'Administrator or delegated config editor access is required to stage drafts.':
    'Il faut être administrateur ou éditeur délégué pour créer un brouillon.',
  'Run preview first': 'Lancez d’abord l’aperçu',
  'Staged into draft {id}.': 'Ajouté au brouillon {id}.',
  'Staging draft failed': 'Impossible de créer le brouillon',
  'Business Indicators & Clusters': 'Indicateurs métier et grappes',
  'Combine host and service checks into high-level business indicators using Shinken bp_rule expressions, with live evaluation.':
    'Combinez des contrôles d’hôtes et de services en indicateurs métier avec les expressions bp_rule de Shinken, évaluées en direct.',
  'Cluster Rule Builder': 'Construire une règle',
  'Virtual Host': 'Hôte virtuel',
  'Indicator Name': 'Nom de l’indicateur',
  'Business Impact (0–5)': 'Impact métier (0 à 5)',
  'Check Interval (s)': 'Intervalle de contrôle (s)',
  'Expression (bp_rule)': 'Expression (bp_rule)',
  'Evaluate Live Preview': 'Évaluer en direct',
  'Live Result & Generated Config': 'Résultat en direct et configuration générée',
  'Evaluating cluster expression…': 'Évaluation de l’expression…',
  'Unable to evaluate cluster expression': 'Impossible d’évaluer l’expression',
  'Click “Evaluate Live Preview” to test your cluster expression against live states.':
    'Cliquez sur « Évaluer en direct » pour essayer l’expression sur les états actuels.',
  'Normalized Expression': 'Expression normalisée',
  Explanation: 'Explication',
  'Generated .cfg block': 'Bloc .cfg généré',
  'Stage to Draft': 'Mettre en brouillon',
  'Active Business Indicators ({count})': 'Indicateurs métier en service ({count})',
  'Loading active business indicators…': 'Chargement des indicateurs métier…',
  'Unable to load active business indicators': 'Impossible de charger les indicateurs métier',
  'No bp_rule services configured yet.': 'Aucun service bp_rule configuré.',

  // pages/ConfigPage.tsx
  'File Editor': 'Fichiers',
  'Object Forms': 'Formulaires',
  'Change Drafts': 'Brouillons',
  'Validator Sandbox': 'Validation d’essai',
  'Legacy Importer': 'Import',
  'Compiled Objects': 'Objets compilés',
  'Reloaded ({hash})': 'Configuration rechargée ({hash})',
  Reloaded: 'Configuration rechargée',
  'Reload failed': 'Échec du rechargement',
  'Active compiled snapshot, live hot reload, and Nagios/Shinken .cfg validation sandbox.':
    'Configuration en service, rechargement à chaud et validation d’essai des .cfg Nagios et Shinken.',
  'loaded {date}': 'chargée le {date}',
  'Reloading…': 'Rechargement…',
  'Hot Reload Arbiter': 'Recharger l’Arbiter',
  'Configuration sections': 'Sections de la configuration',
  'Time periods': 'Périodes',
  'Loading active configuration snapshot…': 'Chargement de la configuration en service…',
  'Unable to load compiled configuration snapshot':
    'Impossible de charger la configuration en service',

  // pages/DiscoveryPage.tsx
  'Discovery scan failed': 'Échec de l’analyse',
  'Inventory analysis failed': 'Échec de l’analyse de l’inventaire',
  'Failed to apply configuration': 'Impossible d’appliquer la configuration',
  'Config file changed concurrently; retry applying or open Config Editor.':
    'Le fichier a changé entre-temps : réessayez ou ouvrez l’éditeur de configuration.',
  'Network Discovery': 'Découverte du réseau',
  'Probe hosts & CIDRs, match discovery rules, and generate ready-to-validate Nagios/Shinken configuration.':
    'Sonde des hôtes et des blocs CIDR, applique les règles de découverte et génère une configuration Nagios/Shinken à valider.',
  'Refresh History': 'Actualiser l’historique',
  'Auto-Config Rules ({count})': 'Règles de configuration automatique ({count})',
  'Active discoveryrule directives automatically assign templates, host groups, services, and realms.':
    'Les règles discoveryrule en service attribuent modèles, groupes d’hôtes, services et realms.',
  'Loading discovery rules…': 'Chargement des règles de découverte…',
  'Unable to load discovery rules': 'Impossible de charger les règles de découverte',
  'No discovery rules loaded. Add {block} blocks in your config to automate template assignment.':
    'Aucune règle de découverte. Ajoutez des blocs {block} à votre configuration pour attribuer les modèles d’office.',
  'ports: {ports}': 'ports : {ports}',
  any: 'tous',
  'template: {name}': 'modèle : {name}',
  'realm: {name}': 'realm : {name}',
  'Collector / API Inventory Import': 'Import d’inventaire',
  'Inventory assets JSON': 'Inventaire en JSON',
  'Analyzing…': 'Analyse…',
  'Analyze & Auto-Configure': 'Analyser et configurer',
  'Launch Discovery Scan': 'Lancer une analyse',
  'Read-only ({role}): Admin role required to run scans':
    'Lecture seule ({role}) : il faut être admin pour lancer une analyse',
  'Targets (IP, hostname, or CIDR)': 'Cibles (IP, nom d’hôte ou CIDR)',
  '127.0.0.1 or 10.0.0.0/24': '127.0.0.1 ou 10.0.0.0/24',
  'TCP Ports (comma-separated)': 'Ports TCP (séparés par des virgules)',
  'Scanning…': 'Analyse…',
  'Run Scan': 'Lancer l’analyse',
  'Loading previous discovery runs…': 'Chargement des analyses précédentes…',
  'Unable to load discovery scan history': 'Impossible de charger l’historique des analyses',
  'No discovery runs recorded yet. Launch a scan above to inspect open ports and generate configuration.':
    'Aucune analyse pour l’instant. Lancez-en une ci-dessus pour voir les ports ouverts et générer une configuration.',

  // pages/DowntimesPage.tsx
  '{label} succeeded.': '{label} : effectué.',
  '{label} failed': '{label} : échec',
  'Global view of scheduled maintenance windows, operator comments, and active acknowledgements.':
    'Toutes les maintenances prévues, les commentaires et les acquittements en cours.',
  'Annotation category': 'Catégorie',
  Downtimes: 'Maintenances',
  Comments: 'Commentaires',
  Acknowledgements: 'Acquittements',
  'Filter by host': 'Filtrer par hôte',
  'Filter host…': 'Filtrer un hôte…',
  'Active only': 'En cours seulement',
  'Loading downtimes…': 'Chargement des maintenances…',
  'Unable to load downtimes': 'Impossible de charger les maintenances',
  'No downtimes found.': 'Aucune maintenance.',
  'Cancel downtime': 'Annuler la maintenance',
  'Loading comments…': 'Chargement des commentaires…',
  'Unable to load comments': 'Impossible de charger les commentaires',
  Content: 'Contenu',
  'No comments found.': 'Aucun commentaire.',
  'Delete comment': 'Supprimer le commentaire',
  'Loading acknowledgements…': 'Chargement des acquittements…',
  'Unable to load acknowledgements': 'Impossible de charger les acquittements',
  'Remove acknowledgement': 'Retirer l’acquittement',
  Remove: 'Retirer',

  // pages/EventConsolePage.tsx
  'Failed to load older events': 'Impossible de charger les événements plus anciens',
  'Bulk acknowledge': 'Acquittement groupé',
  'event(s)': 'événement(s)',
  'Bulk event actions': 'Actions groupées sur les événements',
  'Select all visible events': 'Sélectionner tous les événements visibles',
  'Unified event tray pinning open root problems above paginated state transitions and notifications.':
    'Tous les événements : les problèmes racines en cours restent en haut, suivis des changements d’état et des notifications.',
  'Filter host, service, message…': 'Filtrer par hôte, service, message…',
  'Event kind': 'Type d’événement',
  Problem: 'Problème',
  'State change': 'Changement d’état',
  Notification: 'Notification',
  'All kinds': 'Tous les types',
  'Root problems': 'Problèmes racines',
  'State changes': 'Changements d’état',
  'Event state': 'État de l’événement',
  'All states': 'Tous les états',
  'Unhandled only': 'Non traités seulement',
  '{count} open root problem(s) pinned at top — never hidden behind recent log noise':
    '{count} problème(s) racine(s) en cours maintenu(s) en haut, devant les événements récents',
  'Loading event console…': 'Chargement de la console d’événements…',
  'Unable to load event console': 'Impossible de charger la console d’événements',
  Select: 'Sélection',
  Time: 'Date',
  Message: 'Message',
  'No matching events.': 'Aucun événement ne correspond.',
  'Select {name}': 'Sélectionner {name}',
  'Loading older events…': 'Chargement des événements plus anciens…',
  'Load older events': 'Charger les événements plus anciens',
  Search: 'Recherche',
  'Clear search filter': 'Effacer le filtre de recherche',
  'Clear kind filter': 'Effacer le filtre de type',
  'Clear time range filter': 'Effacer le filtre de période',
  'Clear unhandled filter': 'Effacer le filtre non traités',
  'Remove {field} filter': 'Retirer le filtre {field}',
  'Clear all': 'Tout effacer',
  'Time range': 'Période',
  'No active problem events visible': 'Aucun événement de problème actif visible',
  'Historical event — not an active problem': 'Événement historique — pas un problème actif',
  'j/k navigate · Enter inspect · a ack · s snooze · d downtime · r recheck':
    'j/k parcourir · Entrée inspecter · a acquitter · s reporter · d maintenance · r recontrôler',

  // pages/ExplorerPage.tsx
  'j/k navigate · Enter open · i inspect':
    'j/k parcourir · Entrée ouvrir · i inspecter',
  Everything: 'Tout',
  'With problems': 'En problème',
  'Worst first': 'Le pire d’abord',
  'Most problems first': 'Le plus de problèmes d’abord',
  'Largest first': 'Le plus gros d’abord',
  'By name': 'Par nom',
  Squares: 'Carrés',
  Cards: 'Cartes',
  Lines: 'Lignes',
  'From the whole installation down to one service: click an element to go into it.': 'De toute l’installation jusqu’à un seul service : cliquez sur un élément pour y entrer.',
  'What is wrong here?': 'Qu’est-ce qui ne va pas ici ?',
  Summary: 'Résumé',
  'Services in trouble': 'Services en problème',
  'Level of detail': 'Niveau de détail',
  'What to show': 'Ce qu’il faut montrer',
  'Find by name': 'Chercher par nom',
  'Find by name…': 'Chercher par nom…',
  'Remove this filter': 'Retirer ce filtre',
  Order: 'Ordre',
  Display: 'Affichage',
  'Reading the installation…': 'Lecture de l’installation…',
  'Unable to read the installation': 'Impossible de lire l’installation',
  'Nothing matches these filters here.': 'Rien ne correspond à ces filtres ici.',
  'Nothing is monitored here.': 'Rien n’est supervisé ici.',
  'Show everything': 'Tout montrer',

  // pages/HistoryPage.tsx
  'State Alerts': 'Changements d’état',
  'State transitions, Reactionner alert deliveries, and operator audit logs.':
    'Changements d’état, alertes envoyées et actions des utilisateurs.',
  'History log category': 'Catégorie d’historique',
  'Search history and audit logs': 'Chercher dans l’historique et l’audit',
  'Search host, actor, action, output…': 'Chercher un hôte, un auteur, une action, une sortie…',
  'Page {page} · {count} rows': 'Page {page} · {count} lignes',
  'Previous history page': 'Page précédente de l’historique',
  'Next history page': 'Page suivante de l’historique',
  'Loading logs…': 'Chargement de l’historique…',
  'Unable to load history & audit logs': 'Impossible de charger l’historique et l’audit',
  'History entries': 'Entrées de l’historique',
  'No entries recorded yet.': 'Aucune entrée pour l’instant.',
  Result: 'Résultat',
  Actor: 'Auteur',
  Details: 'Détails',
  'Service:': 'Service :',
  'Clear host filter': 'Effacer le filtre d’hôte',
  'Clear service filter': 'Effacer le filtre de service',
  'Clear custom time range': 'Effacer la période personnalisée',

  // pages/HostDetailPage.tsx
  'Forced check scheduled for host {name}.': 'Contrôle forcé demandé pour l’hôte {name}.',
  'Force check failed': 'Échec du contrôle forcé',
  'Back to Hosts': 'Retour aux hôtes',
  'Loading host details…': 'Chargement de l’hôte…',
  'Unable to load host {name}': 'Impossible de charger l’hôte {name}',
  'attempt {attempt}/{max}': 'essai {attempt}/{max}',
  'last check': 'dernier contrôle',
  'Caused by root problem:': 'Causé par le problème racine :',
  'No service is defined on this host.': 'Aucun service sur cet hôte.',
  'Recent State History': 'Derniers changements d’état',
  'No transitions yet.': 'Aucun changement d’état.',
  'Command dispatched successfully.': 'Commande envoyée.',

  // pages/HostsPage.tsx
  'Failed to load more hosts': 'Impossible de charger plus d’hôtes',
  'Bulk recheck': 'Contrôle groupé',
  'host(s)': 'hôte(s)',
  'Bulk downtime': 'Maintenance groupée',
  'Live inventory with parent reachability, realms, and business impact.':
    'Tous les hôtes en direct : accessibilité, realm et impact métier.',
  'Filter hosts': 'Filtrer les hôtes',
  'Filter by host, alias, IP, output…': 'Filtrer par hôte, alias, IP, sortie…',
  'Filter hosts by state': 'Filtrer les hôtes par état',
  'Filter hosts by realm': 'Filtrer les hôtes par realm',
  'Realm…': 'Realm…',
  'Filter hosts by hostgroup': 'Filtrer les hôtes par groupe',
  'Hostgroup…': 'Groupe d’hôtes…',
  'Bulk host actions': 'Actions sur les hôtes sélectionnés',
  'Loading hosts…': 'Chargement des hôtes…',
  'Unable to load hosts inventory': 'Impossible de charger les hôtes',
  hosts: 'hôtes',
  'Select all visible hosts': 'Sélectionner tous les hôtes affichés',
  Flags: 'Marques',
  'Last Check': 'Dernier contrôle',
  'No hosts match current filters.': 'Aucun hôte ne correspond aux filtres.',
  'Select host {name}': 'Sélectionner l’hôte {name}',

  // pages/LivestatusPage.tsx
  'Root Problem Hosts': 'Hôtes en problème racine',
  'Critical / Warning Services': 'Services CRITICAL ou WARNING',
  'BP Rule Services': 'Services à règle métier',
  'Stats by Service State': 'Nombre de services par état',
  'Cluster Status': 'État du cluster',
  'Query failed': 'Échec de la requête',
  'Livestatus Query Console': 'Console de requêtes Livestatus',
  'Run live Nagios/Shinken Livestatus queries against the cluster state store.':
    'Interrogez l’état du cluster avec des requêtes Livestatus Nagios/Shinken.',
  'Livestatus Query': 'Requête Livestatus',
  'Running…': 'Exécution…',
  'Execute Query': 'Exécuter la requête',
  '{count} row(s) in {ms}ms': '{count} ligne(s) en {ms} ms',
  'Table view': 'Vue en tableau',
  'JSON view': 'Vue JSON',

  // pages/LoginPage.tsx
  'SSO sign-in failed ({code}): {reason}': 'Échec de la connexion SSO ({code}) : {reason}',
  'SSO sign-in failed: {reason}': 'Échec de la connexion SSO : {reason}',
  'Sign-in failed': 'Échec de la connexion',
  'Distributed Monitoring Console': 'Console de supervision distribuée',
  'Enter username': 'Votre nom d’utilisateur',
  'Enter password': 'Votre mot de passe',
  'Signing in…': 'Connexion…',
  'Sign in': 'Se connecter',
  or: 'ou',
  'Sign in with {provider}': 'Se connecter avec {provider}',
  'Development mode: the first account comes from {user} and {password}.':
    'Mode développement : le premier compte vient de {user} et {password}.',

  // pages/NotFoundPage.tsx
  'Page not found': 'Page introuvable',
  'Nothing at {path}. The link may be outdated or mistyped.':
    'Rien à l’adresse {path}. Le lien est peut-être ancien ou mal saisi.',
  'Go to the overview': 'Aller à la vue d’ensemble',

  // pages/OperationsPage.tsx
  'Operations & Maintenance': 'Exploitation et entretien',
  'Contact alert silences, Nagios/Shinken external command pipe, and database retention maintenance.':
    'Absences de contacts, commandes externes Nagios/Shinken et conservation des données.',
  'Refresh All': 'Tout actualiser',

  // pages/PacksPage.tsx
  'Failed to install pack {name}': 'Impossible d’installer le pack {name}',
  'Turnkey configuration packs with commands, templates, discovery rules, and triggers.':
    'Packs prêts à l’emploi : commandes, modèles, règles de découverte et déclencheurs.',
  '{installed} / {total} installed': '{installed} / {total} installés',
  'Installed pack': 'Pack installé :',
  'Filter packs by category': 'Filtrer les packs par catégorie',
  'Filter monitoring packs': 'Filtrer les packs',
  'Filter packs or tags…': 'Filtrer par pack ou étiquette…',
  'Loading monitoring packs…': 'Chargement des packs…',
  'Unable to load monitoring packs': 'Impossible de charger les packs',
  'No monitoring packs match your filter.': 'Aucun pack ne correspond au filtre.',
  Installed: 'Installé',
  Available: 'Disponible',
  'Hide .cfg files ({count})': 'Masquer les fichiers .cfg ({count})',
  'Preview .cfg files ({count})': 'Voir les fichiers .cfg ({count})',
  '{count} config file': '{count} fichier de configuration',
  '{count} config files': '{count} fichiers de configuration',
  'Installing…': 'Installation…',
  'Reinstall Pack': 'Réinstaller',
  'Install Pack': 'Installer',
  'Admin role required': 'Réservé aux admins',

  // pages/PortalsPage.tsx
  'Save failed': 'Échec de l’enregistrement',
  '{name} (copy)': '{name} (copie)',
  '"{name}" is deleted.': '« {name} » est supprimé.',
  'All dashboards': 'Tous les tableaux de bord',
  'Go to another dashboard': 'Aller à un autre tableau de bord',
  'What you want to keep in sight, from one figure to every detail, for you or for your team.': 'Ce que vous voulez garder sous les yeux, d’un seul chiffre à tous les détails, pour vous ou votre équipe.',
  'New dashboard': 'Nouveau tableau de bord',
  'TV Playlist': 'Rotation TV',
  'TV Playlist controls': 'Commandes de la rotation TV',
  'Previous dashboard': 'Tableau de bord précédent',
  'Resume playlist': 'Reprendre la rotation',
  'Pause playlist': 'Mettre la rotation en pause',
  'Next dashboard': 'Tableau de bord suivant',
  'Stop playlist': 'Arrêter la rotation',
  'Loading the dashboards…': 'Chargement des tableaux de bord…',
  'Unable to load the dashboards': 'Impossible de charger les tableaux de bord',
  'Name and sharing': 'Nom et partage',
  'This dashboard no longer exists, or is not shared with you.': 'Ce tableau de bord n’existe plus, ou n’est pas partagé avec vous.',
  'No dashboard yet: start from a template, then change whatever you want in it.': 'Aucun tableau de bord pour l’instant : partez d’un modèle, puis changez-y tout ce que vous voulez.',
  'Create the first one': 'Créer le premier',
  'My dashboards': 'Mes tableaux de bord',
  'Shared with me': 'Partagés avec moi',
  'Delete "{name}"?': 'Supprimer « {name} » ?',
  'It cannot be brought back.': 'Il ne pourra pas être récupéré.',
  'It cannot be brought back, and disappears for everyone it is shared with.': 'Il ne pourra pas être récupéré, et disparaît pour tous ceux avec qui il est partagé.',

  // pages/ProblemsPage.tsx
  'Failed to load more root problems': 'Impossible de charger plus de problèmes racines',
  'Forced check scheduled for {label}.': 'Contrôle forcé demandé pour {label}.',
  'Filter root problems': 'Filtrer les problèmes racines',
  'Filter root problems by host, service, output…': 'Filtrer par hôte, service, sortie…',
  'Filter problems by realm': 'Filtrer les problèmes par realm',
  'Analyzing causal graph…': 'Recherche des causes…',
  'Unable to verify root problems — Broker API error':
    'Problèmes racines inconnus : erreur de l’API du Broker',
  'root problems': 'problèmes racines',
  'No root problem matches these filters. There may be others.':
    'Aucun problème racine ne correspond à ces filtres. Il peut y en avoir d’autres.',
  'Clear filters': 'Effacer les filtres',
  'Zero root problems detected across the cluster.': 'Aucun problème racine sur le cluster.',
  'Collapse impacts for {name}': 'Replier les impacts de {name}',
  'Expand impacts for {name}': 'Déplier les impacts de {name}',
  Recheck: 'Recontrôler',
  'Suppressed Downstream Impacts ({count})': 'Impacts en aval, sans alerte ({count})',
  'The problems could not be exported.': 'Les problèmes n’ont pas pu être exportés.',
  'What has to be repaired, the most important first. What only suffers from another problem is counted under it.': 'Ce qu’il faut réparer, le plus important d’abord. Ce qui souffre seulement d’un autre problème est compté avec lui.',
  'Group by': 'Regrouper par',
  'Filter problems by host group': 'Filtrer les problèmes par groupe d’hôtes',
  'Host group…': 'Groupe d’hôtes…',
  'Filter problems by service group': 'Filtrer les problèmes par groupe de services',
  'Service group…': 'Groupe de services…',
  'Filter problems by state': 'Filtrer les problèmes par état',
  'Only what nobody handles': 'Seulement ce dont personne ne s’occupe',

  // pages/ReportsPage.tsx
  'Last 24h': '24 dernières heures',
  'Last 7d': '7 derniers jours',
  'Last 30d': '30 derniers jours',
  'Object default (fushinban_sla_window)': 'Fenêtre de l’objet (fushinban_sla_window)',
  'Rolling 24h': '24 h glissantes',
  'Rolling 7d': '7 jours glissants',
  'Rolling 30d': '30 jours glissants',
  'This month (calendar)': 'Ce mois-ci',
  'This quarter (calendar)': 'Ce trimestre',
  'This year (calendar)': 'Cette année',
  'Nagios 4 availability percentages, top alert producers, and alert frequency histograms.':
    'Disponibilité façon Nagios 4, objets qui alertent le plus et fréquence des alertes.',
  'Report type': 'Type de rapport',
  'Availability / SLA': 'Disponibilité',
  'Alert Summary': 'Résumé des alertes',
  Histogram: 'Histogramme',
  'SLA window': 'Fenêtre de SLA',
  'Report range': 'Période du rapport',
  'Filter by host…': 'Filtrer par hôte…',
  'Filter by service': 'Filtrer par service',
  'Filter by service…': 'Filtrer par service…',

  // pages/ServiceDetailPage.tsx
  'Forced check scheduled for {host} / {service}.':
    'Contrôle forcé demandé pour {host} / {service}.',
  'Back to Services': 'Retour aux services',
  'Loading service details…': 'Chargement du service…',
  'Unable to load service {host} / {service}':
    'Impossible de charger le service {host} / {service}',
  'host:': 'hôte :',
  'Business Process Rule': 'Règle métier',
  'Root cause:': 'Cause racine :',
  'State Transitions': 'Changements d’état',
  'No state transitions recorded yet.': 'Aucun changement d’état pour l’instant.',

  // pages/ServicesPage.tsx
  'Failed to load more services': 'Impossible de charger plus de services',
  'service(s)': 'service(s)',
  'Active checks, passive checks, and composite Business Process rules.':
    'Contrôles actifs, contrôles passifs et règles métier.',
  'Filter services': 'Filtrer les services',
  'Filter by host, service, output…': 'Filtrer par hôte, service, sortie…',
  'Filter services by state': 'Filtrer les services par état',
  'Filter services by realm': 'Filtrer les services par realm',
  'Filter services by servicegroup': 'Filtrer les services par groupe',
  'Servicegroup…': 'Groupe de services…',
  'BP Rules only': 'Règles métier seulement',
  'Bulk service actions': 'Actions sur les services sélectionnés',
  'Loading services…': 'Chargement des services…',
  'Unable to load services inventory': 'Impossible de charger les services',
  services: 'services',
  'Select all visible services': 'Sélectionner tous les services affichés',
  'Host / Service': 'Hôte et service',
  Tags: 'Marques',
  'No services match current filters.': 'Aucun service ne correspond aux filtres.',
  'Select service {host} / {service}': 'Sélectionner le service {host} / {service}',

  // pages/TacticalOverviewPage.tsx
  'Live Brok Stream': 'Flux en direct',
  Paused: 'En pause',
  Pause: 'Pause',
  Resume: 'Reprendre',
  'Listening for Scheduler events…': 'En attente d’événements du Scheduler…',
  'Filter stream events': 'Filtrer les événements du flux',
  'No matching stream events.': 'Aucun événement correspondant dans le flux.',
  'State Changes': 'Changements d’état',
  Alerts: 'Alertes',
  'Service Check': 'Contrôle service',
  'Host Check': 'Contrôle hôte',
  Perfdata: 'Métriques',
  Alert: 'Alerte',
  'State Change': 'Changement d’état',
  Acknowledgement: 'Acquittement',
  'Daemon Status': 'État du démon',
  'Config Sync': 'Synchro config',
  'Initial Sync': 'Synchro initiale',
  'Tactical Overview': 'Vue d’ensemble',
  'Real-time health, root-cause separation, and business impact across all realms.':
    'Santé en temps réel, causes racines et impact métier de tous les realms.',
  'Loading tactical cluster overview…': 'Chargement de la vue d’ensemble…',
  'Unable to load cluster tactical overview': 'Impossible de charger la vue d’ensemble',
  'Root-Cause Isolation': 'Problèmes racines',
  '{count} impacts suppressed': '{count} impact(s) sans alerte',
  'Cluster Daemons': 'Démons du cluster',
  healthy: 'en bonne santé',
  '{role}: {healthy}/{total} healthy': '{role} : {healthy}/{total} en bonne santé',
  '{role}: view topology': '{role} : voir la topologie',
  'Active Root Problems': 'Problèmes racines en cours',
  'Active root problems view': 'Affichage des problèmes racines en cours',
  'By symptom': 'Par symptôme',
  'By BI': 'Par impact métier',
  'Open triage view →': 'Voir tous les problèmes →',
  'All systems healthy — zero active root problems.': 'Tout va bien : aucun problème racine.',
  'Effective BI': 'Impact réel',
  Impacts: 'Impacts',
  'Where it is': 'Où ça se passe',
  'Open the explorer →': 'Ouvrir l’explorateur →',
  'One by one →': 'Un par un →',

  // pages/TopologyPage.tsx
  'Config compiler, realm dispatcher, failover & hot reload':
    'Compile la configuration, répartit les realms, gère la bascule et le rechargement à chaud',
  'Check queues, FSM, bp_rule & root-cause/impact engine':
    'Planifie les contrôles, calcule les états, les règles bp_rule, les causes et les impacts',
  'Concurrent active check worker pool': 'Exécute les contrôles actifs en parallèle',
  'Notification & alert dispatch workers': 'Envoie les notifications et les alertes',
  'Brok persistence (SQL storage), SSE hub & HTTP API':
    'Enregistre les données (SQL), diffuse le direct (SSE) et sert l’API HTTP',
  'Passive check & external command ingestion':
    'Reçoit les résultats passifs et les commandes externes',
  'Topology & Impact Graph': 'Topologie et graphe d’impact',
  'Distributed 6-daemon Fushinban cluster health, config hash sync, and interactive causal dependency DAG.':
    'Santé des 6 démons, configuration en service et graphe interactif des dépendances.',
  'Topology views': 'Vues de la topologie',
  '6 Daemons': '6 démons',
  'Impact DAG': 'Graphe d’impact',
  'Loading cluster daemon topology…': 'Chargement de la topologie…',
  'Unable to load cluster topology': 'Impossible de charger la topologie',
  'Config SHA-256:': 'SHA-256 de la configuration :',
  'Daemons:': 'Démons :',
  '{healthy}/{total} healthy': '{healthy}/{total} en bonne santé',
  'Realms:': 'Realms :',
  All: 'Tous',
  'No instances registered': 'Aucune instance',
  'Alerts held back because another scheduler could send them too':
    'Alertes retenues car un autre scheduler pourrait aussi les envoyer',
  'Alerts that may not have been sent, and were not sent again':
    'Alertes peut-être non envoyées, et non renvoyées',
  'The data shown is late: a scheduler or the database does not answer':
    'Les données affichées ont du retard : un scheduler ou la base ne répond pas',
  'Loading causal graph…': 'Chargement du graphe…',
  'Unable to load impact dependency graph': 'Impossible de charger le graphe d’impact',
  'Root Problem / Critical': 'Problème racine ou critique',
  'Impact / Unreachable': 'Impact ou injoignable',
  'Parent Edge / Warning': 'Lien de parenté ou avertissement',
  'BP Rule Edge': 'Lien de règle métier',
  'Service Dependency': 'Dépendance de service',
  '{count} daemon(s) out of sync with Arbiter config hash':
    '{count} démon(s) désynchronisé(s) avec l’empreinte de l’Arbiter',
  'Config hash mismatch: daemon has {actual}, cluster expects {expected}':
    'Écart de configuration : le démon a {actual}, le cluster attend {expected}',
  'Consecutive Arbiter resync backoff retries while satellite requests config':
    'Tentatives consécutives de resynchronisation de l’Arbiter pendant que le satellite demande sa configuration',
  'sync retry ×{count}': 'essai sync ×{count}',
  'Check execution p95: {p1m} (1m) · {p5m} (5m)':
    'Exécution des contrôles p95 : {p1m} (1 min) · {p5m} (5 min)',
  'exec p95 {value}': 'exéc p95 {value}',
  'Check execution timeouts over the last 1 minute':
    'Délais dépassés lors de l’exécution des contrôles sur la dernière minute',
  'timeouts (1m): {count}': 'timeouts (1 min) : {count}',
  'Scheduling lag p95: {p1m} (1m) · {p5m} (5m)':
    'Latence d’ordonnancement p95 : {p1m} (1 min) · {p5m} (5 min)',
  'lag p95 {value}': 'latence p95 {value}',
  'Queued active checks past their scheduled execution time':
    'Contrôles actifs en file ayant dépassé leur heure d’exécution prévue',
  'overdue: {count}': 'en retard : {count}',
  'Worker slots': 'Emplacements workers',
  'External plugin slots in use (excludes pure-Go built-in checks)':
    'Emplacements de plugins externes utilisés (hors contrôles intégrés Go)',
  'Worker slot utilization for {name}': 'Utilisation des emplacements workers pour {name}',
  'Last config push error:': 'Dernière erreur de diffusion de configuration :',
  'Resync config to {name}': 'Resynchroniser la configuration vers {name}',
  'Resyncing…': 'Resynchronisation…',
  'Resync Config': 'Resynchroniser',
  'Arbiter unavailable (503): {detail}': 'Arbiter indisponible (503) : {detail}',
  'Satellite push failed (502): {detail}': 'Échec de diffusion au satellite (502) : {detail}',
  'Daemon not found: {detail}': 'Démon introuvable : {detail}',
  'Resync failed: {detail}': 'Échec de resynchronisation : {detail}',
  'Targeted daemon resync failed.': 'Échec de la resynchronisation ciblée du démon.',
  'Resynced {daemon} ({hash}): {detail}': '{daemon} resynchronisé ({hash}) : {detail}',
  'Resynced {daemon}: {detail}': '{daemon} resynchronisé : {detail}',
  'Resynced {daemon} to config {hash}.': '{daemon} resynchronisé sur la configuration {hash}.',
  'Resynced {daemon}.': '{daemon} resynchronisé.',
  'Simulate Alerts': 'Simuler les alertes',
  Healthy: 'En bonne santé',

  // pages/UsersPage.tsx
  'Full cluster control, Arbiter hot reload, discovery scans & Users & RBAC management':
    'Tous les droits : rechargement de l’Arbiter, analyses de découverte, utilisateurs et droits',
  'Force checks, acknowledgements, downtimes, comments & passive results':
    'Contrôles forcés, acquittements, maintenances, commentaires et résultats passifs',
  'Read-only visibility across tactical overview, topology, history, config & Livestatus':
    'Lecture seule : vue d’ensemble, topologie, historique, configuration et Livestatus',
  'Failed to create user': 'Impossible de créer l’utilisateur',
  'Failed to update user': 'Impossible de modifier l’utilisateur',
  'Failed to delete user': 'Impossible de supprimer l’utilisateur',
  'Role-based access control and operator account management.': 'Comptes et droits par rôle.',
  'Administrator Access Required': 'Réservé aux administrateurs',
  'You are signed in as {name} with the {role} role. Managing accounts, role assignments, and password resets is restricted to {admin} users.':
    'Vous êtes connecté avec le compte {name}, de rôle {role}. Seul le rôle {admin} gère les comptes, les rôles et les mots de passe.',
  'Manage cluster accounts, role-based access levels, and operator credentials.':
    'Gérez les comptes, leurs rôles et leurs mots de passe.',
  'Loading users…': 'Chargement des utilisateurs…',
  'Unable to load cluster users': 'Impossible de charger les utilisateurs',

  // pages/WeatherPage.tsx
  'By Realm (Multi-Site)': 'Par realm (multi-sites)',
  Storm: 'Orage',
  Overcast: 'Couvert',
  'Partly Cloudy': 'Éclaircies',
  Pending: 'En attente',
  'At-a-glance health weather across realms, host groups, service groups, and business impact tiers.':
    'La santé d’un coup d’œil, par realm, groupe d’hôtes, groupe de services ou impact métier.',
  'Group weather tiles by': 'Regrouper la météo par',
  'Loading service weather…': 'Chargement de la météo des services…',
  'No monitored objects found for this grouping.': 'Aucun objet supervisé pour ce regroupement.',
  Health: 'Santé',
  'Root Causes': 'Causes racines',
  'Handled ({count})': 'Traités ({count})',

  // pages/discoveryMachine.ts
  'Enter at least one target IP, hostname, or CIDR block.':
    'Indiquez au moins une IP, un nom d’hôte ou un bloc CIDR.',
  'Target path must end with .cfg (e.g. discovery-scan.cfg).':
    'Le chemin doit finir par .cfg (par exemple discovery-scan.cfg).',
  'Validation failed; generated configuration was not applied.':
    'Validation refusée : la configuration générée n’a pas été appliquée.',
  'Applied {path}{details}':
    '{path} appliqué{details}',

  // utils/actionLinks.ts
  'Action URL': 'Lien d’action',

  // utils/bulkActions.ts
  'Request failed': 'Échec de la requête',
  '{action}: {count} {objectLabel} updated.': '{action} : {count} {objectLabel} mis à jour.',
  '{action}: {succeeded} succeeded, {failed} failed{sample}':
    '{action} : {succeeded} réussi(s), {failed} en échec{sample}',

  // utils/chartGeometry.ts
  '{days}d {hours}h': '{days}j {hours}h',

  // utils/commandBuilder.ts
  'End time must be after start time.': 'La fin doit être après le début.',
  'Duration must be a positive number of hours.': 'La durée doit être un nombre d’heures positif.',
  'Expiration time must be in the future.': 'L’expiration doit être dans le futur.',
  'Host name is required.': 'Le nom de l’hôte est obligatoire.',
  'Invalid command timestamp.': 'Date de commande incorrecte.',

  // utils/dateFormat.ts
  'Strict ISO (UTC)': 'ISO strict (UTC)',

  // utils/discoveryParsers.ts
  'Invalid port value: "{port}"': 'Port incorrect : « {port} »',
  'Port out of range (1-65535): {port}': 'Port hors limites (1 à 65535) : {port}',
  'Invalid JSON: {error}': 'JSON incorrect : {error}',
  'Invalid JSON payload.': 'JSON incorrect.',
  'Provide a non-empty JSON array of assets.': 'Fournissez un tableau JSON non vide.',
  'Invalid inventory assets JSON.': 'Inventaire JSON incorrect.',

  // utils/listSort.ts
  'highest business impact first': 'impact métier le plus fort d’abord',
  'worst state first': 'pire état d’abord',
  'A to Z': 'de A à Z',

  // utils/numberFormat.ts
  '1 host': '1 hôte',
  '{count} hosts': '{count} hôtes',
  '1 service': '1 service',
  '{count} services': '{count} services',
  '1 problem': '1 problème',
  '{count} problems': '{count} problèmes',
  '1 to handle': '1 à traiter',
  '{count} to handle': '{count} à traiter',
  '1 impact': '1 impact',
  '{count} impacts': '{count} impacts',
  'No problems match the current graph filters.':
    'Aucun problème ne correspond aux filtres actuels du graphe.',
  'No nodes match the current graph filters.':
    'Aucun nœud ne correspond aux filtres actuels du graphe.',
  'Reset graph filters': 'Réinitialiser les filtres du graphe',
  'TV Playlist requires at least two accessible dashboards matching the playlist parameter.':
    'La playlist TV nécessite au moins deux tableaux de bord accessibles correspondant au paramètre.',

  // utils/relativeTime.ts
  'just now': 'à l’instant',
  '{duration} ago': 'il y a {duration}',
  'in {duration}': 'dans {duration}',
  'for {duration}': 'depuis {duration}',

  // Cycle 4 Track A+B: FilterCombobox, ObjectListPage, BP Logic Tree & Downtimes Timeline
  'Clear {label}': 'Effacer {label}',
  'No matches': 'Aucune correspondance',
  'CSV export failed': 'Échec de l’export CSV',
  'Only problem objects can be acknowledged.':
    'Seuls les objets en problème peuvent être acquittés.',
  'Row density': 'Densité des lignes',
  Compact: 'Compact',
  Comfortable: 'Confortable',
  'Exporting…': 'Export…',
  'Quick filters': 'Filtres rapides',
  'j/k navigate · Space select · Enter inspect · a ack · d downtime · r recheck':
    'j/k naviguer · Espace sélectionner · Entrée inspecter · a acquitter · d maintenance · r revérifier',
  'j/k navigate · Enter inspect': 'j/k naviguer · Entrée inspecter',
  'Force check {name}': 'Forcer la vérification de {name}',
  'Force check': 'Forcer la vérification',
  'Acknowledge {name}': 'Acquitter {name}',
  'Schedule downtime for {name}': 'Planifier une maintenance pour {name}',
  'Schedule downtime': 'Planifier une maintenance',
  Unmatched: 'Non trouvé',
  'Simulate state for {target}': 'Simuler l’état de {target}',
  'Click to cycle What-If state (LIVE → CRITICAL → WARNING → OK)':
    'Cliquer pour changer l’état simulé (LIVE → CRITICAL → WARNING → OK)',
  Simulated: 'Simulé',
  'Visual Logic Tree & What-If Simulator': 'Arbre logique visuel et simulateur d’incidents',
  'Reset simulation': 'Réinitialiser la simulation',
  'Click any leaf override toggle to test failover quorum locally (LIVE → CRITICAL → WARNING → OK).':
    'Cliquez sur un nœud feuille pour simuler une panne localement (LIVE → CRITICAL → WARNING → OK).',
  'Unable to render visual tree for this expression.':
    'Impossible d’afficher l’arbre visuel pour cette expression.',
  'Insert host / service ref': 'Insérer un hôte / service',
  'Search host or service to insert': 'Rechercher un hôte ou service à insérer',
  'Search host or service to insert…': 'Rechercher un hôte ou service à insérer…',
  'Edit / Simulate': 'Éditer / Simuler',
  'Service description is required.': 'La description du service est obligatoire.',
  'Select the target host or service and submit directly to the monitoring engine.':
    'Sélectionnez l’hôte ou le service cible et envoyez directement au moteur de supervision.',
  'Target type': 'Type de cible',
  'Target host': 'Hôte cible',
  'Select or enter host name…': 'Sélectionner ou saisir un hôte…',
  'Target service': 'Service cible',
  'Select or enter service description…': 'Sélectionner ou saisir un service…',
  'Maintenance Timeline': 'Frise des maintenances',
  Active: 'Actif',
  Scheduled: 'Planifié',
  Ended: 'Terminé',
  Cancelled: 'Annulé',
  'Timeline window': 'Fenêtre de la frise',
  'Maintenance timeline ({window})': 'Frise des maintenances ({window})',
  Now: 'Maintenant',
  'No maintenance windows overlap this {window} timeline.':
    'Aucune fenêtre de maintenance sur cette plage de {window}.',
  'Bulk cancel downtime': 'Annulation groupée des maintenances',
  'downtime(s)': 'maintenance(s)',
  'Bulk delete comment': 'Suppression groupée des commentaires',
  'comment(s)': 'commentaire(s)',
  'Bulk remove acknowledgement': 'Retrait groupé des acquittements',
  'acknowledgement(s)': 'acquittement(s)',
  'Add Comment': 'Ajouter un commentaire',
  'Downtime status filter': 'Filtrer les maintenances par statut',
  'Bulk downtime actions': 'Actions groupées sur les maintenances',
  '{count} downtime(s) selected': '{count} maintenance(s) sélectionnée(s)',
  'Bulk Cancel': 'Annuler la sélection',
  'Select all cancellable downtimes': 'Sélectionner toutes les maintenances annulables',
  'Select downtime for {target}': 'Sélectionner la maintenance de {target}',
  'Bulk comment actions': 'Actions groupées sur les commentaires',
  '{count} comment(s) selected': '{count} commentaire(s) sélectionné(s)',
  'Bulk Remove': 'Retirer la sélection',
  'Select all visible comments': 'Sélectionner tous les commentaires affichés',
  'Select comment on {target}': 'Sélectionner le commentaire sur {target}',
  'Bulk acknowledgement actions': 'Actions groupées sur les acquittements',
  '{count} acknowledgement(s) selected': '{count} acquittement(s) sélectionné(s)',
  'Select all visible acknowledgements': 'Sélectionner tous les acquittements affichés',
  'Select acknowledgement for {target}': 'Sélectionner l’acquittement de {target}',
  'Expires in {duration}': 'Expire dans {duration}',
  Expired: 'Expiré',
  'Downtime scheduled successfully.': 'Maintenance planifiée avec succès.',
  'Comment added successfully.': 'Commentaire ajouté avec succès.',

  // Cycle 4 Layer 2 fixes: cancellable CSV export, timeline overflow & bulk confirmation
  'Cancel export': 'Annuler l’export',
  'CSV export cancelled.': 'Export CSV annulé.',
  'Show {count} more overlapping': 'Afficher {count} chevauchement(s) de plus',
  'Show fewer lanes': 'Afficher moins de pistes',
  'Confirm Bulk Cancel Downtimes': 'Confirmer l’annulation groupée des maintenances',
  'Confirm Bulk Remove Comments': 'Confirmer la suppression groupée des commentaires',
  'Confirm Bulk Remove Acknowledgements': 'Confirmer le retrait groupé des acquittements',
  'Cancel {count} selected downtime(s)? Active maintenance windows will stop suppressing alerts immediately.':
    'Annuler {count} maintenance(s) sélectionnée(s) ? Les fenêtres actives cesseront immédiatement de masquer les alertes.',
  'Permanently delete {count} selected comment(s)? This action cannot be undone.':
    'Supprimer définitivement {count} commentaire(s) sélectionné(s) ? Cette action est irréversible.',
  'Remove {count} selected acknowledgement(s)? Notifications may resume for unrecovered problems.':
    'Retirer {count} acquittement(s) sélectionné(s) ? Les notifications pourront reprendre pour les problèmes non résolus.',
  'Removing…': 'Retrait…',
  'Cancel {count} downtime(s)': 'Annuler {count} maintenance(s)',
  'Remove {count} comment(s)': 'Supprimer {count} commentaire(s)',
  'Remove {count} acknowledgement(s)': 'Retirer {count} acquittement(s)',

  // Cycle 4 Track C+D: History Forensics, Service Weather, LQL Workbench, Packs, Discovery, Operations, Users RBAC
  // pages/HistoryPage.tsx
  'History time range': 'Plage temporelle de l’historique',
  'Filter history by state': 'Filtrer l’historique par état',
  'Filter history by state type': 'Filtrer l’historique par type d’état',
  'Filter audit log by actor': 'Filtrer le journal d’audit par acteur',
  'Actor…': 'Acteur…',
  'Filter audit log by action': 'Filtrer le journal d’audit par action',
  'Action…': 'Action…',
  'Clear state filter': 'Effacer le filtre d’état',
  'Clear state type filter': 'Effacer le filtre de type d’état',
  'Clear actor filter': 'Effacer le filtre d’acteur',
  'Clear action filter': 'Effacer le filtre d’action',
  'Attempt {attempt}': 'Tentative {attempt}',
  Delivered: 'Livrée',
  Failed: 'Échec',
  Command: 'Commande',

  // pages/WeatherPage.tsx & utils/weatherView.ts
  'BI 5 — Critical': 'BI 5 — Critique',
  'BI 4 — High': 'BI 4 — Élevé',
  'BI 3 — Medium': 'BI 3 — Moyen',
  'BI 2 — Low': 'BI 2 — Faible',
  'BI 1 — Minimal': 'BI 1 — Minimal',
  'BI 0 — None': 'BI 0 — Aucun',
  'BI {tier}': 'BI {tier}',
  'Root causes': 'Causes racines',
  'Health %': 'Santé %',
  'Filter weather tiles by condition': 'Filtrer les tuiles météo par état',
  'Filter weather tiles': 'Filtrer les tuiles météo',
  'Filter by name…': 'Filtrer par nom…',
  'Sort weather tiles': 'Trier les tuiles météo',
  'Weather tile density': 'Densité des tuiles météo',
  'No weather tiles match the active filters.': 'Aucune tuile météo ne correspond aux filtres actifs.',

  // pages/LivestatusPage.tsx
  'LQL Schema Assist': 'Aide au schéma LQL',
  'Query History ({count})': 'Historique ({count})',
  'Tables:': 'Tables :',
  'Columns (click to append):': 'Colonnes (cliquer pour ajouter) :',
  'Snippets (Filter / Stats):': 'Extraits (Filter / Stats) :',
  'Recent LQL Queries': 'Requêtes LQL récentes',
  'Clear history': 'Effacer l’historique',
  'No recent queries yet. Run a query to record it here.':
    'Aucune requête récente. Exécutez une requête pour l’enregistrer ici.',
  '{count} rows · {ms}ms': '{count} lignes · {ms} ms',
  'Press Ctrl+Enter to execute': 'Appuyez sur Ctrl+Entrée pour exécuter',
  'Export JSON': 'Exporter en JSON',
  'Filter query results': 'Filtrer les résultats de la requête',
  'Filter returned rows…': 'Filtrer les lignes retournées…',
  'Showing {shown} of {total} rows': '{shown} sur {total} lignes affichées',

  // pages/PacksPage.tsx
  'Unable to load installed pack file for diff':
    'Impossible de charger le fichier du pack installé pour le diff',
  'Open in Config Editor': 'Ouvrir dans l’éditeur de configuration',
  'Go to Discovery': 'Aller à la découverte',
  'Filter packs by install status': 'Filtrer les packs par statut d’installation',
  'All categories': 'Toutes catégories',
  '{count} command': '{count} commande',
  '{count} commands': '{count} commandes',
  '{count} template': '{count} modèle',
  '{count} templates': '{count} modèles',
  '{count} discovery rule': '{count} règle de découverte',
  '{count} discovery rules': '{count} règles de découverte',
  '{count} trigger': '{count} déclencheur',
  '{count} triggers': '{count} déclencheurs',
  '{count} object': '{count} objet',
  '{count} objects': '{count} objets',
  'Reinstall Monitoring Pack': 'Réinstaller le pack de supervision',
  'Reinstalling will overwrite the installed pack file with the built-in pack definition and trigger an Arbiter hot reload.':
    'La réinstallation écrasera le fichier du pack installé par sa définition intégrée et déclenchera un rechargement à chaud de l’Arbiter.',
  'Comparing installed file against pack definition…':
    'Comparaison du fichier installé avec la définition du pack…',
  'Diff against currently installed file': 'Différences par rapport au fichier actuellement installé',
  'Target file does not currently exist; will be created':
    'Le fichier cible n’existe pas encore ; il sera créé',
  'No line changes detected — installed file already matches this pack.':
    'Aucune différence détectée — le fichier installé correspond déjà à ce pack.',
  'Confirm Reinstall': 'Confirmer la réinstallation',

  // pages/DiscoveryPage.tsx & components/discovery/*
  Web: 'Web',
  'Linux / Infra': 'Linux / Infra',
  Databases: 'Bases de données',
  'Discovery workflow sections': 'Sections de découverte',
  'Network Scan': 'Analyse réseau',
  'Scheduled Sources': 'Sources planifiées',
  'Host Analyzer': 'Analyseur d’hôte',
  'Rules & JSON Import': 'Règles et import JSON',
  'TCP port profile presets': 'Profils de ports TCP',
  'Port profiles:': 'Profils de ports :',
  'Select all discovered hosts': 'Sélectionner tous les hôtes découverts',
  'Include host {name} in generated config': 'Inclure l’hôte {name} dans la configuration générée',
  '{selected} / {total} selected': '{selected} / {total} sélectionné(s)',
  'Unable to load existing config file for diff':
    'Impossible de charger le fichier de configuration existant pour le diff',
  'Discovery scan {id} ({targets})': 'Analyse de découverte {id} ({targets})',
  'Filtered to {selected} of {total} hosts': 'Filtré sur {selected} sur {total} hôtes',
  'Hide Diff': 'Masquer le diff',
  'Staging…': 'Préparation…',
  'Stage to Change Draft': 'Préparer en brouillon',
  'Staged change draft': 'Brouillon préparé',
  'Comparing against existing {path}…': 'Comparaison avec le fichier existant {path}…',
  'Diff against existing file {path}': 'Différences par rapport au fichier existant {path}',
  'New file preview ({path} does not exist yet)':
    'Aperçu du nouveau fichier ({path} n’existe pas encore)',
  Enabled: 'Activé',
  Disabled: 'Désactivé',

  // components/operations/*
  'Output Dictionary': 'Dictionnaire de sorties',
  'Storage Row Distribution': 'Répartition des lignes en base',
  '{total} total rows': '{total} lignes au total',
  'Proportional row distribution across telemetry tables':
    'Répartition proportionnelle des lignes entre les tables de télémétrie',
  'Confirm Rollup & Prune': 'Confirmer la consolidation et la purge',
  'This will downsample pending raw perfdata into hourly rollups and permanently delete expired rows older than the TTLs below.':
    'Cette opération consolidera les métriques brutes en agrégats horaires et supprimera définitivement les lignes expirées au-delà des durées ci-dessous.',
  'One or more TTL overrides are shorter than the server default and will delete additional historical rows immediately.':
    'Une ou plusieurs durées personnalisées sont plus courtes que la valeur par défaut du serveur et supprimeront immédiatement davantage d’historique.',
  '{days}d': '{days} j',
  Override: 'Personnalisé',
  'Command Catalog': 'Catalogue des commandes',
  'Search external commands': 'Rechercher des commandes externes',
  'Search Nagios/Shinken command syntax…': 'Rechercher la syntaxe d’une commande Nagios/Shinken…',
  'No external commands match your search.': 'Aucune commande externe ne correspond à votre recherche.',
  'Click to load into command editor': 'Cliquer pour charger dans l’éditeur de commande',
  'Force an immediate active check on a host': 'Forcer un contrôle actif immédiat sur un hôte',
  'Force an immediate active check on a service': 'Forcer un contrôle actif immédiat sur un service',
  'Acknowledge a host problem and silence repeat alerts':
    'Acquitter un problème d’hôte et suspendre les alertes répétées',
  'Acknowledge a service problem and silence repeat alerts':
    'Acquitter un problème de service et suspendre les alertes répétées',
  'Clear an active acknowledgement on a host': 'Retirer un acquittement actif sur un hôte',
  'Clear an active acknowledgement on a service': 'Retirer un acquittement actif sur un service',
  'Attach an operator comment to a host': 'Ajouter un commentaire opérateur à un hôte',
  'Attach an operator comment to a service': 'Ajouter un commentaire opérateur à un service',
  'Schedule a maintenance window for a host': 'Planifier une fenêtre de maintenance pour un hôte',
  'Schedule a maintenance window for a service': 'Planifier une fenêtre de maintenance pour un service',
  'Silence alert deliveries for a contact during a window':
    'Suspendre l’envoi d’alertes à un contact pendant une période',
  'Submit a passive check result for a host': 'Soumettre un résultat de contrôle passif pour un hôte',
  'Submit a passive check result for a service':
    'Soumettre un résultat de contrôle passif pour un service',
  'Disable notifications for a host': 'Désactiver les notifications pour un hôte',
  'Re-enable notifications for a host': 'Réactiver les notifications pour un hôte',
  'Disable notifications for a service': 'Désactiver les notifications pour un service',
  'Re-enable notifications for a service': 'Réactiver les notifications pour un service',
  'Send a one-off custom notification for a host':
    'Envoyer une notification ponctuelle personnalisée pour un hôte',
  'Send a one-off custom notification for a service':
    'Envoyer une notification ponctuelle personnalisée pour un service',
  'No active contact downtimes right now.': 'Aucune absence de contact active en ce moment.',

  // pages/UsersPage.tsx, components/users/* & utils/userScopeSummary.ts
  'Filter users by role': 'Filtrer les utilisateurs par rôle',
  'Search users': 'Rechercher des utilisateurs',
  'Filter by username, name, or contact…': 'Filtrer par identifiant, nom ou contact…',
  'Showing {shown} of {total} users': '{shown} sur {total} utilisateurs affichés',
  'No users match the active filters.': 'Aucun utilisateur ne correspond aux filtres actifs.',
  'Config Editing': 'Édition config',
  'Full (Admin)': 'Complet (Admin)',
  'Config Editor': 'Éditeur config',
  'Contact "{name}" is not listed in compiled config contacts. Verify spelling before saving.':
    'Le contact « {name} » ne figure pas dans les contacts compilés. Vérifiez l’orthographe avant d’enregistrer.',
  'Effective Scope': 'Périmètre effectif',
  'Unrestricted administrator access (contact scope "{contact}" does not restrict admin actions).':
    'Accès administrateur complet (le contact « {contact} » ne restreint pas les actions administrateur).',
  'Unrestricted administrator access across all hosts, services, users, and cluster settings.':
    'Accès administrateur complet sur tous les hôtes, services, utilisateurs et réglages du cluster.',
  'Full configuration editing, hot reload, packs, discovery, and retention control.':
    'Édition complète de la configuration, rechargement à chaud, packs, découverte et rétention.',
  'Admins already have full configuration editing access.':
    'Les administrateurs disposent déjà de l’accès complet à l’édition de la configuration.',
  'Operator commands (recheck, ack, downtime, comments) scoped to hosts/services assigned to contact "{contact}".':
    'Commandes opérateur (recontrôle, acquittement, maintenance, commentaires) limitées aux hôtes/services du contact « {contact} ».',
  'Operator commands (recheck, ack, downtime, comments) across all monitored hosts and services.':
    'Commandes opérateur (recontrôle, acquittement, maintenance, commentaires) sur tous les hôtes et services supervisés.',
  'Delegated config editing enabled for host/service files within contact "{contact}" scope.':
    'Édition déléguée de la configuration activée pour les fichiers hôtes/services du contact « {contact} ».',
  'Read-only configuration visibility (no .cfg editing rights).':
    'Consultation de la configuration en lecture seule (aucun droit d’édition .cfg).',
  'Assign a contact scope first to enable delegated config editing.':
    'Attribuez d’abord un périmètre de contact pour activer l’édition déléguée de la configuration.',
  'Read-only monitoring visibility scoped to hosts/services assigned to contact "{contact}".':
    'Consultation de la supervision en lecture seule, limitée aux hôtes/services du contact « {contact} ».',
  'Read-only monitoring visibility across all hosts, services, topology, and history.':
    'Consultation en lecture seule de tous les hôtes, services, de la topologie et de l’historique.',
  'No operational commands and no configuration editing rights.':
    'Aucune commande opérationnelle ni droit d’édition de la configuration.',

  // Cycle 4 Layer 3 polish (retention policy loading & audit page filter clarity)
  'Loading policy…': 'Chargement de la politique…',
  'Filters current page only': 'Filtre la page actuelle uniquement',
  'Page {page} · {shown} of {total} rows': 'Page {page} · {shown} sur {total} lignes',
  'No matching entries on this page.': 'Aucune entrée correspondante sur cette page.',

  // Cycle 5 Track B: Inventory facets, universal bulk commands & streaming CSV export
  'Filter services by hostgroup': 'Filtrer les services par groupe d’hôtes',
  'Checks Off': 'Contrôles désactivés',
  'Alerts Off': 'Alertes désactivées',
  'State type': 'Type d’état',
  '1 filter active': '1 filtre actif',
  '{count} filters active': '{count} filtres actifs',
  'Reset filters': 'Réinitialiser les filtres',
  'Exported {count} {objectLabel} to CSV.': '{count} {objectLabel} exporté(s) en CSV.',
  'Export capped at 50,000 rows — narrow your filters to export the rest.':
    'Export plafonné à 50 000 lignes — affinez vos filtres pour exporter le reste.',
  'Disable Alerts': 'Désactiver alertes',
  'Enable Alerts': 'Activer alertes',
  'Disable Checks': 'Désactiver contrôles',
  'Enable Checks': 'Activer contrôles',
  'Bulk disable alerts': 'Désactivation groupée des alertes',
  'Bulk enable alerts': 'Activation groupée des alertes',
  'Bulk disable checks': 'Désactivation groupée des contrôles',
  'Bulk enable checks': 'Activation groupée des contrôles',
  'Bulk command failed': 'Échec de la commande groupée',
  '{action}: {succeeded} succeeded, {denied} denied{sample}':
    '{action} : {succeeded} réussi(s), {denied} refusé(s){sample}',
  '{action}: {succeeded} succeeded, {failed} failed, {denied} denied{sample}':
    '{action} : {succeeded} réussi(s), {failed} en échec, {denied} refusé(s){sample}',
  'Confirm Bulk Disable Alerts': 'Confirmer la désactivation groupée des alertes',
  'Confirm Bulk Disable Checks': 'Confirmer la désactivation groupée des contrôles',
  'Disable notifications on {count} selected {objectLabel}? Alerts will stay suppressed until re-enabled.':
    'Désactiver les notifications sur {count} {objectLabel} sélectionné(s) ? Les alertes resteront suspendues jusqu’à réactivation.',
  'Disable active checks on {count} selected {objectLabel}? Active monitoring checks will pause until re-enabled.':
    'Désactiver les contrôles actifs sur {count} {objectLabel} sélectionné(s) ? La supervision active sera mise en pause jusqu’à réactivation.',
  'Disable alerts on {count}': 'Désactiver les alertes ({count})',
  'Disable checks on {count}': 'Désactiver les contrôles ({count})',

  // Cycle 6 Track A: Group/propagating downtimes & recurring maintenance schedules
  'Recurring Schedules': 'Maintenances récurrentes',
  'Recurring Maintenance Schedules': 'Planifications de maintenance récurrentes',
  '{enabled}/{total} enabled': '{enabled}/{total} activée(s)',
  'Search recurring schedules': 'Rechercher des maintenances récurrentes',
  'Filter by name, target, comment…': 'Filtrer par nom, cible, commentaire…',
  'Enabled only': 'Activées seulement',
  'New Recurring Schedule': 'Nouvelle maintenance récurrente',
  'Edit Recurring Schedule': 'Modifier la maintenance récurrente',
  'Loading recurring schedules…': 'Chargement des maintenances récurrentes…',
  'Unable to load recurring schedules': 'Impossible de charger les maintenances récurrentes',
  'No recurring maintenance schedules configured yet.':
    'Aucune maintenance récurrente configurée pour le moment.',
  'No recurring schedules match the current filter.':
    'Aucune maintenance récurrente ne correspond au filtre actuel.',
  Schedule: 'Planification',
  'Next Occurrence': 'Prochaine occurrence',
  '+services': '+services',
  Fixed: 'Fixe',
  Flexible: 'Flexible',
  'Schedule Name': 'Nom de la planification',
  'e.g. Weekly DB Patching': 'ex. Patching hebdomadaire BDD',
  'Materializes concrete maintenance windows automatically ahead of each occurrence.':
    'Matérialise automatiquement des fenêtres de maintenance concrètes avant chaque occurrence.',
  Cadence: 'Cadence',
  Daily: 'Quotidienne',
  Weekly: 'Hebdomadaire',
  Monthly: 'Mensuelle',
  Weekdays: 'Jours de la semaine',
  Sunday: 'Dimanche',
  Monday: 'Lundi',
  Tuesday: 'Mardi',
  Wednesday: 'Mercredi',
  Thursday: 'Jeudi',
  Friday: 'Vendredi',
  Saturday: 'Samedi',
  'Day of month (1–31)': 'Jour du mois (1–31)',
  'Shorter months run on their last calendar day.':
    'Les mois plus courts s’exécutent leur dernier jour.',
  'Start Time (HH:MM)': 'Heure de début (HH:MM)',
  'IANA Timezone': 'Fuseau horaire IANA',
  'Schedule duration': 'Durée de la planification',
  'Custom duration in minutes': 'Durée personnalisée en minutes',
  minutes: 'minutes',
  'Window Mode': 'Mode de fenêtre',
  'Next 5 Occurrences': '5 prochaines occurrences',
  'Computing upcoming windows…': 'Calcul des prochaines fenêtres…',
  'No upcoming occurrences.': 'Aucune occurrence à venir.',
  'Unable to preview upcoming occurrences': 'Impossible de prévisualiser les prochaines occurrences',
  'Create Schedule': 'Créer la planification',
  'Failed to save recurring schedule': 'Impossible d’enregistrer la maintenance récurrente',
  'Failed to update recurring schedule': 'Impossible de mettre à jour la maintenance récurrente',
  'Failed to delete recurring schedule': 'Impossible de supprimer la maintenance récurrente',
  'Created recurring schedule "{name}".': 'Maintenance récurrente « {name} » créée.',
  'Updated recurring schedule "{name}".': 'Maintenance récurrente « {name} » mise à jour.',
  'Paused recurring schedule "{name}".': 'Maintenance récurrente « {name} » mise en pause.',
  'Resumed recurring schedule "{name}".': 'Maintenance récurrente « {name} » reprise.',
  'Deleted recurring schedule "{name}".': 'Maintenance récurrente « {name} » supprimée.',
  'Confirm Delete Recurring Schedule': 'Confirmer la suppression de la maintenance récurrente',
  'Delete recurring schedule "{name}"? Scheduled future maintenance windows from this schedule will be cancelled and no new windows will be materialized.':
    'Supprimer la maintenance récurrente « {name} » ? Les fenêtres de maintenance à venir issues de cette planification seront annulées et aucune nouvelle fenêtre ne sera matérialisée.',
  'Delete Schedule': 'Supprimer la planification',
  'Select a host, service, group, or realm and submit directly to the monitoring engine.':
    'Sélectionnez un hôte, un service, un groupe ou un realm et envoyez directement au moteur de supervision.',
  'Select or enter hostgroup…': 'Sélectionner ou saisir un groupe d’hôtes…',
  'Select or enter servicegroup…': 'Sélectionner ou saisir un groupe de services…',
  'Select or enter realm…': 'Sélectionner ou saisir un realm…',
  'Include services on matching hosts': 'Inclure les services des hôtes correspondants',
  'Propagate to child hosts': 'Propager aux hôtes enfants',
  'Hostgroup name is required.': 'Le nom du groupe d’hôtes est obligatoire.',
  'Servicegroup name is required.': 'Le nom du groupe de services est obligatoire.',
  'Realm name is required.': 'Le nom du realm est obligatoire.',
  'Schedule name is required.': 'Le nom de la planification est obligatoire.',
  'Schedule name must not exceed 200 characters.':
    'Le nom de la planification ne doit pas dépasser 200 caractères.',
  'Start time must be in HH:MM format (00:00–23:59).':
    'L’heure de début doit être au format HH:MM (00:00–23:59).',
  'Duration must be between {min} and {max} minutes.':
    'La durée doit être comprise entre {min} et {max} minutes.',
  'A valid IANA timezone (e.g. UTC or Europe/Paris) is required.':
    'Un fuseau horaire IANA valide (ex. UTC ou Europe/Paris) est requis.',
  'Select at least one weekday.': 'Sélectionnez au moins un jour de la semaine.',
  'Day of month must be between 1 and 31.': 'Le jour du mois doit être compris entre 1 et 31.',
  'Daily · {time} {tz} · {duration}': 'Tous les jours · {time} {tz} · {duration}',
  'Weekly · {time} {tz} · {duration}': 'Hebdomadaire · {time} {tz} · {duration}',
  'Every {days} · {time} {tz} · {duration}': 'Chaque {days} · {time} {tz} · {duration}',
  'Monthly day {day} · {time} {tz} · {duration}': 'Mensuel le {day} · {time} {tz} · {duration}',
  'Scheduled {scheduled} downtime(s) for {target}.':
    '{scheduled} maintenance(s) planifiée(s) pour {target}.',
  'Scheduled {scheduled} downtime(s) for {target} ({denied} denied).':
    '{scheduled} maintenance(s) planifiée(s) pour {target} ({denied} refusée(s)).',
  'Scheduled {scheduled} downtime(s) for {target} ({failed} failed).':
    '{scheduled} maintenance(s) planifiée(s) pour {target} ({failed} en échec).',
  'Scheduled {scheduled} downtime(s) for {target} ({failed} failed, {denied} denied).':
    '{scheduled} maintenance(s) planifiée(s) pour {target} ({failed} en échec, {denied} refusée(s)).',

  // Cycle 6B Track 4: Live Check & Plugin Diagnostics Workbench
  'Live Check & Plugin Diagnostics Workbench':
    'Atelier de diagnostic des contrôles et plugins',
  'Inspect effective check commands, macro provenance, and safely run one-shot built-in probes without mutating live state.':
    'Inspectez la commande effective, la provenance des macros et exécutez une sonde intégrée ponctuelle sans modifier l’état en direct.',
  'Check target type': 'Type de cible du contrôle',
  'Check Host': 'Hôte du contrôle',
  'Check Service': 'Service du contrôle',
  'Command Override (optional)': 'Surcharge de commande (optionnel)',
  'Inspecting…': 'Inspection…',
  'Inspect Check': 'Inspecter le contrôle',
  'Check inspection failed': 'Échec de l’inspection du contrôle',
  'Live check test failed': 'Échec du test de contrôle en direct',
  'Effective Command': 'Commande effective',
  'No check command configured': 'Aucune commande de contrôle configurée',
  'Built-in: {plugin}': 'Intégré : {plugin}',
  'Built-in Plugin': 'Plugin intégré',
  'External Plugin': 'Plugin externe',
  'Resolved Command (Redacted)': 'Commande résolue (masquée)',
  'Command Template:': 'Modèle de commande :',
  'Retry Interval': 'Intervalle de réessai',
  'Max Attempts': 'Tentatives max',
  'Poller Tag': 'Étiquette poller',
  'Active Checks': 'Contrôles actifs',
  'Passive Checks': 'Contrôles passifs',
  'Macro Provenance ({count})': 'Provenance des macros ({count})',
  'No macros referenced in this command.': 'Aucune macro référencée dans cette commande.',
  'Macro Token': 'Jeton de macro',
  'Resolved Value': 'Valeur résolue',
  Redacted: 'Masqué',
  'Host Custom Var': 'Variable perso hôte',
  'Service Custom Var': 'Variable perso service',
  'Contact Custom Var': 'Variable perso contact',
  'Macro Modulation': 'Modulation de macro',
  'Command Arg': 'Argument de commande',
  'User Macro': 'Macro utilisateur',
  Global: 'Global',
  'Service Group': 'Groupe de services',
  'Contact Group': 'Groupe de contacts',
  'On-Demand': 'À la demande',
  Unresolved: 'Non résolu',
  'Macro ({source})': 'Macro ({source})',
  'Timeout must be a number between 1 and 15 seconds.':
    'Le délai doit être un nombre compris entre 1 et 15 secondes.',
  'Live One-Shot Built-in Check Tester': 'Testeur ponctuel de contrôle intégré en direct',
  'Execute a non-mutating built-in probe (builtin://check_*) with secret redaction and Nagios perfdata threshold evaluation.':
    'Exécutez une sonde intégrée non mutante (builtin://check_*) avec masquage des secrets et évaluation des seuils perfdata Nagios.',
  'Read-only ({role}): Admin role required to run live check tests. Check inspection and macro provenance remain available above.':
    'Lecture seule ({role}) : le rôle administrateur est requis pour lancer un test de contrôle en direct. L’inspection et la provenance des macros restent disponibles ci-dessus.',
  'Timeout (1–15s)': 'Délai (1–15 s)',
  'Runs a one-shot built-in probe without modifying live state, history, perfdata, or notifications.':
    'Exécute une sonde intégrée ponctuelle sans modifier l’état en direct, l’historique, les perfdata ni les notifications.',
  'Running Probe…': 'Exécution de la sonde…',
  'Run Live Test Check': 'Lancer le test en direct',
  'Target has no check command configured.':
    'Aucune commande de contrôle n’est configurée sur cette cible.',
  'External OS binaries cannot be executed via the web tester. Only built-in builtin://check_* plugins are supported.':
    'Les binaires système externes ne peuvent pas être exécutés depuis le testeur web. Seuls les plugins intégrés builtin://check_* sont pris en charge.',
  'Exit {code}': 'Code {code}',
  'Duration: {value}': 'Durée : {value}',
  'Long Output ({lines} lines)': 'Sortie détaillée ({lines} lignes)',
  'Perfdata & Threshold Evaluation ({count})': 'Perfdata et évaluation des seuils ({count})',
  'No performance data returned by this check.':
    'Aucune donnée de performance retournée par ce contrôle.',
  Metric: 'Métrique',
  Value: 'Valeur',
  Warn: 'Seuil Warn',
  Crit: 'Seuil Crit',
  'Min / Max': 'Min / Max',
  'BP Rule Engine': 'Moteur de règles BP',
  'Evaluated by the Business Process (BP) rule engine rather than a check plugin. Use the BP Rule section on the object detail page to preview evaluation.':
    'Évalué par le moteur de règles métier (BP) plutôt que par un plugin de contrôle. Utilisez la section Règle BP sur la fiche de l’objet pour prévisualiser l’évaluation.',
  'Blocked by Network Guard Policy': 'Bloqué par la politique réseau (netguard)',
  'This target was blocked by the server SSRF network guard policy rather than failing a live probe. To allow private or loopback targets in this tester, configure FUSHINBAN_DISCOVERY_ALLOWED_CIDRS.':
    'Cette cible a été bloquée par la politique réseau SSRF (netguard) du serveur plutôt que par un échec réel de la sonde. Pour autoriser des cibles privées ou loopback dans ce testeur, configurez FUSHINBAN_DISCOVERY_ALLOWED_CIDRS.',

  // Cycle 6B Track 1: Detail Pages Workbench Overhaul
  '{count} state transition(s)': '{count} changement(s) d’état',
  'Filter host services by state': 'Filtrer les services de l’hôte par état',
  'Filter host services': 'Filtrer les services de l’hôte',
  'Filter services by name or output…': 'Filtrer les services par nom ou sortie…',
  'Clear service search': 'Effacer la recherche de service',
  'Recheck {service}': 'Recontrôler {service}',
  'Acknowledge {service}': 'Acquitter {service}',
  'Open in inspector': 'Ouvrir dans l’inspecteur',
  'Open in BP Simulator': 'Ouvrir dans le simulateur métier',
  'Evaluating live logic tree…': 'Évaluation de l’arbre logique en direct…',
  'Unable to load live BP dependencies: {error}':
    'Impossible de charger les dépendances métier en direct : {error}',
  'Unable to copy extended output to clipboard.':
    'Impossible de copier la sortie complète dans le presse-papiers.',
  'Filter output lines': 'Filtrer les lignes de sortie',
  'Filter lines…': 'Filtrer les lignes…',
  'Clear line filter': 'Effacer le filtre de lignes',
  '{matched} / {total} lines': '{matched} / {total} lignes',
  'Toggle line wrapping': 'Basculer le retour à la ligne',
  Wrap: 'Retour à la ligne',
  'No wrap': 'Sans retour',
  'No lines match "{query}".': 'Aucune ligne ne correspond à « {query} ».',
  'Full history': 'Historique complet',
  'Acknowledgement removed.': 'Acquittement retiré.',
  'Failed to remove acknowledgement': 'Échec du retrait de l’acquittement',

  // Cycle 6B Track 2: Incident Collaboration, Postmortem Export & Inspector Upgrade
  'Ack Unhandled': 'Acquitter les non traités',
  'Acknowledged (active flag set on object)': 'Acquitté (indicateur actif sur l’objet)',
  'Acknowledgements, Downtimes & Comments': 'Acquittements, maintenances et commentaires',
  'Active maintenance window in effect': 'Fenêtre de maintenance active en cours',
  'Affected Host Groups': 'Groupes d’hôtes touchés',
  'Affected Hosts': 'Hôtes touchés',
  'Affected Problems': 'Problèmes touchés',
  Assessment: 'Analyse',
  'Back to {target}': 'Retour vers {target}',
  'Blast Radius': 'Rayon d’impact',
  'Business Impact': 'Impact métier',
  'Capture preventive actions and alert tuning in postmortem':
    'Consigner les actions préventives et l’ajustement des alertes dans le postmortem',
  'Check Output': 'Sortie du contrôle',
  Confidence: 'Confiance',
  'Confirm root cause and remediation steps':
    'Confirmer la cause racine et les étapes de remédiation',
  'Copied!': 'Copié !',
  'Copy direct link to this details panel': 'Copier le lien direct vers ce panneau de détails',
  'Copy link': 'Copier le lien',
  'Copy Markdown': 'Copier en Markdown',
  'Copy Markdown, copy plain text, or download a .md postmortem brief':
    'Copier en Markdown, copier en texte brut ou télécharger un postmortem .md',
  'Copy Plain Text': 'Copier en texte brut',
  'Degraded {level}': '{level} dégradés',
  'Dependency Chain': 'Chaîne de dépendances',
  'Diagnostic Findings': 'Éléments de diagnostic',
  'Direct root problem on {object}: {output}': 'Problème racine direct sur {object} : {output}',
  'Download Postmortem (.md)': 'Télécharger le postmortem (.md)',
  'Downloaded!': 'Téléchargé !',
  'Export Brief': 'Exporter la fiche',
  'Export incident brief': 'Exporter la fiche d’incident',
  'Follow-Up Checklist': 'Liste de suivi',
  'Force Recheck': 'Forcer le contrôle',
  'Force Recheck All': 'Tout recontrôler',
  Generated: 'Généré le',
  'Handling Breakdown': 'Répartition du traitement',
  'Health Breakdown': 'Détail de santé',
  High: 'Élevée',
  'Impacted objects': 'Objets impactés',
  'Incident Brief: {target}': 'Fiche d’incident : {target}',
  'Key Metrics': 'Métriques clés',
  Link: 'Lien',
  Low: 'Faible',
  'Max BI': 'BI max',
  Medium: 'Moyenne',
  'No active acknowledgements, downtimes, or comments.':
    'Aucun acquittement, maintenance ou commentaire actif.',
  'No active incident detected (object is currently healthy).':
    'Aucun incident actif détecté (l’objet est actuellement sain).',
  'No active problems in this scope': 'Aucun problème actif dans ce périmètre',
  'No isolated upstream cause found yet; inspect the check output and recent events.':
    'Aucune cause amont isolée pour l’instant ; examinez la sortie du contrôle et les événements récents.',
  'No unhandled problems in this scope': 'Aucun problème non traité dans ce périmètre',
  Notes: 'Notes',
  Origin: 'Origine',
  'Overall Health': 'Santé globale',
  'Probable Root Cause': 'Cause racine probable',
  'Problem since': 'Problème depuis',
  'Quick Snooze All': 'Tout mettre en sourdine',
  'Quick snooze all problems with this symptom':
    'Mettre en sourdine tous les problèmes ayant ce symptôme',
  'Recent State Timeline': 'Chronologie récente des états',
  'Sample Root-Cause Diagnosis': 'Diagnostic de cause racine (échantillon)',
  'Sample Target': 'Cible échantillon',
  'Schedule Group Downtime': 'Planifier une maintenance',
  Scope: 'Périmètre',
  'Scope Incident Brief: {scope}': 'Fiche d’incident du périmètre : {scope}',
  'Shared Output': 'Sortie partagée',
  'Symptom Incident Brief: {symptom}': 'Fiche d’incident du symptôme : {symptom}',
  target: 'cible',
  'Top Affected Hosts & Services': 'Principaux hôtes et services touchés',
  'Top Problems': 'Principaux problèmes',
  'Unable to copy the incident brief.': 'Impossible de copier la fiche d’incident.',
  'Unable to copy the link.': 'Impossible de copier le lien.',
  Unhandled: 'Non traités',
  'Upstream dependency {object} is {state}.': 'La dépendance amont {object} est {state}.',
  'Verify all impacted hosts and services have recovered':
    'Vérifier que tous les hôtes et services impactés sont rétablis',
  'Downtime Active Problems ({count})': 'Maintenance des problèmes actifs ({count})',
  'Group downtime failed': 'Échec de la maintenance de groupe',
  'No objects in this scope': 'Aucun objet dans ce périmètre',
  'object(s)': 'objet(s)',
  'Handled only': 'Pris en charge uniquement',
} as const satisfies Catalog;
