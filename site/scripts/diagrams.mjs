// SPDX-License-Identifier: AGPL-3.0-or-later
// Curated, dark/light-aware inline SVG architecture diagrams for docs/en and docs/fr.
// Uses site CSS variables so every diagram adapts automatically to theme changes with zero dependencies.

import { escapeHtml } from './markdown.mjs';

const COPY = {
  en: {
    architecture: {
      title: 'Fushinban 6-daemon pull/push architecture',
      desc: 'Arbiter reads configuration and dispatches hosts to Schedulers. Pollers and Reactionners pull work from Schedulers; Receiver pushes passive results; Brokers pull events and write to the database while serving the API, Web Console, and Livestatus.',
      caption: 'Six roles share the work: Arbiters dispatch configuration, Schedulers own state and alerting, Pollers and Reactionners pull work, Receivers ingest external events, and Brokers persist to the database.',
      arbiter: 'Arbiter',
      arbiterSub: 'Config & failover',
      scheduler: 'Scheduler',
      schedulerSub: 'State, FSM & alerts',
      poller: 'Poller',
      pollerSub: 'Runs checks',
      reactionner: 'Reactionner',
      reactionnerSub: 'Sends alerts',
      receiver: 'Receiver',
      receiverSub: 'NSCA / traps / pipe',
      broker: 'Broker',
      brokerSub: 'API, UI & Livestatus',
      db: 'Database',
      dbSub: 'PostgreSQL / docstore',
      pushCfg: 'config + realms',
      pullWork: 'pull work / return results',
      pushPassive: 'passive / commands',
      pullBroks: 'pull broks',
      persist: 'persist + query',
    },
    failover: {
      title: 'Arbiter leader election and Scheduler failover flow',
      desc: 'Active Arbiter holds a database lease with a monotonic epoch. After 3 missed heartbeats (3 seconds apart), it fences the failed Scheduler, promotes the spare Scheduler, which restores states from the database while the alert outbox prevents duplicates.',
      caption: 'Monotonic database leases fence split-brain leaders; after 3 missed heartbeats, the spare Scheduler restores states from the database and resumes alerting through the at-most-once outbox.',
      step1: '1. Leader lease',
      step1Sub: 'Arbiter holds DB lease (epoch N)',
      step2: '2. 3 missed heartbeats',
      step2Sub: '3 × 3s → stop old Scheduler',
      step3: '3. Promote spare',
      step3Sub: 'Epoch N+1 fences stale writes',
      step4: '4. Restore & resume',
      step4Sub: 'Load state + outbox deduplication',
      dbBar: 'Database: monotonic (leader_epoch, scheduler_epoch) + alert outbox',
      guarantee: 'Stale writes rejected · Zero duplicate alerts · Unconfirmed alerts flagged',
    },
    'impact-dag': {
      title: 'Root-cause isolation and impact suppression DAG',
      desc: 'When payment-gw-01 fails, downstream hosts and services linked by parents or servicedependency are marked as suppressed impacts and raise no alert. The composite bp_rule business service reflects the outage and escalates effective business impact to 5.',
      caption: 'Declare parents, dependencies, and bp_rule business services: one root problem raises one alert at the highest downstream business impact while downstream symptoms stay quiet.',
      rootBadge: 'ROOT PROBLEM · ALERT SENT',
      rootNode: 'payment-gw-01',
      rootSub: 'Gateway Link · CRITICAL · Effective BI 5',
      parentEdge: 'parents / dependency',
      impactBadge: 'SUPPRESSED IMPACT · NO ALERT',
      imp1: 'checkout-worker-01',
      imp1Sub: 'Settlement Queue · BI 4',
      imp2: 'payment-api-01',
      imp2Sub: 'HTTP Health · BI 4',
      imp3: 'webhook-relay-01',
      imp3Sub: 'Delivery Queue · BI 3',
      bpEdge: 'bp_rule evaluation',
      bpBadge: 'BUSINESS SERVICE',
      bpNode: 'Checkout Revenue Flow',
      bpSub: 'CRITICAL · BI 5 · propagates impact to root cause',
    },
    storage: {
      title: 'PostgreSQL native schema compared with the shared docstore backend',
      desc: 'PostgreSQL stores compact live state tables and daily time-series partitions for concurrent writes up to 250,000 services. MySQL, MariaDB, MongoDB, Oracle, and SQLite use the shared docstore engine with an in-RAM Broker mirror and a single-writer lock for small to medium deployments.',
      caption: 'Both storage engines enforce identical HA leases and at-most-once alerting; PostgreSQL adds daily partitions and concurrent writes for 250k-service clusters.',
      pgTitle: 'PostgreSQL (Recommended for HA & 250k scale)',
      pg1: 'Compact live state tables (HOT updates)',
      pg2: 'Daily perfdata partitions (instant drop)',
      pg3: 'Concurrent multi-Broker writes & rollups',
      docTitle: 'docstore (MySQL, MariaDB, MongoDB, Oracle, SQLite)',
      doc1: 'Unified document engine + shared test suite',
      doc2: 'In-RAM live state mirror per Broker (~1 KB/svc)',
      doc3: 'Serialized single-writer lock (small–medium scale)',
      shared: 'Shared across all 6 databases: atomic leases · alert outbox · AES-256-GCM encryption · fushinban db-copy',
    },
  },
  fr: {
    architecture: {
      title: 'Architecture à 6 démons de Fushinban',
      desc: 'L’Arbiter lit la configuration et répartit les hôtes entre les Schedulers. Les Pollers et Reactionners viennent chercher leur travail auprès des Schedulers ; le Receiver transmet les résultats passifs ; les Brokers récupèrent les événements et les enregistrent en base tout en servant l’API, la Console web et Livestatus.',
      caption: 'Six rôles se partagent le travail : les Arbiters distribuent la configuration, les Schedulers tiennent les états et les alertes, Pollers et Reactionners viennent chercher leur travail, le Receiver reçoit l’externe et les Brokers écrivent en base.',
      arbiter: 'Arbiter',
      arbiterSub: 'Config et bascule',
      scheduler: 'Scheduler',
      schedulerSub: 'États, FSM et alertes',
      poller: 'Poller',
      pollerSub: 'Exécute les contrôles',
      reactionner: 'Reactionner',
      reactionnerSub: 'Envoie les alertes',
      receiver: 'Receiver',
      receiverSub: 'NSCA / traps / tube',
      broker: 'Broker',
      brokerSub: 'API, UI et Livestatus',
      db: 'Base de données',
      dbSub: 'PostgreSQL / docstore',
      pushCfg: 'config + realms',
      pullWork: 'prend le travail / rend les résultats',
      pushPassive: 'passif / commandes',
      pullBroks: 'prend les événements',
      persist: 'stocke + interroge',
    },
    failover: {
      title: 'Élection du chef Arbiter et bascule d’un Scheduler',
      desc: 'L’Arbiter actif détient un bail en base avec un numéro d’époque croissant. Après 3 battements manqués (espacés de 3 secondes), il arrête le Scheduler en panne et promeut la réserve, qui relit les états en base tandis que la boîte d’envoi évite tout doublon d’alerte.',
      caption: 'Les baux croissants en base empêchent le double pilotage ; après 3 battements manqués, la réserve relit les états en base et reprend les alertes sans doublon.',
      step1: '1. Bail de chef',
      step1Sub: 'L’Arbiter tient le bail (époque N)',
      step2: '2. 3 battements perdus',
      step2Sub: '3 × 3 s → arrêt de l’ancien Scheduler',
      step3: '3. Promotion réserve',
      step3Sub: 'Époque N+1 bloque les anciens écrits',
      step4: '4. Reprise des états',
      step4Sub: 'Lecture en base + boîte anti-doublon',
      dbBar: 'Base de données : époques croissantes (leader_epoch, scheduler_epoch) + boîte d’envoi des alertes',
      guarantee: 'Anciennes écritures refusées · Zéro alerte en double · Alertes incertaines signalées',
    },
    'impact-dag': {
      title: 'Isolement de la cause racine et graphe de suppression d’impacts',
      desc: 'Quand payment-gw-01 tombe, les hôtes et services en aval liés par parents ou servicedependency sont marqués comme impacts sans alerte. Le service métier bp_rule reflète la panne et remonte son impact métier à 5 sur la cause racine.',
      caption: 'Déclarez parents, dépendances et règles bp_rule : une cause racine émet une seule alerte au plus haut impact aval, tandis que les symptômes en aval restent silencieux.',
      rootBadge: 'CAUSE RACINE · ALERTE ENVOYÉE',
      rootNode: 'payment-gw-01',
      rootSub: 'Gateway Link · CRITICAL · Impact réel 5',
      parentEdge: 'parents / dépendance',
      impactBadge: 'IMPACT EN AVAL · SANS ALERTE',
      imp1: 'checkout-worker-01',
      imp1Sub: 'Settlement Queue · BI 4',
      imp2: 'payment-api-01',
      imp2Sub: 'HTTP Health · BI 4',
      imp3: 'webhook-relay-01',
      imp3Sub: 'Delivery Queue · BI 3',
      bpEdge: 'évaluation bp_rule',
      bpBadge: 'SERVICE MÉTIER',
      bpNode: 'Checkout Revenue Flow',
      bpSub: 'CRITICAL · BI 5 · propage l’impact à la cause',
    },
    storage: {
      title: 'Schéma natif PostgreSQL comparé au moteur partagé docstore',
      desc: 'PostgreSQL stocke des tables d’état compactes et des partitions journalières de mesures pour des écritures concurrentes jusqu’à 250 000 services. MySQL, MariaDB, MongoDB, Oracle et SQLite utilisent le moteur partagé docstore avec un miroir en RAM par Broker et un verrou d’écrivain unique pour les petites et moyennes installations.',
      caption: 'Les deux moteurs offrent les mêmes baux HA et la même garantie d’alerte unique ; PostgreSQL ajoute partitions journalières et écritures concurrentes pour 250 000 services.',
      pgTitle: 'PostgreSQL (Recommandé pour HA et 250 000 services)',
      pg1: 'Tables d’état compactes (mises à jour HOT)',
      pg2: 'Partitions journalières de mesures (purge directe)',
      pg3: 'Écritures multi-Brokers concurrentes et agrégats',
      docTitle: 'docstore (MySQL, MariaDB, MongoDB, Oracle, SQLite)',
      doc1: 'Moteur documentaire commun et même suite de tests',
      doc2: 'Miroir en RAM des états par Broker (~1 Ko/svc)',
      doc3: 'Verrou d’écrivain unique (petits et moyens parcs)',
      shared: 'Commun aux 6 bases : baux atomiques · boîte anti-doublon · chiffrement AES-256-GCM · fushinban db-copy',
    },
  },
};

function renderArchitecture(c) {
  return `<svg class="diagram-svg" viewBox="0 0 800 330" role="img" aria-labelledby="diag-arch-title diag-arch-desc">
  <title id="diag-arch-title">${escapeHtml(c.title)}</title>
  <desc id="diag-arch-desc">${escapeHtml(c.desc)}</desc>
  <defs>
    <marker id="arr-arch" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
      <path d="M 0 1.5 L 8.5 5 L 0 8.5 z" fill="var(--accent)" />
    </marker>
    <marker id="arr-arch-muted" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
      <path d="M 0 1.5 L 8.5 5 L 0 8.5 z" fill="var(--ink-3)" />
    </marker>
  </defs>
  <rect x="8" y="8" width="784" height="314" rx="12" fill="var(--sunken)" stroke="var(--line)" />

  <!-- Arbiter -->
  <rect x="34" y="114" width="142" height="72" rx="8" fill="var(--panel)" stroke="var(--accent)" stroke-width="1.6" />
  <text x="105" y="144" text-anchor="middle" fill="var(--ink)" font-size="14" font-weight="700">${escapeHtml(c.arbiter)}</text>
  <text x="105" y="166" text-anchor="middle" fill="var(--ink-2)" font-size="11.5">${escapeHtml(c.arbiterSub)}</text>

  <!-- Scheduler -->
  <rect x="272" y="114" width="174" height="72" rx="8" fill="var(--panel)" stroke="var(--ok)" stroke-width="1.8" />
  <text x="359" y="144" text-anchor="middle" fill="var(--ink)" font-size="14.5" font-weight="700">${escapeHtml(c.scheduler)}</text>
  <text x="359" y="166" text-anchor="middle" fill="var(--ink-2)" font-size="11.5">${escapeHtml(c.schedulerSub)}</text>

  <!-- Workers top row: Poller + Reactionner -->
  <rect x="210" y="24" width="148" height="56" rx="8" fill="var(--panel)" stroke="var(--line-strong)" />
  <text x="284" y="47" text-anchor="middle" fill="var(--ink)" font-size="13.5" font-weight="700">${escapeHtml(c.poller)}</text>
  <text x="284" y="66" text-anchor="middle" fill="var(--ink-2)" font-size="11">${escapeHtml(c.pollerSub)}</text>

  <rect x="378" y="24" width="164" height="56" rx="8" fill="var(--panel)" stroke="var(--line-strong)" />
  <text x="460" y="47" text-anchor="middle" fill="var(--ink)" font-size="13.5" font-weight="700">${escapeHtml(c.reactionner)}</text>
  <text x="460" y="66" text-anchor="middle" fill="var(--ink-2)" font-size="11">${escapeHtml(c.reactionnerSub)}</text>

  <!-- Receiver bottom -->
  <rect x="272" y="244" width="174" height="56" rx="8" fill="var(--panel)" stroke="var(--line-strong)" />
  <text x="359" y="267" text-anchor="middle" fill="var(--ink)" font-size="13.5" font-weight="700">${escapeHtml(c.receiver)}</text>
  <text x="359" y="286" text-anchor="middle" fill="var(--ink-2)" font-size="11">${escapeHtml(c.receiverSub)}</text>

  <!-- Broker -->
  <rect x="572" y="114" width="194" height="72" rx="8" fill="var(--panel)" stroke="var(--accent)" stroke-width="1.6" />
  <text x="669" y="144" text-anchor="middle" fill="var(--ink)" font-size="14" font-weight="700">${escapeHtml(c.broker)}</text>
  <text x="669" y="166" text-anchor="middle" fill="var(--ink-2)" font-size="11.5">${escapeHtml(c.brokerSub)}</text>

  <!-- Database -->
  <rect x="572" y="244" width="194" height="56" rx="8" fill="var(--panel)" stroke="var(--warning)" stroke-width="1.5" />
  <text x="669" y="267" text-anchor="middle" fill="var(--ink)" font-size="13.5" font-weight="700">${escapeHtml(c.db)}</text>
  <text x="669" y="286" text-anchor="middle" fill="var(--ink-2)" font-size="11">${escapeHtml(c.dbSub)}</text>

  <!-- Arrows -->
  <line x1="176" y1="150" x2="266" y2="150" stroke="var(--accent)" stroke-width="1.8" marker-end="url(#arr-arch)" />
  <text x="221" y="140" text-anchor="middle" fill="var(--ink-3)" font-size="10.5">${escapeHtml(c.pushCfg)}</text>

  <line x1="284" y1="80" x2="316" y2="112" stroke="var(--accent)" stroke-width="1.6" marker-start="url(#arr-arch)" marker-end="url(#arr-arch)" />
  <line x1="452" y1="80" x2="412" y2="112" stroke="var(--accent)" stroke-width="1.6" marker-start="url(#arr-arch)" marker-end="url(#arr-arch)" />
  <rect x="292" y="88" width="144" height="18" rx="4" fill="var(--sunken)" />
  <text x="364" y="101" text-anchor="middle" fill="var(--ink-3)" font-size="10.5">${escapeHtml(c.pullWork)}</text>

  <line x1="359" y1="244" x2="359" y2="192" stroke="var(--ink-3)" stroke-width="1.6" marker-end="url(#arr-arch-muted)" />
  <rect x="296" y="210" width="126" height="18" rx="4" fill="var(--sunken)" />
  <text x="359" y="223" text-anchor="middle" fill="var(--ink-3)" font-size="10.5">${escapeHtml(c.pushPassive)}</text>

  <line x1="446" y1="150" x2="566" y2="150" stroke="var(--accent)" stroke-width="1.8" marker-end="url(#arr-arch)" />
  <text x="506" y="140" text-anchor="middle" fill="var(--ink-3)" font-size="10.5">${escapeHtml(c.pullBroks)}</text>

  <line x1="669" y1="186" x2="669" y2="238" stroke="var(--accent)" stroke-width="1.6" marker-start="url(#arr-arch)" marker-end="url(#arr-arch)" />
  <rect x="614" y="205" width="110" height="18" rx="4" fill="var(--sunken)" />
  <text x="669" y="218" text-anchor="middle" fill="var(--ink-3)" font-size="10.5">${escapeHtml(c.persist)}</text>
</svg>`;
}

function renderFailover(c) {
  return `<svg class="diagram-svg" viewBox="0 0 800 250" role="img" aria-labelledby="diag-fail-title diag-fail-desc">
  <title id="diag-fail-title">${escapeHtml(c.title)}</title>
  <desc id="diag-fail-desc">${escapeHtml(c.desc)}</desc>
  <defs>
    <marker id="arr-fail" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto">
      <path d="M 0 1.5 L 8.5 5 L 0 8.5 z" fill="var(--accent)" />
    </marker>
  </defs>
  <rect x="8" y="8" width="784" height="234" rx="12" fill="var(--sunken)" stroke="var(--line)" />

  <!-- 4 Steps -->
  <rect x="26" y="34" width="170" height="82" rx="8" fill="var(--panel)" stroke="var(--accent)" stroke-width="1.5" />
  <text x="111" y="64" text-anchor="middle" fill="var(--ink)" font-size="12.5" font-weight="700">${escapeHtml(c.step1)}</text>
  <text x="111" y="86" text-anchor="middle" fill="var(--ink-2)" font-size="10.5">${escapeHtml(c.step1Sub)}</text>

  <rect x="218" y="34" width="170" height="82" rx="8" fill="var(--panel)" stroke="var(--critical)" stroke-width="1.5" />
  <text x="303" y="64" text-anchor="middle" fill="var(--ink)" font-size="12.5" font-weight="700">${escapeHtml(c.step2)}</text>
  <text x="303" y="86" text-anchor="middle" fill="var(--ink-2)" font-size="10.5">${escapeHtml(c.step2Sub)}</text>

  <rect x="410" y="34" width="170" height="82" rx="8" fill="var(--panel)" stroke="var(--warning)" stroke-width="1.5" />
  <text x="495" y="64" text-anchor="middle" fill="var(--ink)" font-size="12.5" font-weight="700">${escapeHtml(c.step3)}</text>
  <text x="495" y="86" text-anchor="middle" fill="var(--ink-2)" font-size="10.5">${escapeHtml(c.step3Sub)}</text>

  <rect x="602" y="34" width="172" height="82" rx="8" fill="var(--panel)" stroke="var(--ok)" stroke-width="1.6" />
  <text x="688" y="64" text-anchor="middle" fill="var(--ink)" font-size="12.5" font-weight="700">${escapeHtml(c.step4)}</text>
  <text x="688" y="86" text-anchor="middle" fill="var(--ink-2)" font-size="10.5">${escapeHtml(c.step4Sub)}</text>

  <line x1="196" y1="75" x2="212" y2="75" stroke="var(--accent)" stroke-width="1.8" marker-end="url(#arr-fail)" />
  <line x1="388" y1="75" x2="404" y2="75" stroke="var(--accent)" stroke-width="1.8" marker-end="url(#arr-fail)" />
  <line x1="580" y1="75" x2="596" y2="75" stroke="var(--accent)" stroke-width="1.8" marker-end="url(#arr-fail)" />

  <!-- Database fencing bar -->
  <line x1="111" y1="116" x2="111" y2="150" stroke="var(--line-strong)" stroke-dasharray="4 3" />
  <line x1="495" y1="116" x2="495" y2="150" stroke="var(--line-strong)" stroke-dasharray="4 3" />
  <line x1="688" y1="116" x2="688" y2="150" stroke="var(--line-strong)" stroke-dasharray="4 3" />

  <rect x="26" y="152" width="748" height="68" rx="8" fill="var(--panel)" stroke="var(--line-strong)" />
  <text x="400" y="180" text-anchor="middle" fill="var(--ink)" font-size="12.5" font-weight="700">${escapeHtml(c.dbBar)}</text>
  <text x="400" y="203" text-anchor="middle" fill="var(--ok)" font-size="11.5">${escapeHtml(c.guarantee)}</text>
</svg>`;
}

function renderImpactDag(c) {
  return `<svg class="diagram-svg" viewBox="0 0 800 315" role="img" aria-labelledby="diag-dag-title diag-dag-desc">
  <title id="diag-dag-title">${escapeHtml(c.title)}</title>
  <desc id="diag-dag-desc">${escapeHtml(c.desc)}</desc>
  <defs>
    <marker id="arr-dag" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto">
      <path d="M 0 1.5 L 8.5 5 L 0 8.5 z" fill="var(--line-strong)" />
    </marker>
    <marker id="arr-dag-bp" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto">
      <path d="M 0 1.5 L 8.5 5 L 0 8.5 z" fill="var(--unknown)" />
    </marker>
  </defs>
  <rect x="8" y="8" width="784" height="299" rx="12" fill="var(--sunken)" stroke="var(--line)" />

  <!-- Root Problem -->
  <rect x="210" y="24" width="380" height="66" rx="8" fill="var(--panel)" stroke="var(--critical)" stroke-width="2" />
  <text x="400" y="44" text-anchor="middle" fill="var(--critical)" font-size="10.5" font-weight="700">${escapeHtml(c.rootBadge)}</text>
  <text x="400" y="63" text-anchor="middle" fill="var(--ink)" font-size="14" font-weight="700">${escapeHtml(c.rootNode)}</text>
  <text x="400" y="80" text-anchor="middle" fill="var(--ink-2)" font-size="11">${escapeHtml(c.rootSub)}</text>

  <!-- Edges to suppressed impacts -->
  <line x1="310" y1="90" x2="152" y2="128" stroke="var(--line-strong)" stroke-width="1.6" marker-end="url(#arr-dag)" />
  <line x1="400" y1="90" x2="400" y2="128" stroke="var(--line-strong)" stroke-width="1.6" marker-end="url(#arr-dag)" />
  <line x1="490" y1="90" x2="648" y2="128" stroke="var(--line-strong)" stroke-width="1.6" marker-end="url(#arr-dag)" />
  <text x="595" y="109" text-anchor="middle" fill="var(--ink-3)" font-size="10.5">${escapeHtml(c.parentEdge)}</text>

  <!-- Suppressed Impacts -->
  <rect x="36" y="132" width="224" height="62" rx="8" fill="var(--panel)" stroke="var(--warning)" stroke-dasharray="5 3" />
  <text x="148" y="150" text-anchor="middle" fill="var(--warning)" font-size="9.5" font-weight="700">${escapeHtml(c.impactBadge)}</text>
  <text x="148" y="168" text-anchor="middle" fill="var(--ink)" font-size="13" font-weight="700">${escapeHtml(c.imp1)}</text>
  <text x="148" y="184" text-anchor="middle" fill="var(--ink-2)" font-size="10.5">${escapeHtml(c.imp1Sub)}</text>

  <rect x="288" y="132" width="224" height="62" rx="8" fill="var(--panel)" stroke="var(--warning)" stroke-dasharray="5 3" />
  <text x="400" y="150" text-anchor="middle" fill="var(--warning)" font-size="9.5" font-weight="700">${escapeHtml(c.impactBadge)}</text>
  <text x="400" y="168" text-anchor="middle" fill="var(--ink)" font-size="13" font-weight="700">${escapeHtml(c.imp2)}</text>
  <text x="400" y="184" text-anchor="middle" fill="var(--ink-2)" font-size="10.5">${escapeHtml(c.imp2Sub)}</text>

  <rect x="540" y="132" width="224" height="62" rx="8" fill="var(--panel)" stroke="var(--warning)" stroke-dasharray="5 3" />
  <text x="652" y="150" text-anchor="middle" fill="var(--warning)" font-size="9.5" font-weight="700">${escapeHtml(c.impactBadge)}</text>
  <text x="652" y="168" text-anchor="middle" fill="var(--ink)" font-size="13" font-weight="700">${escapeHtml(c.imp3)}</text>
  <text x="652" y="184" text-anchor="middle" fill="var(--ink-2)" font-size="10.5">${escapeHtml(c.imp3Sub)}</text>

  <!-- Edges to BP service -->
  <line x1="148" y1="194" x2="310" y2="228" stroke="var(--unknown)" stroke-width="1.6" marker-end="url(#arr-dag-bp)" />
  <line x1="400" y1="194" x2="400" y2="228" stroke="var(--unknown)" stroke-width="1.6" marker-end="url(#arr-dag-bp)" />
  <line x1="652" y1="194" x2="490" y2="228" stroke="var(--unknown)" stroke-width="1.6" marker-end="url(#arr-dag-bp)" />
  <text x="600" y="216" text-anchor="middle" fill="var(--unknown)" font-size="10.5">${escapeHtml(c.bpEdge)}</text>

  <!-- Business service -->
  <rect x="190" y="232" width="420" height="60" rx="8" fill="var(--panel)" stroke="var(--unknown)" stroke-width="1.8" />
  <text x="400" y="250" text-anchor="middle" fill="var(--unknown)" font-size="10" font-weight="700">${escapeHtml(c.bpBadge)}</text>
  <text x="400" y="268" text-anchor="middle" fill="var(--ink)" font-size="13.5" font-weight="700">${escapeHtml(c.bpNode)}</text>
  <text x="400" y="283" text-anchor="middle" fill="var(--ink-2)" font-size="10.5">${escapeHtml(c.bpSub)}</text>
</svg>`;
}

function renderStorage(c) {
  return `<svg class="diagram-svg" viewBox="0 0 800 265" role="img" aria-labelledby="diag-sto-title diag-sto-desc">
  <title id="diag-sto-title">${escapeHtml(c.title)}</title>
  <desc id="diag-sto-desc">${escapeHtml(c.desc)}</desc>
  <rect x="8" y="8" width="784" height="249" rx="12" fill="var(--sunken)" stroke="var(--line)" />

  <!-- PostgreSQL column -->
  <rect x="26" y="26" width="364" height="156" rx="8" fill="var(--panel)" stroke="var(--ok)" stroke-width="1.8" />
  <text x="44" y="54" fill="var(--ok)" font-size="13" font-weight="700">${escapeHtml(c.pgTitle)}</text>
  <line x1="44" y1="66" x2="372" y2="66" stroke="var(--line)" />
  <text x="44" y="94" fill="var(--ink)" font-size="12">• ${escapeHtml(c.pg1)}</text>
  <text x="44" y="124" fill="var(--ink)" font-size="12">• ${escapeHtml(c.pg2)}</text>
  <text x="44" y="154" fill="var(--ink)" font-size="12">• ${escapeHtml(c.pg3)}</text>

  <!-- docstore column -->
  <rect x="410" y="26" width="364" height="156" rx="8" fill="var(--panel)" stroke="var(--accent)" stroke-width="1.5" />
  <text x="428" y="54" fill="var(--accent)" font-size="13" font-weight="700">${escapeHtml(c.docTitle)}</text>
  <line x1="428" y1="66" x2="756" y2="66" stroke="var(--line)" />
  <text x="428" y="94" fill="var(--ink)" font-size="12">• ${escapeHtml(c.doc1)}</text>
  <text x="428" y="124" fill="var(--ink)" font-size="12">• ${escapeHtml(c.doc2)}</text>
  <text x="428" y="154" fill="var(--ink)" font-size="12">• ${escapeHtml(c.doc3)}</text>

  <!-- Shared guarantee bar -->
  <rect x="26" y="198" width="748" height="42" rx="8" fill="var(--panel)" stroke="var(--line-strong)" />
  <text x="400" y="224" text-anchor="middle" fill="var(--ink-2)" font-size="11.5" font-weight="700">${escapeHtml(c.shared)}</text>
</svg>`;
}

const RENDERERS = {
  architecture: renderArchitecture,
  failover: renderFailover,
  'impact-dag': renderImpactDag,
  storage: renderStorage,
};

export function renderDiagram(name, lang = 'en') {
  const renderer = RENDERERS[name];
  const copy = COPY[lang]?.[name];
  if (!renderer || !copy) {
    throw new Error(`unknown diagram "${name}" (lang=${lang})`);
  }
  return `<figure class="doc-diagram">${renderer(copy)}<figcaption>${escapeHtml(copy.caption)}</figcaption></figure>`;
}
