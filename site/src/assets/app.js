// Shinken-Go GitHub Pages interactive enhancements (zero dependencies).

const REPO_API = 'https://api.github.com/repos/cepalle/shinken-go';
const CACHE_KEY = 'shinken_go_gh_stats_v1';
const CACHE_TTL_MS = 15 * 60 * 1000;

const I18N = {
  en: {
    nav_home: 'Overview',
    nav_docs: 'Documentation',
    nav_skills: 'AI Skills',
    nav_github: 'GitHub',
    hero_eyebrow: 'Open-Source Distributed Monitoring · AGPL-3.0-or-later',
    badge_compat: 'Nagios 3/4 & Shinken 2.x Compatible',
    hero_title_1: 'Distributed monitoring, engineered for ',
    hero_title_2: 'speed, HA & security',
    hero_sub:
      'Shinken-Go brings Shinken’s proven 6-daemon monitoring architecture to a single static Go binary, a modern NOC Web Console, and high-scale persistent storage — with full Nagios 3/4 & Shinken 2.x drop-in compatibility and automatic migration.',
    cta_start: 'Get Started',
    cta_releases: 'GitHub Releases',
    cta_docs: 'Read Docs',
    cta_skills: 'Download AI Skills',
    stat_daemons: 'HA Daemons',
    stat_packs: 'Built-In Packs',
    stat_skills: 'AI Agent Skills',
    stat_extcmd: 'nagios.cmd Orders',
    stat_stars: 'GitHub Stars',
    stat_forks: 'GitHub Forks',
    adv_title: 'Key Advantages of Shinken-Go',
    adv_sub: 'Built on Shinken’s proven distributed model with modern performance, reliability, and operational clarity.',
    card_compat_title: 'Nagios 3/4 & Shinken 2.x Drop-In',
    card_compat_desc:
      'Loads existing Nagios 3/4 and Shinken 2.x `.cfg` topologies directly, supports 57 `nagios.cmd` commands, Livestatus LQL & range thresholds, converts configs via CLI/REST/WebUI, and imports historical data.',
    compat_title: 'Nagios 3/4 & Shinken 2.x Drop-In Compatibility',
    compat_sub:
      'Keep your existing checks, templates, timeperiods, macros, external command scripts, and historical data while upgrading to Go.',
    compat_cfg_t: 'Config & Inheritance',
    compat_cfg_p:
      '`nagios.cfg`, `shinken.cfg`, multiple `resource_file`, recursive `cfg_dir`, `\\` continuations, nested `*_members` with cycle detection, `web-*`/`!staging-*` globs, and `duplicate_foreach`.',
    compat_tp_t: 'Timeperiods & Macros',
    compat_tp_p:
      'Full date exceptions (ranges, wrap-around, negative month-days, `day -1`, nth weekdays, `/ N` skips, DST-safe), standard macros, and live on-demand macros (`$HOSTSTATE:other$`, `$SERVICESTATE:h:s$`).',
    compat_cmd_t: 'Engine, Plugins & Protocols',
    compat_cmd_p:
      '`check_freshness`, stalking, flap options, sticky acks (`1` vs `2`), Nagios threshold ranges (`10:`, `~:10`, `@10:20`), `U` perfdata, 57 `nagios.cmd` commands, Livestatus LQL, NRPE v2 & NSCA v3.',
    compat_matrix_cta: 'View Full Compatibility Matrix →',
    releases_cta: 'Pre-Compiled Binaries (GitHub Releases) ↗',
    tab_releases: 'Pre-Compiled Releases',
    arch_title: '6-Daemon High-Availability Architecture',
    arch_sub: 'Run all 6 real daemons in all-in-one mode or scale horizontally as an epoch-fenced 12-container / Kubernetes HA cluster.',
    qs_title: 'Quickstart in Minutes',
    qs_sub: 'Choose Docker Compose, full 12-container HA cluster, Kubernetes Helm v3, or local CLI.',
    packs_title: 'Embedded Monitoring Packs',
    packs_sub: 'Six collision-free packs ready to install via CLI, REST API, or Web Console — extensible with --packs-dir.',
    skills_cta_title: 'Automate Operations with Downloadable AI Skills',
    skills_cta_sub:
      'Download the complete Antigravity agent plugin bundle (.zip / .tar.gz) or individual skills for configuration, customization, zero-loss migration, HA operations, and hardened deployment.',
    skills_cta_btn: 'Browse & Download Skills',
    skills_page_title: 'Downloadable AI Agent Plugin & Skills',
    skills_page_sub:
      'Ready-to-use skills, reference docs, operational rules, and zero-loss migration scripts — packaged cleanly as .zip, .tar.gz, and raw Markdown files.',
    docs_page_title: 'Documentation',
    docs_page_sub:
      'Nagios 3/4 & Shinken 2.x compatibility matrix, deployment guides, pre-compiled GitHub Releases, 6-daemon HA fencing internals, storage scaling, migration workflows, security hardening, and full API/CLI reference.',
    docs_search_placeholder: 'Search docs (e.g. mTLS, Helm, keyset)…',
    bundle_title: 'Complete Plugin Bundle',
    bundle_sub: 'Contains plugin.json, rules/AGENTS.md, all 5 skills, directive references, and Bash/PowerShell migration scripts.',
    download_zip: 'Download .zip',
    download_tgz: 'Download .tar.gz',
    download_skill_md: 'SKILL.md',
    preview_btn: 'Preview',
    extras_title: 'Operational Rules & Migration Scripts',
    extras_sub: 'Direct downloads for standalone scripts and always-on AGENTS.md invariants.',
    close: 'Close',
    copy: 'Copy',
    copied: 'Copied',
    meta_license: 'License',
    meta_updated: 'Last push',
    meta_issues: 'Open issues',
    meta_runtime: 'Stack',
    no_search_match: 'No documentation section matches your filter.',
    toc_sections: 'Sections',
    pan_hint: 'Swipe horizontally to explore the diagram →',
    back_to_top: 'Back to top',
    bundle_skills_unit: 'skills',
    bundle_files_unit: 'files',
    rules_desc: 'Always-on operational invariants for Shinken-Go AI agents.',
    script_desc_suffix: 'Zero-loss backup, config parity & database import automation.',
  },
  fr: {
    nav_home: 'Présentation',
    nav_docs: 'Documentation',
    nav_skills: 'Skills IA',
    nav_github: 'GitHub',
    hero_eyebrow: 'Supervision distribuée open source · AGPL-3.0-or-later',
    badge_compat: 'Compatible Nagios 3/4 & Shinken 2.x',
    hero_title_1: 'La supervision distribuée pensée pour la ',
    hero_title_2: 'vitesse, la HA et la sécurité',
    hero_sub:
      'Shinken-Go transpose l’architecture éprouvée à 6 daemons de Shinken dans un binaire Go unique, une console NOC moderne et un stockage haute échelle — avec compatibilité native Nagios 3/4 & Shinken 2.x et migration automatique.',
    cta_start: 'Démarrer',
    cta_releases: 'Releases GitHub',
    cta_docs: 'Lire la doc',
    cta_skills: 'Télécharger les Skills',
    stat_daemons: 'Daemons HA',
    stat_packs: 'Packs intégrés',
    stat_skills: 'Skills IA',
    stat_extcmd: 'Ordres nagios.cmd',
    stat_stars: 'Étoiles GitHub',
    stat_forks: 'Forks GitHub',
    adv_title: 'Les avantages clés de Shinken-Go',
    adv_sub: 'Appuyé sur le modèle distribué de Shinken, enrichi pour la performance, la résilience et l’exploitation moderne.',
    card_compat_title: 'Drop-in Nagios 3/4 & Shinken 2.x',
    card_compat_desc:
      'Charge directement vos configurations Nagios 3/4 et Shinken 2.x (`.cfg`), gère 57 commandes `nagios.cmd`, Livestatus LQL et les plages de seuils, convertit via CLI/REST/WebUI et importe l’historique.',
    compat_title: 'Compatibilité drop-in Nagios 3/4 & Shinken 2.x',
    compat_sub:
      'Conservez vos sondes, modèles, périodes temporelles, macros, commandes externes et historiques tout en passant à Go.',
    compat_cfg_t: 'Config & héritage',
    compat_cfg_p:
      '`nagios.cfg`, `shinken.cfg`, plusieurs `resource_file`, `cfg_dir` récursif, continuations `\\`, `*_members` imbriqués avec détection de cycles, globs `web-*`/`!staging-*` et `duplicate_foreach`.',
    compat_tp_t: 'Timeperiods & macros',
    compat_tp_p:
      'Exceptions de dates complètes (plages, passage d’année, jours négatifs, `day -1`, nième jour, `/ N`, sûr DST), macros standard et macros à la demande (`$HOSTSTATE:other$`, `$SERVICESTATE:h:s$`).',
    compat_cmd_t: 'Moteur, plugins & protocoles',
    compat_cmd_p:
      '`check_freshness`, stalking, options de flap, acks collants (`1` vs `2`), plages de seuils Nagios (`10:`, `~:10`, `@10:20`), perfdata `U`, 57 commandes `nagios.cmd`, Livestatus LQL, NRPE v2 & NSCA v3.',
    compat_matrix_cta: 'Voir la matrice de compatibilité →',
    releases_cta: 'Binaires précompilés (GitHub Releases) ↗',
    tab_releases: 'Binaires précompilés',
    arch_title: 'Architecture Haute Disponibilité à 6 Daemons',
    arch_sub: 'Exécutez les 6 daemons en mode all-in-one ou déployez un cluster HA 12 conteneurs / Kubernetes avec fencing par époque.',
    qs_title: 'Démarrage rapide en quelques minutes',
    qs_sub: 'Choisissez Docker Compose, le cluster HA 12 conteneurs, Kubernetes Helm v3 ou le CLI local.',
    packs_title: 'Packs de supervision embarqués',
    packs_sub: 'Six packs sans collision installables par CLI, API REST ou interface web — extensibles via --packs-dir.',
    skills_cta_title: 'Automatisez vos opérations avec les Skills IA téléchargeables',
    skills_cta_sub:
      'Téléchargez le plugin complet (.zip / .tar.gz) ou chaque skill à l’unité pour la configuration, la personnalisation, la migration sans perte, la HA et le déploiement sécurisé.',
    skills_cta_btn: 'Explorer & télécharger',
    skills_page_title: 'Plugin & Skills IA téléchargeables',
    skills_page_sub:
      'Skills prêts à l’emploi, références, règles opérationnelles et scripts de migration sans perte — empaquetés en .zip, .tar.gz et Markdown brut.',
    docs_page_title: 'Documentation',
    docs_page_sub:
      'Matrice de compatibilité Nagios 3/4 & Shinken 2.x, guides de déploiement, releases GitHub précompilées, internals HA 6 daemons, scalabilité du stockage, migration, sécurité et référence API/CLI complète.',
    docs_search_placeholder: 'Rechercher (ex. mTLS, Helm, keyset)…',
    bundle_title: 'Archive complète du plugin',
    bundle_sub: 'Contient plugin.json, rules/AGENTS.md, les 5 skills, les références et les scripts Bash/PowerShell.',
    download_zip: 'Télécharger .zip',
    download_tgz: 'Télécharger .tar.gz',
    download_skill_md: 'SKILL.md',
    preview_btn: 'Aperçu',
    extras_title: 'Règles opérationnelles & scripts de migration',
    extras_sub: 'Téléchargement direct des scripts autonomes et des invariants AGENTS.md.',
    close: 'Fermer',
    copy: 'Copier',
    copied: 'Copié',
    meta_license: 'Licence',
    meta_updated: 'Dernier push',
    meta_issues: 'Issues ouvertes',
    meta_runtime: 'Stack',
    no_search_match: 'Aucune section ne correspond à cette recherche.',
    toc_sections: 'Sommaire',
    pan_hint: 'Glissez horizontalement pour parcourir le schéma →',
    back_to_top: 'Haut de page',
    bundle_skills_unit: 'skills',
    bundle_files_unit: 'fichiers',
    rules_desc: 'Invariants opérationnels permanents pour les agents IA Shinken-Go.',
    script_desc_suffix: 'Sauvegarde sans perte, parité de configuration et automatisation d’import en base.',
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
  const lang = currentLang();
  return (I18N[lang] && I18N[lang][key]) || I18N.en[key] || key;
}

function applyTheme(theme) {
  const normalized = theme === 'light' ? 'light' : 'dark';
  if (normalized === 'light') {
    document.documentElement.setAttribute('data-theme', 'light');
  } else {
    document.documentElement.removeAttribute('data-theme');
  }
  const btn = document.getElementById('theme-toggle');
  if (btn) {
    btn.textContent = normalized === 'light' ? '☾' : '☀';
    btn.setAttribute('aria-label', normalized === 'light' ? 'Switch to dark theme' : 'Switch to light theme');
  }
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

function applyLang(lang) {
  const normalized = lang === 'fr' ? 'fr' : 'en';
  document.documentElement.lang = normalized;
  for (const el of document.querySelectorAll('[data-i18n]')) {
    const k = el.getAttribute('data-i18n');
    if (k && I18N[normalized][k]) {
      setTextWithInlineCode(el, I18N[normalized][k]);
    }
  }
  for (const el of document.querySelectorAll('[data-i18n-placeholder]')) {
    const k = el.getAttribute('data-i18n-placeholder');
    if (k && I18N[normalized][k]) {
      el.setAttribute('placeholder', I18N[normalized][k]);
    }
  }
  for (const el of document.querySelectorAll('[data-i18n-aria-label]')) {
    const k = el.getAttribute('data-i18n-aria-label');
    if (k && I18N[normalized][k]) {
      el.setAttribute('aria-label', I18N[normalized][k]);
    }
  }
  const langBtn = document.getElementById('lang-toggle');
  if (langBtn) {
    langBtn.textContent = normalized === 'fr' ? 'EN' : 'FR';
    langBtn.setAttribute('aria-label', normalized === 'fr' ? 'Switch language to English' : 'Passer en français');
  }
  if (window.__shinkenManifest) {
    renderSkillsHub(window.__shinkenManifest);
  }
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
  let out = escapeHtml(raw);
  out = out.replace(/`([^`]+)`/g, '<code>$1</code>');
  out = out.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  out = out.replace(/\*([^*]+)\*/g, '<em>$1</em>');
  out = out.replace(/\[([^\]]+)\]\(([^)]+)\)/g, (_, label, url) => {
    const href = safeHref(url);
    const isExt = /^https?:\/\//i.test(url);
    return `<a href="${href}"${isExt ? ' target="_blank" rel="noopener noreferrer"' : ''}>${label}</a>`;
  });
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

function initCopyButtons() {
  for (const wrap of document.querySelectorAll('.code-wrap')) {
    if (wrap.querySelector('.copy-btn')) continue;
    const pre = wrap.querySelector('pre');
    if (!pre) continue;
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'copy-btn';
    btn.textContent = t('copy');
    btn.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(pre.innerText.trim());
        btn.classList.add('copied');
        btn.textContent = t('copied');
        setTimeout(() => {
          btn.classList.remove('copied');
          btn.textContent = t('copy');
        }, 1600);
      } catch {
        btn.textContent = 'Error';
      }
    });
    wrap.appendChild(btn);
  }
}

function initTabs() {
  for (const group of document.querySelectorAll('[data-tabs]')) {
    const buttons = group.querySelectorAll('.tab-btn');
    const panels = group.querySelectorAll('.tab-panel');
    buttons.forEach((btn) => {
      btn.addEventListener('click', () => {
        const target = btn.getAttribute('data-tab');
        buttons.forEach((b) => {
          const active = b === btn;
          b.classList.toggle('active', active);
          b.setAttribute('aria-selected', String(active));
        });
        panels.forEach((p) => {
          p.classList.toggle('active', p.getAttribute('data-panel') === target);
        });
      });
    });
  }
}

function formatDateShort(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '—';
  return d.toISOString().slice(0, 10);
}

async function initGitHubStats() {
  const starEl = document.getElementById('gh-stars');
  const forkEl = document.getElementById('gh-forks');
  const licenseEl = document.getElementById('gh-license');
  const updatedEl = document.getElementById('gh-updated');
  const issuesEl = document.getElementById('gh-issues');
  if (!starEl && !forkEl && !licenseEl) return;

  let data = null;
  try {
    const cached = JSON.parse(sessionStorage.getItem(CACHE_KEY) || 'null');
    if (cached && Date.now() - cached.ts < CACHE_TTL_MS && cached.data) {
      data = cached.data;
    }
  } catch {
    data = null;
  }

  if (!data) {
    try {
      const resp = await fetch(REPO_API, {
        headers: { Accept: 'application/vnd.github+json' },
      });
      if (resp.ok) {
        data = await resp.json();
        try {
          sessionStorage.setItem(CACHE_KEY, JSON.stringify({ ts: Date.now(), data }));
        } catch {
          // ignore
        }
      }
    } catch {
      data = null;
    }
  }

  if (data) {
    if (starEl && typeof data.stargazers_count === 'number') {
      starEl.textContent = String(data.stargazers_count);
    }
    if (forkEl && typeof data.forks_count === 'number') {
      forkEl.textContent = String(data.forks_count);
    }
    if (licenseEl && data.license && data.license.spdx_id) {
      licenseEl.textContent = data.license.spdx_id;
    }
    if (updatedEl && data.pushed_at) {
      updatedEl.textContent = formatDateShort(data.pushed_at);
    }
    if (issuesEl && typeof data.open_issues_count === 'number') {
      issuesEl.textContent = String(data.open_issues_count);
    }
  }
}

function initDocsSearch() {
  const input = document.getElementById('docs-search');
  if (!input) return;
  const sidebar = document.getElementById('docs-sidebar') || document.querySelector('.docs-sidebar');
  const tocToggle = document.getElementById('docs-toc-toggle');
  const tocLabel = document.getElementById('docs-toc-label');
  const sections = Array.from(document.querySelectorAll('.doc-section'));
  const links = Array.from(document.querySelectorAll('.sidebar-link'));
  const emptyMsg = document.getElementById('docs-empty');

  const setTocOpen = (open) => {
    if (!sidebar || !tocToggle) return;
    sidebar.classList.toggle('toc-open', open);
    tocToggle.setAttribute('aria-expanded', String(open));
  };

  tocToggle?.addEventListener('click', (e) => {
    e.stopPropagation();
    const isOpen = sidebar?.classList.contains('toc-open') ?? false;
    setTocOpen(!isOpen);
  });

  links.forEach((link) => {
    link.addEventListener('click', () => {
      if (window.matchMedia('(max-width: 1024px)').matches) {
        setTocOpen(false);
      }
      if (tocLabel && link.getAttribute('href')?.startsWith('#')) {
        tocLabel.textContent = link.textContent.trim();
      }
    });
  });

  document.addEventListener('click', (e) => {
    if (sidebar?.classList.contains('toc-open') && !sidebar.contains(e.target)) {
      setTocOpen(false);
    }
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && sidebar?.classList.contains('toc-open')) {
      setTocOpen(false);
    }
  });

  const filterDocs = () => {
    const q = input.value.trim().toLowerCase();
    let visible = 0;
    const matchedIds = new Set();
    for (const sec of sections) {
      const text = (sec.getAttribute('data-keywords') || '') + ' ' + sec.textContent;
      const hit = !q || text.toLowerCase().includes(q);
      sec.classList.toggle('search-dim', !hit);
      if (hit) {
        visible++;
        if (sec.id) matchedIds.add(sec.id);
      }
    }
    for (const link of links) {
      const id = (link.getAttribute('href') || '').replace(/^#/, '');
      link.style.display = !q || matchedIds.has(id) ? '' : 'none';
    }
    if (emptyMsg) {
      emptyMsg.style.display = visible === 0 ? 'block' : 'none';
    }
    if (window.matchMedia('(max-width: 1024px)').matches) {
      if (q) {
        setTocOpen(true);
        if (tocLabel) {
          tocLabel.textContent = `${visible} / ${sections.length}`;
        }
      } else {
        setTocOpen(false);
        if (tocLabel) {
          const active = links.find((l) => l.classList.contains('active'));
          tocLabel.textContent = active ? active.textContent.trim() : t('toc_sections');
        }
      }
    }
  };

  input.addEventListener('input', filterDocs);

  // Active section scroll-spy
  if ('IntersectionObserver' in window) {
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (entry.isIntersecting && entry.target.id) {
            let activeLink = null;
            links.forEach((l) => {
              const isMatch = l.getAttribute('href') === `#${entry.target.id}`;
              l.classList.toggle('active', isMatch);
              if (isMatch) activeLink = l;
            });
            if (activeLink && tocLabel && !input.value.trim()) {
              tocLabel.textContent = activeLink.textContent.trim();
            }
          }
        }
      },
      { rootMargin: '-18% 0px -70% 0px' }
    );
    sections.forEach((s) => observer.observe(s));
  }
}

function initBackToTop() {
  const btn = document.getElementById('back-to-top');
  if (!btn) return;
  const update = () => {
    btn.classList.toggle('visible', window.scrollY > 420);
  };
  window.addEventListener('scroll', update, { passive: true });
  btn.addEventListener('click', () => {
    window.scrollTo({ top: 0, behavior: 'smooth' });
  });
  update();
}

function openPreviewModal(title, docs) {
  const backdrop = document.getElementById('skill-modal');
  const titleEl = document.getElementById('modal-title');
  const tabsEl = document.getElementById('modal-tabs');
  const bodyEl = document.getElementById('modal-body');
  if (!backdrop || !titleEl || !tabsEl || !bodyEl) return;

  titleEl.textContent = title;
  tabsEl.innerHTML = '';

  const showDoc = (doc, activeBtn) => {
    tabsEl.querySelectorAll('.tab-btn').forEach((b) => b.classList.toggle('active', b === activeBtn));
    bodyEl.innerHTML = `<div class="md-preview">${renderMarkdownSafe(doc.content)}</div>`;
    bodyEl.scrollTop = 0;
  };

  docs.forEach((doc, idx) => {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'tab-btn';
    btn.textContent = doc.label;
    btn.addEventListener('click', () => showDoc(doc, btn));
    tabsEl.appendChild(btn);
    if (idx === 0) showDoc(doc, btn);
  });

  backdrop.classList.add('open');
  backdrop.setAttribute('aria-hidden', 'false');
}

function initModal() {
  const backdrop = document.getElementById('skill-modal');
  const closeBtn = document.getElementById('modal-close');
  if (!backdrop) return;
  const close = () => {
    backdrop.classList.remove('open');
    backdrop.setAttribute('aria-hidden', 'true');
  };
  if (closeBtn) closeBtn.addEventListener('click', close);
  backdrop.addEventListener('click', (e) => {
    if (e.target === backdrop) close();
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && backdrop.classList.contains('open')) close();
  });
}

function renderSkillsHub(manifest) {
  const bundleZipLink = document.getElementById('bundle-zip-btn');
  const bundleTgzLink = document.getElementById('bundle-tgz-btn');
  const bundleChecksum = document.getElementById('bundle-checksum');
  const bundleStats = document.getElementById('bundle-stats');
  const grid = document.getElementById('skills-grid');
  const extras = document.getElementById('extras-grid');
  const lang = currentLang();

  if (bundleZipLink && manifest.plugin?.zip) {
    bundleZipLink.href = manifest.plugin.zip.url;
    bundleZipLink.textContent = `${t('download_zip')} (${formatBytes(manifest.plugin.zip.size)})`;
  }
  if (bundleTgzLink && manifest.plugin?.tarGz) {
    bundleTgzLink.href = manifest.plugin.tarGz.url;
    bundleTgzLink.textContent = `${t('download_tgz')} (${formatBytes(manifest.plugin.tarGz.size)})`;
  }
  if (bundleStats && manifest.plugin) {
    bundleStats.textContent = `${manifest.skills.length} ${t('bundle_skills_unit')} · ${manifest.plugin.fileCount} ${t('bundle_files_unit')}`;
  }
  if (bundleChecksum && manifest.plugin?.zip) {
    bundleChecksum.innerHTML =
      `SHA-256 (.zip): <code>${escapeHtml(manifest.plugin.zip.sha256)}</code> · ` +
      `SHA-256 (.tar.gz): <code>${escapeHtml(manifest.plugin.tarGz.sha256)}</code>`;
  }

  if (grid) {
    grid.innerHTML = '';
    for (const skill of manifest.skills || []) {
      const card = document.createElement('article');
      card.className = 'skill-card';
      const displayTitle = lang === 'fr' && skill.titleFr ? skill.titleFr : skill.title;
      const chips = (skill.files || [])
        .map((f) => `<span class="file-chip mono">${escapeHtml(f.path)}</span>`)
        .join('');

      card.innerHTML = `
        <div>
          <div class="skill-card-top">
            <span class="pill pill-emerald">${escapeHtml(skill.category)}</span>
            <span class="pill">${escapeHtml(skill.badge)} · ${escapeHtml(formatBytes(skill.zipSize))}</span>
          </div>
          <h3>${escapeHtml(displayTitle)}</h3>
          <div class="skill-id mono">${escapeHtml(skill.id)}</div>
          <p class="skill-desc">${escapeHtml(skill.description)}</p>
          <div class="file-chips">${chips}</div>
        </div>
        <div>
          <div class="skill-actions">
            <a class="btn btn-primary btn-sm" href="${safeHref(skill.zipUrl)}" download>${escapeHtml(t('download_zip'))}</a>
            <a class="btn btn-secondary btn-sm" href="${safeHref(skill.rawSkillUrl)}" download="${escapeHtml(skill.id)}-SKILL.md">${escapeHtml(t('download_skill_md'))}</a>
            <button type="button" class="btn btn-ghost btn-sm" data-preview-skill="${escapeHtml(skill.id)}">${escapeHtml(t('preview_btn'))}</button>
          </div>
          <div class="checksum-line mono">SHA-256: ${escapeHtml(skill.zipSha256.slice(0, 24))}…</div>
        </div>
      `;

      const previewBtn = card.querySelector('[data-preview-skill]');
      if (previewBtn) {
        previewBtn.addEventListener('click', () => {
          const docs = [{ label: 'SKILL.md', content: skill.markdown }];
          for (const ref of skill.references || []) {
            docs.push({ label: ref.name, content: ref.content });
          }
          openPreviewModal(`${displayTitle} (${skill.id})`, docs);
        });
      }
      grid.appendChild(card);
    }
  }

  if (extras) {
    extras.innerHTML = '';
    if (manifest.rules) {
      const ruleCard = document.createElement('article');
      ruleCard.className = 'card';
      ruleCard.innerHTML = `
        <div class="card-icon cyan">RULE</div>
        <h3>rules/AGENTS.md</h3>
        <p>${escapeHtml(formatBytes(manifest.rules.size))} · ${escapeHtml(t('rules_desc'))}</p>
        <div class="skill-actions" style="margin-top:14px">
          <a class="btn btn-secondary btn-sm" href="${safeHref(manifest.rules.url)}" download="AGENTS.md">Download AGENTS.md</a>
          <button type="button" class="btn btn-ghost btn-sm" id="preview-rules-btn">${escapeHtml(t('preview_btn'))}</button>
        </div>
      `;
      ruleCard.querySelector('#preview-rules-btn')?.addEventListener('click', () => {
        openPreviewModal('Operational Rules (AGENTS.md)', [{ label: 'AGENTS.md', content: manifest.rules.content }]);
      });
      extras.appendChild(ruleCard);
    }

    for (const sc of manifest.scripts || []) {
      const scCard = document.createElement('article');
      scCard.className = 'card';
      scCard.innerHTML = `
        <div class="card-icon">${sc.name.endsWith('.ps1') ? 'PS1' : 'SH'}</div>
        <h3 class="mono">${escapeHtml(sc.name)}</h3>
        <p>${escapeHtml(sc.platform)} · ${escapeHtml(formatBytes(sc.size))} · ${escapeHtml(t('script_desc_suffix'))}</p>
        <div class="skill-actions" style="margin-top:14px">
          <a class="btn btn-secondary btn-sm" href="${safeHref(sc.rawUrl)}" download="${escapeHtml(sc.name)}">Download ${escapeHtml(sc.name)}</a>
        </div>
        <div class="checksum-line mono">SHA-256: ${escapeHtml(sc.sha256.slice(0, 24))}…</div>
      `;
      extras.appendChild(scCard);
    }
  }
}

async function initSkillsHub() {
  const grid = document.getElementById('skills-grid');
  if (!grid) return;
  try {
    const resp = await fetch('./skills-manifest.json');
    if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
    const manifest = await resp.json();
    window.__shinkenManifest = manifest;
    renderSkillsHub(manifest);
  } catch (err) {
    console.warn('Could not load skills-manifest.json:', err);
  }
}

function init() {
  applyTheme(getStored('shinken_site_theme', 'dark'));
  applyLang(currentLang());

  document.getElementById('theme-toggle')?.addEventListener('click', () => {
    const next = document.documentElement.getAttribute('data-theme') === 'light' ? 'dark' : 'light';
    setStored('shinken_site_theme', next);
    applyTheme(next);
  });

  document.getElementById('lang-toggle')?.addEventListener('click', () => {
    const next = currentLang() === 'fr' ? 'en' : 'fr';
    setStored('shinken_site_lang', next);
    applyLang(next);
  });

  const menuBtn = document.getElementById('mobile-menu-btn');
  const navLinks = document.getElementById('nav-links');
  const closeNav = () => {
    navLinks?.classList.remove('open');
    menuBtn?.setAttribute('aria-expanded', 'false');
  };
  menuBtn?.addEventListener('click', (e) => {
    e.stopPropagation();
    const open = navLinks?.classList.toggle('open') ?? false;
    menuBtn.setAttribute('aria-expanded', String(open));
  });
  navLinks?.querySelectorAll('a').forEach((a) => a.addEventListener('click', closeNav));
  document.addEventListener('click', (e) => {
    if (navLinks?.classList.contains('open') && !navLinks.contains(e.target) && !menuBtn?.contains(e.target)) {
      closeNav();
    }
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeNav();
  });

  initCopyButtons();
  initTabs();
  initModal();
  initGitHubStats();
  initDocsSearch();
  initBackToTop();
  initSkillsHub();
}

document.addEventListener('DOMContentLoaded', init);
