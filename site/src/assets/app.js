// Shinken-Go site (no dependencies).
// The English text is in the pages. TEXT holds the French one, and what the script itself writes.

const REPO_API = 'https://api.github.com/repos/cepalle/shinken-go';
const CACHE_KEY = 'shinken_go_gh_stats_v1';
const CACHE_TTL_MS = 15 * 60 * 1000;

const TEXT = {
  en: {
    copy: 'Copy',
    copied: 'Copied',
    copy_failed: 'Copy failed',
    preview_btn: 'Preview',
    download_file: 'Download',
    download_zip: 'Download .zip',
    download_tgz: 'Download .tar.gz',
    theme_to_light: 'Switch to light theme',
    theme_to_dark: 'Switch to dark theme',
    rules_desc: 'What an assistant must always respect when it works on Shinken-Go.',
    script_desc: 'Backs up, compares and imports an existing installation, for',

    state_up: 'Running',
    state_standby: 'Standby',
    state_down: 'Down',
    state_waiting: 'Waiting',
    state_took_over: 'Took over',
    none_checks: 'Every host and service is checked.',
    none_alerts: 'Each one is recorded, then sent once.',
    none_console: 'Live, on both Brokers.',
    scheduler_checks: 'Go on. The spare, or the other Schedulers, take its hosts.',
    scheduler_alerts:
      'The new owner sends those not handed over yet. If it cannot tell whether one left, that alert is reported as unconfirmed.',
    scheduler_console: 'Works.',
    arbiter_checks: 'Go on with the last configuration.',
    arbiter_alerts: 'Sent. If a Scheduler stops too, nothing replaces it until an Arbiter is back.',
    arbiter_console: 'Works, without configuration changes.',
    database_checks: 'Go on. Results are stored when it is back.',
    database_alerts:
      'Held until it is back, because another node could send them too. On a single server, they are sent at once and recorded on the local disk.',
    database_console: 'Unavailable, then catches up.',
  },
  fr: {
    nav_home: 'Présentation',
    nav_docs: 'Documentation',
    nav_skills: 'Skills IA',
    footer_license: 'Shinken-Go est un logiciel libre, sous licence GNU AGPL v3.0 ou ultérieure.',

    hero_title: 'Gardez votre configuration Nagios. Changez le moteur.',
    hero_sub:
      'Shinken-Go charge les fichiers Nagios et Shinken tels quels, montre la cause d’une panne avant ses conséquences, et continue de surveiller quand un serveur tombe.',
    cta_start: 'Commencer',
    cta_docs: 'Lire la documentation',
    views_label: 'Console web',
    view_problems: 'Les causes, pas les symptômes',
    view_impact: 'Graphe d’impact',
    view_service: 'Historique d’un service',
    cap_problems: 'Une ligne par cause. Ce qu’elle a cassé est listé dessous, et ne déclenche aucune alerte.',
    cap_impact: 'Suivez une panne, de l’hôte tombé jusqu’au service métier qui en dépend.',
    cap_service: 'État actuel, seuils et jusqu’à 90 jours de mesures, avec les actions à portée de main.',
    meta_license: 'Open source, AGPL v3 ou ultérieure',
    meta_platforms: 'Linux, Windows et macOS',
    meta_updated: 'Dernière modification le',

    arch_title: 'Arrêtez un élément, et voyez ce qui continue',
    arch_sub:
      'Les contrôles continuent quand un Arbiter, un Scheduler ou la base de données s’arrête, et une alerte n’est jamais envoyée deux fois. S’il est impossible de savoir si une alerte est partie, elle est signalée comme non confirmée au lieu d’être renvoyée.',
    outage_label: 'Qu’est-ce qui est en panne ?',
    outage_none: 'Rien',
    outage_scheduler: 'Un Scheduler',
    outage_arbiter: 'Les deux Arbiters',
    outage_database: 'La base de données',
    tier_arbiter: 'Lit la configuration et répartit les hôtes',
    tier_scheduler: 'Décide quoi vérifier, et qui alerter',
    tier_workers: 'Exécutent les contrôles, envoient les alertes, reçoivent les résultats passifs',
    tier_broker: 'Enregistrent les résultats et servent la console',
    out_checks: 'Contrôles',
    out_alerts: 'Alertes',
    out_console: 'Console web',
    state_up: 'En marche',
    state_standby: 'En réserve',
    state_down: 'En panne',
    state_waiting: 'En attente',
    state_took_over: 'A pris le relais',
    none_checks: 'Tous les hôtes et services sont contrôlés.',
    none_alerts: 'Chacune est enregistrée, puis envoyée une fois.',
    none_console: 'En direct, sur les deux Brokers.',
    scheduler_checks: 'Continuent. Le Scheduler de réserve, ou les autres, reprennent ses hôtes.',
    scheduler_alerts:
      'Le repreneur envoie celles qui n’étaient pas parties. S’il ne peut pas savoir si une alerte est partie, elle est signalée comme non confirmée.',
    scheduler_console: 'Fonctionne.',
    arbiter_checks: 'Continuent avec la dernière configuration.',
    arbiter_alerts: 'Envoyées. Si un Scheduler s’arrête aussi, rien ne le remplace avant le retour d’un Arbiter.',
    arbiter_console: 'Fonctionne, sans modification de la configuration.',
    database_checks: 'Continuent. Les résultats sont enregistrés à son retour.',
    database_alerts:
      'Retenues jusqu’à son retour, car un autre nœud pourrait aussi les envoyer. Sur un seul serveur, elles partent tout de suite et sont notées sur le disque local.',
    database_console: 'Indisponible, puis rattrape son retard.',

    compat_title: 'Vos fichiers se chargent tels quels',
    compat_sub:
      'Gardez vos contrôles, modèles, plages horaires, macros, scripts de commande et historique. Validez le dossier que vous avez déjà, puis démarrez.',
    compat_cfg_t: 'Configuration',
    compat_cfg_p:
      '`nagios.cfg` et `shinken.cfg`, modèles et héritage, groupes imbriqués, motifs comme `web-*` et `!staging-*`, `duplicate_foreach`.',
    compat_tp_t: 'Plages horaires et macros',
    compat_tp_p:
      'Exceptions par date, intervalles et énièmes jours de semaine, macros standard, et macros qui lisent un autre hôte, comme `$HOSTSTATE:other$`.',
    compat_cmd_t: 'Plugins et protocoles',
    compat_cmd_p:
      'Seuils par intervalle et données de performance Nagios, 165 commandes `nagios.cmd`, Livestatus (18 tables), CGIs JSON, NRPE v2/v3/v4 et NSCA v2/v3.',
    compat_matrix_cta: 'Tableau de compatibilité complet',
    compat_migrate_cta: 'Convertir et importer l’historique',

    adv_title: 'Ce que vous obtenez',
    adv_binary_t: 'Un seul binaire',
    adv_binary_p:
      'Ni interpréteur ni modules à installer : un fichier, et une base de données. Il fait tout tourner sur un serveur, ou un rôle par serveur.',
    adv_editor_t: 'Un éditeur de configuration qui vous protège',
    adv_editor_p:
      'Chaque modification est validée avant de remplacer un fichier, comparée ligne par ligne, et annulée en un clic.',
    adv_history_t: 'Un historique qui reste rapide',
    adv_history_p:
      'Mesures détaillées pendant 7 jours, horaires pendant 90. Les deux durées se règlent, et les anciennes données sont supprimées pour vous.',
    adv_access_t: 'Des accès maîtrisés',
    adv_access_p:
      'Comptes locaux ou connexion unique, trois rôles, HTTPS, et TLS mutuel entre serveurs. Un compte en lecture seule ne voit jamais les secrets.',
    adv_discovery_t: 'Découverte du réseau',
    adv_discovery_p: 'Analysez un réseau, et attachez les bons contrôles à ce qui répond.',
    adv_triggers_t: 'Des résultats ajustés sans script',
    adv_triggers_p:
      'Des conditions simples changent un état, un message ou un impact métier. Quatre sortes de modulation adaptent les contrôles à l’heure.',

    qs_title: 'Démarrez en quelques minutes',
    qs_sub: 'Docker Compose lance tout, avec une configuration de démonstration.',
    tab_cluster: 'Cluster de 12 conteneurs',
    tab_releases: 'Binaires',
    tab_cli: 'Depuis les sources',
    packs_title: 'Douze packs de surveillance inclus',
    packs_sub:
      'Installez-en un depuis la Console web ou avec `shinken packs install`, et ajoutez les vôtres avec `--packs-dir`.',
    packs_name: 'Pack',
    packs_what: 'Ce qu’il surveille',
    pack_linux: 'Disponibilité, SSH, processeur, mémoire et disques par NRPE',
    pack_http: 'État et latence HTTP et HTTPS, expiration du certificat, alerte sur réponse lente',
    pack_postgresql: 'Disponibilité, connexions, retard de réplication et transactions longues',
    pack_redis: 'Latence, connexions, mémoire et sauvegarde sur disque',
    pack_kubernetes: 'Santé du serveur d’API et expiration du certificat',
    pack_snmp_network: 'Durée de marche, interfaces et processeur des équipements réseau, par SNMP',
    pack_cloud_aws: 'Accès au compte, EC2, RDS, S3 et métriques CloudWatch',
    pack_cloud_gcp: 'Incidents du fournisseur, Compute Engine, Cloud SQL, Cloud Storage et métriques',
    pack_cloud_ovh: 'Incidents du fournisseur, Public Cloud, serveurs dédiés, VPS et expiration des domaines',
    pack_cloud_azure: 'Santé des ressources, machines virtuelles, AKS et métriques',
    pack_cloud_scaleway: 'Incidents du fournisseur, Instances, bases de données et Kapsule',
    pack_cloud_cloudflare: 'Incidents du fournisseur, jeton d’API, zones et pools Load Balancer',
    skills_cta_title: 'Des skills pour votre assistant IA',
    skills_cta_sub:
      'Cinq jeux d’instructions pour configurer, étendre, migrer, exploiter et sécuriser Shinken-Go, avec les scripts de migration.',
    skills_cta_btn: 'Parcourir les skills',

    skills_page_title: 'Des skills pour votre assistant IA',
    skills_page_sub:
      'Des instructions, des références, des règles et des scripts de migration qui apprennent à un assistant à travailler avec Shinken-Go. Prenez tout, ou un skill à la fois.',
    bundle_title: 'Le plugin complet',
    bundle_sub: 'Les cinq skills, leurs références, les règles et les scripts Bash et PowerShell.',
    download_zip: 'Télécharger le .zip',
    download_tgz: 'Télécharger le .tar.gz',
    tab_bash: 'Linux et macOS',
    skills_list_title: 'Un skill à la fois',
    extras_title: 'Règles et scripts',
    extras_sub: 'Les règles sur lesquelles chaque skill s’appuie, et les scripts de migration seuls.',
    preview_btn: 'Aperçu',
    download_file: 'Télécharger',
    close: 'Fermer',
    rules_desc: 'Ce qu’un assistant doit toujours respecter quand il travaille sur Shinken-Go.',
    script_desc: 'Sauvegarde, compare et importe une installation existante, pour',

    docs_page_title: 'Documentation',
    docs_page_sub:
      'Installer, migrer, exploiter et sécuriser Shinken-Go. Le contenu de cette page est en anglais.',
    docs_search_placeholder: 'Filtrer, ex. mTLS',
    no_search_match: 'Aucune section ne contient ce texte.',
    toc_sections: 'Sommaire',
    back_to_top: 'Haut de page',

    nf_title: 'Cette page n’existe pas',
    nf_text:
      'L’adresse a peut-être changé. La documentation a un champ de recherche, et la présentation mène à tout le reste.',
    nf_docs: 'Ouvrir la documentation',
    nf_home: 'Aller à la présentation',

    copy: 'Copier',
    copied: 'Copié',
    copy_failed: 'Échec de la copie',
    theme_to_light: 'Passer au thème clair',
    theme_to_dark: 'Passer au thème sombre',
  },
};

// What each outage of the status board changes. Other nodes keep the state written in the page.
const OUTAGES = {
  none: {},
  scheduler: { 'scheduler-1': 'down', 'scheduler-spare': 'took_over' },
  arbiter: { arbiter: 'down', 'arbiter-spare': 'down' },
  database: {
    database: 'down',
    'reactionner-1': 'waiting',
    'broker-1': 'waiting',
    'broker-2': 'waiting',
    'web-console': 'waiting',
  },
};

function getStored(key, fallback) {
  try {
    return localStorage.getItem(key) || fallback;
  } catch {
    return fallback;
  }
}

function setStored(key, value) {
  try {
    localStorage.setItem(key, value);
  } catch {
    // ignore storage quota errors
  }
}

function currentLang() {
  return getStored('shinken_site_lang', 'en') === 'fr' ? 'fr' : 'en';
}

function t(key) {
  return TEXT[currentLang()][key] || TEXT.en[key] || key;
}

function currentTheme() {
  return document.documentElement.dataset.theme === 'light' ? 'light' : 'dark';
}

function applyTheme(theme) {
  document.documentElement.dataset.theme = theme;
  document
    .getElementById('theme-toggle')
    ?.setAttribute('aria-label', t(theme === 'light' ? 'theme_to_dark' : 'theme_to_light'));
}

function setTextWithInlineCode(el, text) {
  if (!text.includes('`')) {
    el.textContent = text;
    return;
  }
  const parts = text.split(/`([^`]+)`/);
  el.textContent = '';
  parts.forEach((part, idx) => {
    if (!part) return;
    if (idx % 2 === 1) {
      const code = document.createElement('code');
      code.textContent = part;
      el.appendChild(code);
    } else {
      el.appendChild(document.createTextNode(part));
    }
  });
}

// The attributes that can be translated: null is the text of the element.
const TRANSLATED = { 'data-i18n': null, 'data-i18n-placeholder': 'placeholder', 'data-i18n-aria-label': 'aria-label' };
const english = new Map();

function translatePage(lang) {
  for (const [marker, attribute] of Object.entries(TRANSLATED)) {
    for (const el of document.querySelectorAll(`[${marker}]`)) {
      const id = `${marker}:${el.getAttribute(marker)}`;
      if (!english.has(id)) {
        english.set(id, attribute ? el.getAttribute(attribute) : inlineCodeText(el));
      }
      const text = (lang === 'fr' && TEXT.fr[el.getAttribute(marker)]) || english.get(id);
      if (attribute) {
        el.setAttribute(attribute, text);
      } else {
        setTextWithInlineCode(el, text);
      }
    }
  }
}

/** The text of an element, with its code parts between backticks. */
function inlineCodeText(el) {
  return Array.from(el.childNodes, (n) => (n.nodeName === 'CODE' ? `\`${n.textContent}\`` : n.textContent))
    .join('')
    .trim();
}

function applyLang(lang) {
  document.documentElement.lang = lang;
  translatePage(lang);
  const langBtn = document.getElementById('lang-toggle');
  if (langBtn) {
    langBtn.textContent = lang === 'fr' ? 'EN' : 'FR';
    langBtn.setAttribute('aria-label', lang === 'fr' ? 'Switch to English' : 'Passer en français');
  }
  document.querySelectorAll('.copy-btn').forEach((btn) => (btn.textContent = t('copy')));
  applyTheme(currentTheme());
  showOutage();
  showLastChange();
  if (skillsManifest) renderSkillsHub(skillsManifest);
}

function escapeHtml(str) {
  return String(str)
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;');
}

function safeHref(raw) {
  const s = String(raw || '').trim();
  if (/^(https?:\/\/|\.\/|\.\.\/|#)/i.test(s)) {
    return escapeHtml(s);
  }
  return '#';
}

function formatInlineMarkdown(raw) {
  const codeSpans = [];
  const links = [];
  let text = String(raw || '').replace(/`([^`]+)`/g, (_, code) => {
    const idx = codeSpans.length;
    codeSpans.push(`<code>${escapeHtml(code)}</code>`);
    return `\u0000C${idx}\u0000`;
  });
  text = text.replace(/\[([^\]]+)\]\(([^)]+)\)/g, (_, label, url) => {
    const idx = links.length;
    const href = safeHref(url);
    const isExt = /^https?:\/\//i.test(url);
    const safeLabel = escapeHtml(label).replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>').replace(/\*([^*]+)\*/g, '<em>$1</em>');
    links.push(`<a href="${href}"${isExt ? ' target="_blank" rel="noopener noreferrer"' : ''}>${safeLabel}</a>`);
    return `\u0000L${idx}\u0000`;
  });
  let out = escapeHtml(text);
  out = out.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  out = out.replace(/\*([^*]+)\*/g, '<em>$1</em>');
  out = out.replace(/\u0000L(\d+)\u0000/g, (_, i) => links[Number(i)] || '');
  out = out.replace(/\u0000C(\d+)\u0000/g, (_, i) => codeSpans[Number(i)] || '');
  return out;
}

/**
 * Strict XSS-safe Markdown renderer (all untrusted text escaped before inline formatting).
 */
function renderMarkdownSafe(md) {
  const lines = String(md || '').replaceAll('\r\n', '\n').split('\n');
  const html = [];
  let inCode = false;
  let codeBuf = [];
  let listType = null;
  let tableBuf = [];

  const closeList = () => {
    if (listType) {
      html.push(`</${listType}>`);
      listType = null;
    }
  };

  const flushTable = () => {
    if (tableBuf.length === 0) return;
    const rows = tableBuf.filter((line) => !/^\s*\|?[\s:-]+\|[\s|:-]*$/.test(line));
    if (rows.length > 0) {
      html.push('<table>');
      rows.forEach((row, idx) => {
        const cells = row
          .trim()
          .replace(/^\|/, '')
          .replace(/\|$/, '')
          .split('|')
          .map((c) => c.trim());
        const tag = idx === 0 ? 'th' : 'td';
        const wrapped = cells.map((c) => `<${tag}>${formatInlineMarkdown(c)}</${tag}>`).join('');
        html.push(`<tr>${wrapped}</tr>`);
      });
      html.push('</table>');
    }
    tableBuf = [];
  };

  for (const line of lines) {
    if (line.trimStart().startsWith('```')) {
      closeList();
      flushTable();
      if (!inCode) {
        inCode = true;
        codeBuf = [];
      } else {
        html.push(`<pre><code>${escapeHtml(codeBuf.join('\n'))}</code></pre>`);
        inCode = false;
      }
      continue;
    }
    if (inCode) {
      codeBuf.push(line);
      continue;
    }

    if (/^\s*\|.*\|\s*$/.test(line)) {
      closeList();
      tableBuf.push(line);
      continue;
    }
    flushTable();

    const trimmed = line.trim();
    if (!trimmed) {
      closeList();
      continue;
    }

    const hMatch = trimmed.match(/^(#{1,4})\s+(.+)$/);
    if (hMatch) {
      closeList();
      const level = Math.min(3, hMatch[1].length);
      html.push(`<h${level}>${formatInlineMarkdown(hMatch[2])}</h${level}>`);
      continue;
    }

    const ulMatch = trimmed.match(/^[-*]\s+(.+)$/);
    if (ulMatch) {
      if (listType !== 'ul') {
        closeList();
        html.push('<ul>');
        listType = 'ul';
      }
      html.push(`<li>${formatInlineMarkdown(ulMatch[1])}</li>`);
      continue;
    }

    const olMatch = trimmed.match(/^\d+\.\s+(.+)$/);
    if (olMatch) {
      if (listType !== 'ol') {
        closeList();
        html.push('<ol>');
        listType = 'ol';
      }
      html.push(`<li>${formatInlineMarkdown(olMatch[1])}</li>`);
      continue;
    }

    closeList();
    html.push(`<p>${formatInlineMarkdown(trimmed)}</p>`);
  }

  closeList();
  flushTable();
  if (inCode) {
    html.push(`<pre><code>${escapeHtml(codeBuf.join('\n'))}</code></pre>`);
  }
  return html.join('\n');
}

function formatBytes(bytes) {
  if (!Number.isFinite(bytes) || bytes < 1024) return `${bytes || 0} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

function initCode() {
  for (const code of document.querySelectorAll('.code-wrap pre code')) {
    if (code.children.length === 0) {
      code.innerHTML = escapeHtml(code.textContent).replace(
        /(^|\s)(# .*)$/gm,
        '$1<span class="tok-comment">$2</span>'
      );
    }
  }
  for (const wrap of document.querySelectorAll('.code-wrap:not([data-no-copy])')) {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'copy-btn';
    btn.textContent = t('copy');
    let resetTimer = null;
    btn.addEventListener('click', async () => {
      if (resetTimer !== null) clearTimeout(resetTimer);
      try {
        await navigator.clipboard.writeText(wrap.querySelector('pre').textContent.trim());
        btn.classList.add('copied');
        btn.textContent = t('copied');
      } catch {
        btn.textContent = t('copy_failed');
      }
      resetTimer = setTimeout(() => {
        resetTimer = null;
        btn.classList.remove('copied');
        btn.textContent = t('copy');
      }, 1600);
    });
    wrap.appendChild(btn);
  }
}

/** Selects a tab on click, and with the arrow keys once the row has the focus. */
function wireTabs(row, onSelect) {
  const buttons = Array.from(row.querySelectorAll('.tab-btn'));
  const select = (btn) => {
    for (const b of buttons) {
      b.classList.toggle('active', b === btn);
      b.setAttribute('aria-selected', String(b === btn));
      b.tabIndex = b === btn ? 0 : -1;
    }
    onSelect(btn);
  };
  buttons.forEach((btn, i) => {
    btn.tabIndex = btn.classList.contains('active') ? 0 : -1;
    btn.addEventListener('click', () => select(btn));
    btn.addEventListener('keydown', (e) => {
      const step = { ArrowRight: 1, ArrowLeft: -1 }[e.key];
      if (!step) return;
      e.preventDefault();
      const next = buttons[(i + step + buttons.length) % buttons.length];
      next.focus();
      select(next);
    });
  });
  return select;
}

function initTabs() {
  for (const group of document.querySelectorAll('[data-tabs]')) {
    const panels = group.querySelectorAll('.tab-panel');
    wireTabs(group.querySelector('.tabs'), (btn) => {
      panels.forEach((p) => p.classList.toggle('active', p.dataset.panel === btn.dataset.tab));
    });
  }
}

/** Status board of the home page: shows what the selected outage changes. */
function showOutage() {
  const board = document.getElementById('outage-board');
  if (!board) return;
  const outage = board.querySelector('input[name="outage"]:checked')?.value || 'none';
  for (const node of board.querySelectorAll('.node')) {
    node.dataset.normal ??= node.dataset.state;
    node.dataset.state = OUTAGES[outage][node.dataset.node] || node.dataset.normal;
    node.querySelector('.node-state').textContent = t(`state_${node.dataset.state}`);
  }
  for (const topic of ['checks', 'alerts', 'console']) {
    document.getElementById(`out-${topic}`).textContent = t(`${outage}_${topic}`);
  }
}

let lastChange = null;

function showLastChange() {
  const date = new Date(lastChange || NaN);
  if (Number.isNaN(date.getTime())) return;
  document.getElementById('gh-updated').textContent = date.toLocaleDateString(currentLang(), { dateStyle: 'long' });
  document.getElementById('gh-meta').hidden = false;
}

async function initLastChange() {
  if (!document.getElementById('gh-meta')) return;
  try {
    const cached = JSON.parse(sessionStorage.getItem(CACHE_KEY) || 'null');
    if (cached && Date.now() - cached.ts < CACHE_TTL_MS) lastChange = cached.data?.pushed_at;
    if (!lastChange) {
      const resp = await fetch(REPO_API, { headers: { Accept: 'application/vnd.github+json' } });
      if (!resp.ok) return;
      lastChange = (await resp.json()).pushed_at;
      sessionStorage.setItem(CACHE_KEY, JSON.stringify({ ts: Date.now(), data: { pushed_at: lastChange } }));
    }
  } catch {
    // Offline, or storage refused: the date is only a detail.
  }
  showLastChange();
}

function initDocs() {
  const input = document.getElementById('docs-search');
  if (!input) return;
  const sidebar = document.getElementById('docs-sidebar');
  const tocToggle = document.getElementById('docs-toc-toggle');
  const tocLabel = document.getElementById('docs-toc-label');
  const sections = Array.from(document.querySelectorAll('.doc-section'));
  const groups = Array.from(document.querySelectorAll('.toc-group'));
  const isNarrow = () => window.matchMedia('(max-width: 1024px)').matches;
  const linkOf = (id) => document.querySelector(`.sidebar-link[href="#${id}"]`);

  for (const heading of document.querySelectorAll('.docs-content h2, .docs-content h3[id]')) {
    const id = heading.id || heading.closest('.doc-section').id;
    const anchor = document.createElement('a');
    anchor.className = 'anchor';
    anchor.href = `#${id}`;
    anchor.textContent = '#';
    anchor.setAttribute('aria-label', heading.textContent);
    heading.append(anchor);
  }

  const setTocOpen = (open) => {
    sidebar.classList.toggle('toc-open', open);
    tocToggle.setAttribute('aria-expanded', String(open));
  };

  tocToggle.addEventListener('click', () => setTocOpen(!sidebar.classList.contains('toc-open')));
  document.getElementById('docs-nav-drawer').addEventListener('click', (e) => {
    if (e.target.closest('a') && isNarrow()) setTocOpen(false);
  });
  document.addEventListener('click', (e) => {
    if (!sidebar.contains(e.target)) setTocOpen(false);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') setTocOpen(false);
  });

  const showActive = (id) => {
    document.querySelectorAll('.sidebar-link.active').forEach((l) => l.classList.remove('active'));
    const link = linkOf(id);
    if (!link) return;
    link.classList.add('active');
    if (!input.value.trim()) setLabel(link.textContent);
  };
  const setLabel = (text) => {
    // The label is no longer the translated "Sections" once it names one.
    tocLabel.removeAttribute('data-i18n');
    tocLabel.textContent = text;
  };

  input.addEventListener('input', () => {
    const q = input.value.trim().toLowerCase();
    const matches = sections.filter((s) => `${s.dataset.keywords} ${s.textContent}`.toLowerCase().includes(q));
    sections.forEach((s) => s.classList.toggle('search-dim', !matches.includes(s)));
    groups.forEach((g) => {
      const id = g.querySelector('.sidebar-link').getAttribute('href').slice(1);
      g.hidden = !matches.some((s) => s.id === id);
    });
    document.getElementById('docs-empty').hidden = matches.length > 0;
    if (q) {
      setLabel(`${matches.length} / ${sections.length}`);
    } else {
      const active = document.querySelector('.sidebar-link.active');
      if (active) setLabel(active.textContent);
    }
    if (isNarrow()) setTocOpen(q !== '');
  });

  const observer = new IntersectionObserver(
    (entries) => entries.filter((e) => e.isIntersecting).forEach((e) => showActive(e.target.id)),
    { rootMargin: '-18% 0px -70% 0px' }
  );
  sections.forEach((s) => observer.observe(s));

  const top = document.getElementById('back-to-top');
  const updateTop = () => top.classList.toggle('visible', window.scrollY > 900);
  window.addEventListener('scroll', updateTop, { passive: true });
  top.addEventListener('click', () => window.scrollTo({ top: 0 }));
  updateTop();
}

let modalOpener = null;

function openPreviewModal(title, docs) {
  if (!Array.isArray(docs) || docs.length === 0) return;
  const tabs = document.getElementById('modal-tabs');
  const body = document.getElementById('modal-body');
  document.getElementById('modal-title').textContent = title;
  tabs.innerHTML = docs
    .map((d, i) => `<button type="button" class="tab-btn" role="tab" data-tab="${i}">${escapeHtml(d.label)}</button>`)
    .join('');
  const select = wireTabs(tabs, (btn) => {
    body.innerHTML = `<div class="md-preview">${renderMarkdownSafe(docs[btn.dataset.tab].content)}</div>`;
    body.scrollTop = 0;
  });
  if (tabs.firstElementChild) select(tabs.firstElementChild);

  modalOpener = document.activeElement;
  document.getElementById('skill-modal').classList.add('open');
  document.getElementById('skill-modal').setAttribute('aria-hidden', 'false');
  document.body.style.overflow = 'hidden';
  document.getElementById('modal-close').focus();
}

function initModal() {
  const backdrop = document.getElementById('skill-modal');
  if (!backdrop) return;
  const close = () => {
    backdrop.classList.remove('open');
    backdrop.setAttribute('aria-hidden', 'true');
    document.body.style.overflow = '';
    modalOpener?.focus();
  };
  document.getElementById('modal-close').addEventListener('click', close);
  backdrop.addEventListener('click', (e) => {
    if (e.target === backdrop) close();
  });
  document.addEventListener('keydown', (e) => {
    if (!backdrop.classList.contains('open')) return;
    if (e.key === 'Escape') close();
    if (e.key !== 'Tab') return;
    // The focus stays in the window while it is open.
    const stops = Array.from(backdrop.querySelectorAll('button, a[href], input, select, textarea, [tabindex]')).filter(
      (el) => !el.disabled && el.tabIndex >= 0 && el.getClientRects().length > 0
    );
    if (stops.length === 0) {
      e.preventDefault();
      return;
    }
    const first = stops[0];
    const last = stops.at(-1);
    if (!backdrop.contains(document.activeElement)) {
      e.preventDefault();
      (e.shiftKey ? last : first).focus();
      return;
    }
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first.focus();
    }
  });
}

let skillsManifest = null;

function downloadRow({ title, id, meta, text, links, sha256, preview }) {
  const row = document.createElement('article');
  row.className = 'row';
  row.innerHTML = `
    <div>
      <h3${id ? '' : ' class="mono"'}>${escapeHtml(title)}</h3>
      ${id ? `<div class="mono">${escapeHtml(id)}</div>` : ''}
      <div class="meta">${escapeHtml(meta)}</div>
    </div>
    <div>
      <p>${escapeHtml(text)}</p>
      <div class="actions">
        ${links.map((l) => `<a class="btn btn-sm" href="${safeHref(l.url)}" download="${escapeHtml(l.name)}">${escapeHtml(l.label)}</a>`).join('')}
        ${preview ? `<button type="button" class="btn btn-sm">${escapeHtml(t('preview_btn'))}</button>` : ''}
      </div>
      <div class="checksum-line mono">SHA-256 ${escapeHtml(sha256)}</div>
    </div>`;
  row.querySelector('button')?.addEventListener('click', () => openPreviewModal(title, preview));
  return row;
}

function renderSkillsHub({ plugin, skills, rules, scripts }) {
  const fr = currentLang() === 'fr';
  document.getElementById('bundle-zip-btn').textContent = `${t('download_zip')} (${formatBytes(plugin.zip.size)})`;
  document.getElementById('bundle-tgz-btn').textContent = `${t('download_tgz')} (${formatBytes(plugin.tarGz.size)})`;
  document.getElementById('bundle-checksum').innerHTML =
    `SHA-256 .zip ${escapeHtml(plugin.zip.sha256)}<br />SHA-256 .tar.gz ${escapeHtml(plugin.tarGz.sha256)}`;

  document.getElementById('skills-grid').replaceChildren(
    ...skills.map((s) =>
      downloadRow({
        title: fr ? s.titleFr : s.title,
        id: s.id,
        meta: formatBytes(s.zipSize),
        text: fr ? s.summaryFr : s.summary,
        links: [
          { url: s.zipUrl, name: `skill-${s.id}.zip`, label: t('download_zip') },
          { url: s.rawSkillUrl, name: `${s.id}-SKILL.md`, label: 'SKILL.md' },
        ],
        sha256: s.zipSha256,
        preview: [
          { label: 'SKILL.md', content: s.markdown },
          ...(s.references || []).map((r) => ({ label: r.name, content: r.content })),
        ],
      })
    )
  );

  document.getElementById('extras-grid').replaceChildren(
    downloadRow({
      title: rules.name,
      meta: formatBytes(rules.size),
      text: t('rules_desc'),
      links: [{ url: rules.url, name: rules.name, label: t('download_file') }],
      sha256: rules.sha256,
      preview: [{ label: rules.name, content: rules.content }],
    }),
    ...scripts.map((s) =>
      downloadRow({
        title: s.name,
        meta: formatBytes(s.size),
        text: `${t('script_desc')} ${s.platform}.`,
        links: [{ url: s.rawUrl, name: s.name, label: t('download_file') }],
        sha256: s.sha256,
      })
    )
  );
}

async function initSkillsHub() {
  const grid = document.getElementById('skills-grid');
  if (!grid) return;
  try {
    const resp = await fetch('./skills-manifest.json');
    if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
    skillsManifest = await resp.json();
    renderSkillsHub(skillsManifest);
  } catch (err) {
    console.warn('Could not load skills-manifest.json:', err);
    const msg =
      currentLang() === 'fr'
        ? 'Impossible de charger la liste des skills. Rechargez la page ou téléchargez les archives depuis le dépôt GitHub.'
        : 'Unable to load skills manifest. Please reload the page or download archives from the GitHub repository.';
    grid.innerHTML = `<div class="note" role="alert">${escapeHtml(msg)}</div>`;
  }
}

function initNav() {
  document.getElementById('theme-toggle').addEventListener('click', () => {
    const next = currentTheme() === 'light' ? 'dark' : 'light';
    setStored('shinken_site_theme', next);
    applyTheme(next);
  });
  document.getElementById('lang-toggle').addEventListener('click', () => {
    const next = currentLang() === 'fr' ? 'en' : 'fr';
    setStored('shinken_site_lang', next);
    applyLang(next);
  });

  const menuBtn = document.getElementById('mobile-menu-btn');
  const navLinks = document.getElementById('nav-links');
  const setOpen = (open) => {
    navLinks.classList.toggle('open', open);
    menuBtn.setAttribute('aria-expanded', String(open));
  };
  menuBtn.addEventListener('click', () => setOpen(!navLinks.classList.contains('open')));
  document.addEventListener('click', (e) => {
    if (!menuBtn.contains(e.target)) setOpen(false);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') setOpen(false);
  });
}

function init() {
  initNav();
  initCode();
  applyLang(currentLang());
  initTabs();
  initModal();
  initDocs();
  document.getElementById('outage-board')?.addEventListener('change', showOutage);
  initLastChange();
  initSkillsHub();
}

document.addEventListener('DOMContentLoaded', init);
