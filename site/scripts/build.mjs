// SPDX-License-Identifier: AGPL-3.0-or-later
// Builds the site, in English and in French, and the skill archives, without any dependency.
//
//   src/layout.html, src/*.html   templates: {{key}} is a text of src/i18n/<lang>.json, {{{name}}} raw HTML
//   ../docs/<lang>/*.md           the documentation
//   ../.agents/plugins/fushinban the skills
//
// The build fails when a text, a page, a link, an image, a diagram or an anchor is missing, or when the
// two languages do not have the same headings, code blocks, inline codes, media, callouts or links.

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  buildTarGz,
  buildZip,
  isExecutableEntry,
  sha256Hex,
  verifyTarGzBuffer,
  verifyZipBuffer,
} from './archives.mjs';
import { renderDiagram } from './diagrams.mjs';
import { escapeHtml, renderInline, renderMarkdown, slugify } from './markdown.mjs';
import { checkReferences } from './references.mjs';

const SITE_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const SRC_DIR = path.join(SITE_DIR, 'src');
const DIST_DIR = path.join(SITE_DIR, 'dist');
const DOWNLOADS_DIR = path.join(DIST_DIR, 'downloads');
const RAW_DIR = path.join(DOWNLOADS_DIR, 'raw');
const REPO_ROOT = path.resolve(SITE_DIR, '..');
const DOCS_DIR = path.join(REPO_ROOT, 'docs');
const PLUGIN_ROOT = path.join(REPO_ROOT, '.agents', 'plugins', 'fushinban');
const OPENAPI_PATH = path.join(REPO_ROOT, 'api', 'openapi.yaml');
const CHART_PATH = path.join(REPO_ROOT, 'deploy', 'helm', 'fushinban', 'Chart.yaml');
const REPO_URL = 'https://github.com/cepalle/fushinban';
const PAGES_URL = 'https://cepalle.github.io/fushinban/';

const LANGS = ['en', 'fr'];
const HOME = { en: '', fr: 'fr/' };

// The menu of the documentation. Every page of docs/ is in it.
const DOCS_MENU = [
  ['', ['index']],
  ['docs_group_start', ['install', 'migration', 'compatibility']],
  ['docs_group_use', ['console', 'dashboards', 'playbooks', 'configuration', 'checks', 'extend', 'integrations']],
  ['docs_group_run', ['high-availability', 'scaling', 'storage', 'security']],
  ['docs_group_reference', ['reference']],
];
const DOCS_ORDER = DOCS_MENU.flatMap(([, pages]) => pages);

// Anchors of the former single page, docs.html, that other sites and the systemd units may still use.
const FORMER_ANCHORS = {
  'getting-started': './install.md',
  'docker-compose': './install.md#docker-compose',
  cluster: './install.md#cluster-on-one-machine',
  binaries: './install.md#binaries',
  kubernetes: './install.md#kubernetes',
  'ha-architecture': './high-availability.md',
  outages: './high-availability.md#when-something-stops',
  storage: './storage.md',
  performance: './scaling.md',
  'config-migration': './migration.md',
  'compatibility-matrix': './compatibility.md',
  'convert-and-import': './migration.md#the-steps',
  'probes-packs': './checks.md',
  'cloud-checks': './checks.md#cloud',
  'database-checks': './checks.md#databases',
  thresholds: './checks.md#thresholds',
  'security-protocols': './security.md',
  'api-cli-env': './reference.md',
  commands: './reference.md#commands',
  variables: './reference.md#variables',
};

function walkFilesSorted(rootDir, baseDir = rootDir) {
  const results = [];
  if (!fs.existsSync(rootDir)) return results;
  for (const item of fs.readdirSync(rootDir, { withFileTypes: true })) {
    const abs = path.join(rootDir, item.name);
    if (item.isDirectory()) {
      results.push(...walkFilesSorted(abs, baseDir));
    } else if (item.isFile()) {
      const rel = path.relative(baseDir, abs).replaceAll('\\', '/');
      results.push({ abs, rel });
    }
  }
  results.sort((a, b) => a.rel.localeCompare(b.rel));
  return results;
}

function readReleaseVersion() {
  if (!fs.existsSync(CHART_PATH)) return 'v1.0.0-beta.x';
  const match = fs.readFileSync(CHART_PATH, 'utf8').match(/^appVersion:\s*["']?([^"'\r\n]+)["']?/m);
  return match ? `v${match[1].replace(/^v/, '')}` : 'v1.0.0-beta.x';
}

/**
 * Parse simple YAML frontmatter (`name`, `description` including folded `>-` blocks).
 */
function parseFrontmatter(markdown) {
  const match = markdown.match(/^---\r?\n([\s\S]*?)\r?\n---\r?\n?([\s\S]*)$/);
  if (!match) {
    return { name: '', description: '', body: markdown };
  }
  const yamlBlock = match[1];
  const body = match[2].trimStart();
  const lines = yamlBlock.split(/\r?\n/);
  const data = {};
  let currentKey = null;
  let currentStyle = 'folded';
  let folded = [];

  const flush = () => {
    if (currentKey) {
      data[currentKey] =
        currentStyle === 'literal'
          ? folded.join('\n').trim()
          : folded.join(' ').replace(/\s+/g, ' ').trim();
      currentKey = null;
      currentStyle = 'folded';
      folded = [];
    }
  };

  for (const raw of lines) {
    const kv = raw.match(/^([a-zA-Z0-9_-]+):\s*(.*)$/);
    if (kv && !raw.startsWith(' ')) {
      flush();
      const key = kv[1];
      const val = kv[2].trim();
      if (val === '>-' || val === '>' || val === '|-' || val === '|') {
        currentKey = key;
        currentStyle = val.startsWith('|') ? 'literal' : 'folded';
        folded = [];
      } else {
        data[key] = val.replace(/^["']|["']$/g, '');
      }
    } else if (currentKey && raw.trim() !== '') {
      folded.push(raw.trim());
    }
  }
  flush();

  return {
    name: data.name || '',
    description: data.description || '',
    body,
  };
}

function writeFileEnsure(targetPath, data) {
  fs.mkdirSync(path.dirname(targetPath), { recursive: true });
  fs.writeFileSync(targetPath, data);
}

function copyDirRecursive(src, dst) {
  fs.mkdirSync(dst, { recursive: true });
  for (const entry of fs.readdirSync(src, { withFileTypes: true })) {
    const s = path.join(src, entry.name);
    const d = path.join(dst, entry.name);
    if (entry.isDirectory()) {
      copyDirRecursive(s, d);
    } else if (entry.isFile()) {
      fs.copyFileSync(s, d);
    }
  }
}

function formatBytes(bytes, lang) {
  const [value, unit] = bytes < 1024 * 1024 ? [bytes / 1024, 'KB'] : [bytes / (1024 * 1024), 'MB'];
  const number = value.toFixed(1);
  return lang === 'fr' ? `${number.replace('.', ',')} ${unit === 'KB' ? 'Ko' : 'Mo'}` : `${number} ${unit}`;
}

/** Build the archives and the raw files, and describe them. */
function buildSkills() {
  const pluginEntries = walkFilesSorted(PLUGIN_ROOT).map((f) => ({
    name: `fushinban/${f.rel}`,
    data: fs.readFileSync(f.abs),
    executable: isExecutableEntry(f.rel),
  }));
  const publish = (relative, data) => {
    writeFileEnsure(path.join(DOWNLOADS_DIR, relative), data);
    return { url: `./downloads/${relative}`, size: data.length, sha256: sha256Hex(data) };
  };

  const zip = buildZip(pluginEntries);
  verifyZipBuffer(zip, 'fushinban-agent-plugin.zip', pluginEntries.length);
  const tarGz = buildTarGz(pluginEntries);
  verifyTarGzBuffer(tarGz, 'fushinban-agent-plugin.tar.gz');

  const scripts = [];
  const skillsDir = path.join(PLUGIN_ROOT, 'skills');
  const names = fs.readdirSync(skillsDir, { withFileTypes: true }).filter((d) => d.isDirectory());
  const skills = names
    .map((d) => d.name)
    .sort()
    .map((id) => {
      const entries = walkFilesSorted(path.join(skillsDir, id)).map((f) => ({
        name: `${id}/${f.rel}`,
        data: fs.readFileSync(f.abs),
        executable: isExecutableEntry(f.rel),
      }));
      const files = entries.map((entry) => {
        const file = { path: entry.name.slice(id.length + 1), ...publish(`raw/${entry.name}`, entry.data) };
        if (file.path.startsWith('scripts/')) scripts.push({ name: path.basename(file.path), skill: id, ...file });
        return file;
      });
      const archive = buildZip(entries);
      verifyZipBuffer(archive, id, entries.length);
      const { name, description } = parseFrontmatter(fs.readFileSync(path.join(skillsDir, id, 'SKILL.md'), 'utf8'));
      if (name !== id || !description) throw new Error(`${id}/SKILL.md must have its name and a description`);
      return { id, description, zip: publish(`skill-${id}.zip`, archive), files };
    });

  const manifest = {
    repoUrl: REPO_URL,
    pagesUrl: PAGES_URL,
    plugin: {
      name: 'fushinban',
      fileCount: pluginEntries.length,
      zip: publish('fushinban-agent-plugin.zip', zip),
      tarGz: publish('fushinban-agent-plugin.tar.gz', tarGz),
      pluginJson: publish('raw/plugin.json', fs.readFileSync(path.join(PLUGIN_ROOT, 'plugin.json'))),
    },
    rules: { name: 'AGENTS.md', ...publish('raw/AGENTS.md', fs.readFileSync(path.join(PLUGIN_ROOT, 'rules', 'AGENTS.md'))) },
    openApi: publish('raw/openapi.yaml', fs.readFileSync(OPENAPI_PATH)),
    scripts,
    skills,
  };
  writeFileEnsure(path.join(DIST_DIR, 'skills-manifest.json'), `${JSON.stringify(manifest, null, 2)}\n`);
  return manifest;
}

function loadTexts() {
  const texts = Object.fromEntries(
    LANGS.map((lang) => [lang, JSON.parse(fs.readFileSync(path.join(SRC_DIR, 'i18n', `${lang}.json`), 'utf8'))])
  );
  for (const lang of LANGS) {
    const missing = Object.keys(texts.en).concat(Object.keys(texts.fr)).filter((key) => !texts[lang][key]);
    if (missing.length) throw new Error(`i18n/${lang}.json lacks: ${missing.join(', ')}`);
  }
  return texts;
}

/** The address, from the root of the site, of a link written in docs/<lang>. */
function docPath(lang, url) {
  if (url.startsWith(PAGES_URL)) return url.slice(PAGES_URL.length);
  const [, page, anchor = ''] = url.match(/^\.\/([a-z-]+)\.md(#.+)?$/) ?? [];
  if (!page) {
    if (/^(https:\/\/|#)/.test(url)) return null;
    throw new Error(`docs/${lang}: unsupported link ${url}`);
  }
  return `${HOME[lang]}docs/${page === 'index' ? '' : `${page}/`}${anchor}`;
}

const linkFrom = (lang, root) => (url) => {
  const target = docPath(lang, url);
  return target === null ? url : `${root}${target}`;
};

function codeBlock(html, language) {
  const text = /^(bash|ini|yaml|cfg)$/.test(language)
    ? html.replace(/(^|\s)(# .*)$/gm, '$1<span class="tok-comment">$2</span>')
    : html;
  return `<div class="code-wrap"><pre><code>${text}</code></pre></div>`;
}

/** Render a dark/light-themed screenshot (`console:<name>` or `themed:<path>`), checking both files exist. */
function renderThemedImage(root) {
  return ({ alt, src, caption }) => {
    let baseRel;
    if (src.startsWith('console:')) {
      const name = src.slice('console:'.length);
      if (!/^[a-z0-9-]+$/.test(name)) throw new Error(`invalid console image name: ${src}`);
      baseRel = `assets/console/${name}`;
    } else if (src.startsWith('themed:')) {
      baseRel = src.slice('themed:'.length).replace(/^\/+/, '');
      if (!/^[a-zA-Z0-9/_-]+$/.test(baseRel) || baseRel.includes('..')) {
        throw new Error(`invalid themed image path: ${src}`);
      }
    } else {
      throw new Error(`unsupported image source "${src}": use console:<name> or themed:<asset-base>`);
    }
    const darkRel = `${baseRel}-dark.webp`;
    const lightRel = `${baseRel}-light.webp`;
    for (const rel of [darkRel, lightRel]) {
      const abs = path.join(SRC_DIR, rel);
      if (!fs.existsSync(abs)) {
        throw new Error(`missing themed screenshot asset: site/src/${rel}`);
      }
    }
    return (
      `<figure class="doc-shot docs-figure">` +
      `<picture class="only-dark"><img src="${root}${darkRel}" width="1600" height="900" loading="lazy" alt="${escapeHtml(alt)}" /></picture>` +
      `<picture class="only-light"><img src="${root}${lightRel}" width="1600" height="900" loading="lazy" alt="${escapeHtml(alt)}" /></picture>` +
      `<figcaption>${escapeHtml(caption)}</figcaption>` +
      `</figure>`
    );
  };
}

function loadDocs(texts, usedKeys) {
  const docs = {};
  for (const lang of LANGS) {
    const dir = path.join(DOCS_DIR, lang);
    const found = fs.readdirSync(dir).map((file) => file.replace(/\.md$/, ''));
    const wrong = found.filter((page) => !DOCS_ORDER.includes(page)).concat(DOCS_ORDER.filter((page) => !found.includes(page)));
    if (wrong.length) throw new Error(`docs/${lang} and DOCS_MENU differ: ${wrong.join(', ')}`);
    const t = texts[lang];
    ['callout_note', 'callout_tip', 'callout_warning', 'callout_caution', 'docs_copy_heading'].forEach((k) => usedKeys.add(k));
    docs[lang] = {};
    for (const page of DOCS_ORDER) {
      try {
        const root = '../'.repeat(HOME[lang].split('/').length - 1 + (page === 'index' ? 1 : 2));
        docs[lang][page] = renderMarkdown(fs.readFileSync(path.join(dir, `${page}.md`), 'utf8'), {
          link: linkFrom(lang, root),
          code: codeBlock,
          image: renderThemedImage(root),
          diagram: (name) => renderDiagram(name, lang),
          calloutTitle: (type) => t[`callout_${type}`],
          headingAnchorLabel: (text) => t.docs_copy_heading.replace('{title}', text),
        });
      } catch (err) {
        throw new Error(`docs/${lang}/${page}.md: ${err.message}`, { cause: err });
      }
    }
  }
  return docs;
}

/** The facts of a page are in its codes, media, callouts, tables and structure: they must match in both languages. */
function checkTranslations(docs) {
  const errors = [];
  const facts = {
    'heading levels': (page) => page.headings.map((h) => h.level),
    'code blocks': (page) => page.blocks.map((b) => b.text.replace(/(^|\s)#( .*)?$/gm, '').trim()),
    'inline codes': (page) => [...page.codes].sort(),
    media: (page) => page.media,
    callouts: (page) => page.callouts,
    links: (page) => page.links.map((url) => url.replace(/#.*/, '').replace('/fr/', '/')).sort(),
  };
  for (const name of DOCS_ORDER) {
    for (const [label, read] of Object.entries(facts)) {
      const [en, fr] = LANGS.map((lang) => read(docs[lang][name]));
      const only = (a, b) => {
        const rest = [...b];
        return a.filter((x) => (rest.includes(x) ? (rest.splice(rest.indexOf(x), 1), false) : true));
      };
      if (JSON.stringify(en) !== JSON.stringify(fr)) {
        errors.push(`${name}.md: ${label} differ. English only: ${JSON.stringify(only(en, fr))}. French only: ${JSON.stringify(only(fr, en))}`);
      }
    }
  }
  if (errors.length) throw new Error(`docs/en and docs/fr differ:\n${errors.join('\n')}`);
}

/** Enforce unified EN/FR glossary and exact Web Console UI labels across docs/. */
function checkGlossary() {
  const errors = [];
  const readDoc = (lang, name) => fs.readFileSync(path.join(DOCS_DIR, lang, `${name}.md`), 'utf8');
  for (const name of DOCS_ORDER) {
    const frText = readDoc('fr', name);
    if (/\broyaumes?\b/i.test(frText)) {
      errors.push(`docs/fr/${name}.md: use "realm" instead of "royaume" (matches web/src/i18n/fr.ts vocabulary)`);
    }
    if (frText.includes('*Ce qu\'il faut montrer*') || frText.includes('*Ce qu’il faut montrer*')) {
      errors.push(`docs/fr/${name}.md: refer to visible filter pills (*Tout* / *En problème* / *À traiter*) instead of aria-label`);
    }
    const enText = readDoc('en', name);
    if (enText.includes('*What to show*')) {
      errors.push(`docs/en/${name}.md: refer to visible filter pills (*Everything* / *With problems* / *To handle*) instead of aria-label`);
    }
  }
  if (readDoc('en', 'security').includes('**Users**')) {
    errors.push('docs/en/security.md: use *Users & RBAC* instead of **Users**');
  }
  if (readDoc('fr', 'security').includes('**Utilisateurs**')) {
    errors.push('docs/fr/security.md: use *Utilisateurs et droits* instead of **Utilisateurs**');
  }
  if (readDoc('en', 'high-availability').includes('*Topology*')) {
    errors.push('docs/en/high-availability.md: use *Topology & Graph* instead of *Topology*');
  }
  if (errors.length) throw new Error(`glossary / UI label drift:\n${errors.join('\n')}`);
}

/** Every relative link of a skill leads to a file of this skill, and to a heading that exists. */
function checkSkillLinks() {
  const errors = [];
  const anchors = (file) => fs.readFileSync(file, 'utf8').split('\n').flatMap((l) => l.match(/^#{1,4} (.+)$/)?.[1] ?? []).map(slugify);
  for (const { abs, rel } of walkFilesSorted(PLUGIN_ROOT).filter((f) => f.rel.endsWith('.md'))) {
    for (const [, url] of fs.readFileSync(abs, 'utf8').matchAll(/\]\((\.\/[^)]+|#[^)]+)\)/g)) {
      const [target, anchor] = url.split('#');
      const file = target ? path.resolve(path.dirname(abs), target) : abs;
      if (!fs.existsSync(file)) errors.push(`${rel}: ${url} leads nowhere`);
      else if (anchor && !anchors(file).includes(anchor)) errors.push(`${rel}: ${url} has no such anchor`);
    }
  }
  if (errors.length) throw new Error(`broken links in the skills:\n${errors.join('\n')}`);
}

function main() {
  fs.rmSync(DIST_DIR, { recursive: true, force: true });
  fs.mkdirSync(RAW_DIR, { recursive: true });
  copyDirRecursive(path.join(SRC_DIR, 'assets'), path.join(DIST_DIR, 'assets'));
  writeFileEnsure(path.join(DIST_DIR, '.nojekyll'), '');

  const usedKeys = new Set();
  const texts = loadTexts();
  const docs = loadDocs(texts, usedKeys);
  checkTranslations(docs);
  checkGlossary();
  checkReferences();
  checkSkillLinks();
  const manifest = buildSkills();
  const releaseVersion = readReleaseVersion();

  const templates = Object.fromEntries(
    ['layout', 'home', 'docs', 'skills', '404'].map((name) => [name, fs.readFileSync(path.join(SRC_DIR, `${name}.html`), 'utf8')])
  );
  const fill = (template, lang, values) => {
    const text = (key, language) => {
      if (!(key in texts[language])) throw new Error(`missing text "${key}"`);
      usedKeys.add(key);
      return texts[language][key];
    };
    return template
      .replace(/="\{\{([\w-]+)\}\}"/g, (_, key) => `="${escapeHtml(text(key, lang))}"`)
      .replace(/\{\{\{([\w-]+)\}\}\}/g, (_, name) => {
        if (!(name in values)) throw new Error(`missing value "${name}"`);
        return values[name];
      })
      .replace(/\{\{(?:(fr):)?([\w-]+)\}\}/g, (_, language, key) =>
        renderInline(text(key, language ?? lang), linkFrom(language ?? lang, values.root))
      );
  };

  /** Write one page. `address` is its path without the language, such as "docs/install/". */
  const writePage = (template, lang, address, { title, description, menu, file, root, anchorMap = {}, ...values }) => {
    const other = LANGS.find((l) => l !== lang);
    const full = `${HOME[lang]}${address}`;
    const up = root ?? ('../'.repeat(full.split('/').length - 1) || './');
    const url = (l) => `${PAGES_URL}${HOME[l]}${address}`;
    const common = { root: up, home: `${up}${HOME[lang]}` };
    const script = Object.fromEntries(Object.entries(texts[lang]).filter(([key]) => key.startsWith('js_')));
    Object.keys(script).forEach((key) => usedKeys.add(key));
    const meta = file
      ? '<meta name="robots" content="noindex" />'
      : [
          `<meta name="description" content="${escapeHtml(description)}" />`,
          `<link rel="canonical" href="${url(lang)}" />`,
          ...LANGS.map((l) => `<link rel="alternate" hreflang="${l}" href="${url(l)}" />`),
          `<link rel="alternate" hreflang="x-default" href="${url('en')}" />`,
          `<meta property="og:title" content="${escapeHtml(title)}" />`,
          `<meta property="og:description" content="${escapeHtml(description)}" />`,
          '<meta property="og:type" content="website" />',
          `<meta property="og:url" content="${url(lang)}" />`,
        ].join('\n    ');
    const current = (name) => (menu === name ? ` aria-current="${address === `${name}/` || !address ? 'page' : 'true'}"` : '');
    const body = fill(templates[template], lang, { ...common, ...values });
    const html = fill(templates.layout, lang, {
      ...common,
      lang,
      other,
      other_url: `${up}${HOME[other]}${address}`,
      title: escapeHtml(title),
      meta,
      current_home: current('home'),
      current_docs: current('docs'),
      current_skills: current('skills'),
      search_index: `${common.home}docs/search.json`,
      search_docs: `${common.home}docs/`,
      anchor_map: JSON.stringify(anchorMap).replaceAll('<', '\\u003c'),
      texts: JSON.stringify(script).replaceAll('<', '\\u003c'),
      body: body.trimEnd(),
    });
    writeFileEnsure(path.join(DIST_DIR, file ?? `${full}index.html`), html);
  };

  for (const lang of LANGS) {
    const otherLang = LANGS.find((l) => l !== lang);
    const t = texts[lang];
    ['home_title', 'home_description', 'skills_title', 'skills_description'].forEach((key) => usedKeys.add(key));
    writePage('home', lang, '', { title: t.home_title, description: t.home_description, menu: 'home' });

    // Documentation
    const search = [];
    DOCS_ORDER.forEach((name, position) => {
      const page = docs[lang][name];
      const otherPage = docs[otherLang][name];
      const address = name === 'index' ? 'docs/' : `docs/${name}/`;
      const up = name === 'index' ? './' : '../';
      const href = (other) => (other === 'index' ? up : `${up}${other}/`);
      const anchorMap = Object.fromEntries(
        page.headings
          .map((h, idx) => [h.id, otherPage.headings[idx]?.id])
          .filter(([from, to]) => from && to && from !== to)
      );
      const nav = DOCS_MENU.map(([group, pages]) => {
        if (group) usedKeys.add(group);
        const items = pages.map((other) => {
          const here = other === name;
          const inside = here
            ? page.headings.filter((h) => h.level === 2).map((h) => `<li><a class="sidebar-sub" href="#${h.id}">${escapeHtml(h.text)}</a></li>`)
            : [];
          return (
            `<li><a class="sidebar-link" href="${href(other)}"${here ? ' aria-current="page"' : ''}>${escapeHtml(docs[lang][other].title)}</a>` +
            `${inside.length ? `<ul>${inside.join('')}</ul>` : ''}</li>`
          );
        });
        const id = `menu-${group || 'top'}`;
        return `${group ? `<p class="sidebar-group" id="${id}">${escapeHtml(t[group])}</p>` : ''}<ul${group ? ` aria-labelledby="${id}"` : ''}>${items.join('')}</ul>`;
      }).join('\n');
      const tocItems = page.headings
        .filter((h) => h.level === 2 || h.level === 3)
        .map((h) => `<li class="toc-l${h.level}"><a class="toc-link" href="#${h.id}">${escapeHtml(h.text)}</a></li>`)
        .join('\n');
      const pager = [
        ['docs_previous', DOCS_ORDER[position - 1], 'prev'],
        ['docs_next', DOCS_ORDER[position + 1], 'next'],
      ]
        .filter(([, other]) => other)
        .map(([key, other, rel]) => {
          usedKeys.add(key);
          return `<a class="pager-${rel}" rel="${rel}" href="${href(other)}"><span>${escapeHtml(t[key])}</span> ${escapeHtml(docs[lang][other].title)}</a>`;
        })
        .join('\n');
      writePage('docs', lang, address, {
        title: name === 'index' ? `${page.title} — Fushinban` : `${page.title} — Fushinban documentation`,
        description: page.description,
        menu: 'docs',
        page_id: name,
        nav,
        toc: tocItems,
        anchorMap,
        heading: escapeHtml(page.title),
        content: page.html,
        edit_url: `${REPO_URL}/edit/main/docs/${lang}/${name}.md`,
        pager,
      });
      for (const section of page.sections) {
        search.push({
          page: page.title,
          title: section.title,
          url: `${name === 'index' ? '' : `${name}/`}${section.id ? `#${section.id}` : ''}`,
          text: section.text.join(' · '),
        });
      }
    });
    writeFileEnsure(path.join(DIST_DIR, `${HOME[lang]}docs/search.json`), JSON.stringify(search));

    // Skills
    const up = lang === 'en' ? '../' : '../../';
    const row = ({ title, id, size, text, links, sha256 }) => {
      const heading = id ? `<h3>${escapeHtml(title)}</h3>\n    <p class="mono">${id}</p>` : `<h3 class="mono">${escapeHtml(title)}</h3>`;
      return `<article class="row">
  <div>
    ${heading}
    <p class="meta">${formatBytes(size, lang)}</p>
  </div>
  <div>
    <p>${escapeHtml(text)}</p>
    <div class="actions">
      ${links.map(([label, href, download]) => `<a class="btn btn-sm" href="${href}"${download ? ' download' : ''} aria-label="${escapeHtml(`${label} — ${title}`)}">${escapeHtml(label)}</a>`).join('\n      ')}
    </div>
    <p class="checksum-line mono">SHA-256 ${sha256}</p>
  </div>
</article>`;
    };
    const say = (key) => {
      if (!t[key]) throw new Error(`missing text "${key}"`);
      usedKeys.add(key);
      return t[key];
    };
    const site = (url) => `${up}${url.slice(2)}`;
    writePage('skills', lang, 'skills/', {
      title: t.skills_title,
      description: t.skills_description,
      menu: 'skills',
      version: escapeHtml(releaseVersion),
      zip_size: formatBytes(manifest.plugin.zip.size, lang),
      tgz_size: formatBytes(manifest.plugin.tarGz.size, lang),
      zip_sha: manifest.plugin.zip.sha256,
      tgz_sha: manifest.plugin.tarGz.sha256,
      skills: manifest.skills
        .map((skill) =>
          row({
            title: say(`skill_${skill.id}_t`),
            id: skill.id,
            size: skill.zip.size,
            text: say(`skill_${skill.id}_p`),
            links: [
              [say('download_zip'), site(skill.zip.url), true],
              [say('skill_read'), `${REPO_URL}/blob/main/.agents/plugins/fushinban/skills/${skill.id}/SKILL.md`],
            ],
            sha256: skill.zip.sha256,
          })
        )
        .join('\n'),
      extras: [{ ...manifest.rules, text: say('extras_rules') }]
        .concat(manifest.scripts.map((s) => ({ ...s, text: say(s.name.endsWith('.ps1') ? 'extras_script_ps1' : 'extras_script_sh') })))
        .map((file) => row({ title: file.name, size: file.size, text: file.text, links: [[say('download_file'), site(file.url), true]], sha256: file.sha256 }))
        .join('\n'),
    });
  }

  // GitHub Pages serves this page at any address: its links start from the domain.
  writePage('404', 'en', '', { title: `${texts.en.nf_title} — Fushinban`, file: '404.html', root: new URL(PAGES_URL).pathname });

  // Former addresses
  const redirect = (file, target, anchors = {}) => {
    const map = JSON.stringify(Object.fromEntries(Object.entries(anchors).map(([from, url]) => [`#${from}`, docPath('en', url)])));
    writeFileEnsure(
      path.join(DIST_DIR, file),
      `<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8" />
    <title>Fushinban</title>
    <link rel="canonical" href="${PAGES_URL}${target}" />
    <script>
      location.replace('./' + (${map}[location.hash] || '${target}'));
    </script>
    <meta http-equiv="refresh" content="0; url=./${target}" />
  </head>
  <body>
    <p>This page is now <a href="./${target}">here</a>.</p>
${Object.values(anchors).map((url) => `    <a hidden href="./${docPath('en', url)}"></a>`).join('\n')}
  </body>
</html>
`
    );
  };
  redirect('docs.html', 'docs/', FORMER_ANCHORS);
  redirect('skills.html', 'skills/');

  const pages = LANGS.flatMap((lang) => ['', ...DOCS_ORDER.map((p) => (p === 'index' ? 'docs/' : `docs/${p}/`)), 'skills/'].map((p) => `${PAGES_URL}${HOME[lang]}${p}`));
  writeFileEnsure(
    path.join(DIST_DIR, 'sitemap.xml'),
    `<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n${pages.map((p) => `  <url><loc>${p}</loc></url>`).join('\n')}\n</urlset>\n`
  );

  const unused = Object.keys(texts.en).filter((key) => !usedKeys.has(key));
  if (unused.length) throw new Error(`texts that no page uses: ${unused.join(', ')}`);
  checkLinks();

  console.log(
    `Built site/dist: ${pages.length} pages in ${LANGS.length} languages, ${manifest.skills.length} skills, ${manifest.plugin.fileCount} plugin files`
  );
}

/** Every local link of every page leads to a file, and to an anchor that exists. */
function checkLinks() {
  const htmlFiles = walkFilesSorted(DIST_DIR).filter((f) => f.rel.endsWith('.html'));
  const read = (file) => fs.readFileSync(file, 'utf8');
  const ids = new Map(htmlFiles.map((f) => [f.abs, new Set([...read(f.abs).matchAll(/ id="([^"]+)"/g)].map((m) => m[1]))]));
  const errors = [];
  for (const { abs, rel } of htmlFiles) {
    for (const [, raw] of read(abs).matchAll(/ (?:href|src|data-index)="([^"]*)"/g)) {
      let url = raw.replaceAll('&amp;', '&');
      if (url.startsWith(PAGES_URL)) url = new URL(url).pathname + new URL(url).hash;
      if (/^https?:/.test(url)) continue;
      const base = new URL(PAGES_URL).pathname;
      const [target, anchor] = url.split('#');
      let file = abs;
      if (target.startsWith('/')) {
        file = path.join(DIST_DIR, target.startsWith(base) ? target.slice(base.length) : `outside${target}`);
      } else if (target) {
        file = path.resolve(path.dirname(abs), target);
      }
      if (target && (target.endsWith('/') || target === '.')) file = path.join(file, 'index.html');
      if (!fs.existsSync(file) || !fs.statSync(file).isFile()) {
        errors.push(`${rel}: ${raw} leads nowhere`);
      } else if (anchor && !ids.get(file)?.has(decodeURIComponent(anchor))) {
        errors.push(`${rel}: ${raw} has no such anchor`);
      }
    }
  }
  if (errors.length) throw new Error(`broken links:\n${[...new Set(errors)].join('\n')}`);
}

main();
