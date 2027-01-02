// Fushinban site (no dependencies). Every page can be read without this file:
// it adds the theme button, tabs with scroll-fade hints, accessible screenshot lightbox,
// copy buttons, outage board, site-wide Ctrl+K search, heading copy-links, scrollspy TOC,
// EN/FR hash preservation, and reference variable filtering.

const TEXT = JSON.parse(document.getElementById('texts').textContent);
const t = (key) => TEXT[`js_${key}`];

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

function isTypingTarget(el) {
  if (!el || !(el instanceof HTMLElement)) return false;
  if (el.isContentEditable) return true;
  return /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName);
}

function safeDecodeHash(hash) {
  if (!hash) return '';
  const raw = hash.startsWith('#') ? hash.slice(1) : hash;
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

const FOCUSABLE_SELECTOR =
  'a[href]:not([tabindex="-1"]), button:not([disabled]):not([tabindex="-1"]), input:not([disabled]):not([tabindex="-1"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

function syncBodyModalLock() {
  const searchOpen = document.getElementById('site-search-modal')?.hidden === false;
  const lightboxOpen = document.getElementById('site-lightbox')?.hidden === false;
  document.body.classList.toggle('modal-open', searchOpen || lightboxOpen);
}

function trapFocus(container, e, fallbackEl) {
  const focusables = [...container.querySelectorAll(FOCUSABLE_SELECTOR)].filter(
    (el) => el instanceof HTMLElement && el.offsetParent !== null
  );
  if (!focusables.length) {
    e.preventDefault();
    fallbackEl?.focus();
    return;
  }
  const first = focusables[0];
  const last = focusables[focusables.length - 1];
  if (e.shiftKey) {
    if (document.activeElement === first || !container.contains(document.activeElement)) {
      e.preventDefault();
      last.focus();
    }
  } else if (document.activeElement === last || !container.contains(document.activeElement)) {
    e.preventDefault();
    first.focus();
  }
}

function initTheme() {
  const button = document.getElementById('theme-toggle');
  const root = document.documentElement;
  const label = () => button.setAttribute('aria-label', t(root.dataset.theme === 'light' ? 'theme_to_dark' : 'theme_to_light'));
  button.addEventListener('click', () => {
    root.dataset.theme = root.dataset.theme === 'light' ? 'dark' : 'light';
    try {
      localStorage.setItem('fushinban_site_theme', root.dataset.theme);
    } catch {
      // Storage refused: the choice lasts as long as the page.
    }
    label();
    document.dispatchEvent(new CustomEvent('fushinban:theme-change'));
  });
  label();
}

/** A button that opens and closes a block. Escape and a click elsewhere close it. */
function initDisclosure(button, block, className) {
  if (!button || !block) return;
  const setOpen = (open) => {
    block.classList.toggle(className, open);
    button.setAttribute('aria-expanded', String(open));
  };
  const isOpen = () => button.getAttribute('aria-expanded') === 'true';
  button.addEventListener('click', () => setOpen(!isOpen()));
  block.addEventListener('click', (e) => {
    if (e.target.closest('a')) setOpen(false);
  });
  document.addEventListener('click', (e) => {
    if (isOpen() && !button.contains(e.target) && !block.contains(e.target)) setOpen(false);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || !isOpen()) return;
    setOpen(false);
    button.focus();
  });
}

function initTabs() {
  const reducedMotion = () => matchMedia('(prefers-reduced-motion: reduce)').matches;
  for (const group of document.querySelectorAll('[data-tabs]')) {
    const list = group.querySelector('.tabs');
    if (!list) continue;
    const wrap = list.closest('.tabs-wrap');
    const tabs = [...list.querySelectorAll('.tab-btn')];
    if (!tabs.length) continue;
    const panelOf = (tab) => document.getElementById(tab.dataset.tab);

    const updateScrollHints = () => {
      if (!wrap) return;
      const maxScroll = list.scrollWidth - list.clientWidth;
      wrap.classList.toggle('has-scroll-left', maxScroll > 2 && list.scrollLeft > 4);
      wrap.classList.toggle('has-scroll-right', maxScroll > 2 && list.scrollLeft < maxScroll - 4);
    };

    const select = (selected, scrollIntoView = false) => {
      for (const tab of tabs) {
        const on = tab === selected;
        tab.classList.toggle('active', on);
        tab.setAttribute('aria-selected', String(on));
        tab.tabIndex = on ? 0 : -1;
        panelOf(tab)?.classList.toggle('active', on);
      }
      if (scrollIntoView) {
        selected.scrollIntoView({
          block: 'nearest',
          inline: 'nearest',
          behavior: reducedMotion() ? 'auto' : 'smooth',
        });
      }
    };

    list.setAttribute('role', 'tablist');
    tabs.forEach((tab, i) => {
      const panel = panelOf(tab);
      if (!panel) return;
      tab.id = `tab-${panel.id}`;
      tab.setAttribute('role', 'tab');
      tab.setAttribute('aria-controls', panel.id);
      panel.setAttribute('role', 'tabpanel');
      panel.setAttribute('aria-labelledby', tab.id);
      panel.tabIndex = 0;
      tab.addEventListener('click', () => select(tab, true));
      tab.addEventListener('keydown', (e) => {
        const next = { ArrowRight: i + 1, ArrowLeft: i - 1, Home: 0, End: tabs.length - 1 }[e.key];
        if (next === undefined) return;
        e.preventDefault();
        const target = tabs[(next + tabs.length) % tabs.length];
        select(target, true);
        target.focus();
      });
    });

    if (wrap) {
      list.addEventListener('scroll', updateScrollHints, { passive: true });
      window.addEventListener('resize', updateScrollHints);
      if ('ResizeObserver' in window) {
        new ResizeObserver(updateScrollHints).observe(list);
      }
      updateScrollHints();
    }

    select(tabs[0], false);
  }
}

function getThemedShotImage(figure) {
  const isLight = document.documentElement.dataset.theme === 'light';
  const preferred = isLight ? '.only-light' : '.only-dark';
  const fallback = isLight ? '.only-dark' : '.only-light';
  const pick = (selector) => {
    const el = figure.querySelector(selector);
    if (!el) return null;
    return el.tagName === 'IMG' ? el : el.querySelector('img');
  };
  return pick(preferred) || pick(fallback) || figure.querySelector('img');
}

function initLightbox() {
  const modal = document.getElementById('site-lightbox');
  const closeBtn = document.getElementById('site-lightbox-close');
  const imgEl = document.getElementById('site-lightbox-img');
  const captionEl = document.getElementById('site-lightbox-caption');
  if (!modal || !closeBtn || !imgEl || !captionEl) return;

  const figures = [...document.querySelectorAll('.console figure, figure.doc-shot, figure.docs-figure')];
  if (!figures.length) return;

  let activeFigure = null;
  let opener = null;

  const syncImage = () => {
    if (!activeFigure) return;
    const sourceImg = getThemedShotImage(activeFigure);
    if (!sourceImg) return;
    imgEl.src = sourceImg.currentSrc || sourceImg.src || sourceImg.getAttribute('src') || '';
    imgEl.alt = sourceImg.alt || '';
    const caption = activeFigure.querySelector('figcaption')?.textContent?.trim() || sourceImg.alt || '';
    captionEl.textContent = caption;
    captionEl.hidden = !caption;
  };

  const openLightbox = (figure, trigger) => {
    activeFigure = figure;
    opener = trigger instanceof HTMLElement ? trigger : document.activeElement instanceof HTMLElement ? document.activeElement : null;
    syncImage();
    modal.hidden = false;
    syncBodyModalLock();
    closeBtn.focus();
  };

  const closeLightbox = () => {
    if (modal.hidden) return;
    modal.hidden = true;
    activeFigure = null;
    syncBodyModalLock();
    if (opener?.isConnected) opener.focus();
    opener = null;
  };

  const createZoomIcon = () => {
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    svg.setAttribute('viewBox', '0 0 24 24');
    svg.setAttribute('aria-hidden', 'true');
    const circle = document.createElementNS('http://www.w3.org/2000/svg', 'circle');
    circle.setAttribute('cx', '11');
    circle.setAttribute('cy', '11');
    circle.setAttribute('r', '7');
    const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    path.setAttribute('d', 'm20 20-3.8-3.8M11 8v6M8 11h6');
    svg.append(circle, path);
    return svg;
  };

  for (const figure of figures) {
    if (figure.querySelector('.shot-zoom-btn')) continue;
    const mediaNodes = [...figure.children].filter((child) => child.tagName === 'IMG' || child.tagName === 'PICTURE');
    if (!mediaNodes.length) continue;

    const firstImg = getThemedShotImage(figure);
    const alt = firstImg?.alt?.trim() || figure.querySelector('figcaption')?.textContent?.trim() || '';
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'shot-zoom-btn';
    button.setAttribute('aria-haspopup', 'dialog');
    button.setAttribute('aria-controls', 'site-lightbox');
    button.setAttribute('aria-label', t('zoom_open').replace('{alt}', alt));

    const pill = document.createElement('span');
    pill.className = 'shot-zoom-pill';
    pill.setAttribute('aria-hidden', 'true');
    pill.append(createZoomIcon(), document.createTextNode(t('zoom_badge')));

    mediaNodes[0].before(button);
    for (const node of mediaNodes) button.append(node);
    button.append(pill);

    button.addEventListener('click', () => openLightbox(figure, button));
  }

  closeBtn.addEventListener('click', closeLightbox);
  modal.querySelector('[data-close-lightbox]')?.addEventListener('click', closeLightbox);
  document.addEventListener('fushinban:theme-change', () => {
    if (!modal.hidden) syncImage();
  });

  document.addEventListener('keydown', (e) => {
    if (modal.hidden) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      closeLightbox();
      return;
    }
    if (e.key === 'Tab') {
      trapFocus(modal, e, closeBtn);
    }
  });
}

function initCopy() {
  for (const wrap of document.querySelectorAll('.code-wrap:not([data-no-copy])')) {
    const button = document.createElement('button');
    let timer;
    const show = (key) => {
      button.textContent = t(key);
      button.classList.toggle('copied', key === 'copied');
    };
    button.type = 'button';
    button.className = 'copy-btn';
    button.setAttribute('aria-live', 'polite');
    show('copy');
    button.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(wrap.querySelector('pre').textContent.trim());
        show('copied');
      } catch {
        show('copy_failed');
      }
      clearTimeout(timer);
      timer = setTimeout(() => show('copy'), 1600);
    });
    wrap.append(button);
  }
}

function initHeadingAnchors() {
  for (const anchor of document.querySelectorAll('.heading-anchor')) {
    let timer;
    anchor.addEventListener('click', async (e) => {
      const hash = anchor.getAttribute('href');
      if (!hash) return;
      const url = new URL(hash, location.href).href;
      try {
        await navigator.clipboard.writeText(url);
        anchor.classList.add('copied');
        anchor.dataset.tip = t('link_copied');
        clearTimeout(timer);
        timer = setTimeout(() => {
          anchor.classList.remove('copied');
          delete anchor.dataset.tip;
        }, 1600);
      } catch {
        // Fallback: default anchor navigation still updates location.hash.
      }
    });
  }
}

/** Blocks wider than the screen can be scrolled with the keyboard. */
function initScrollable() {
  const blocks = document.querySelectorAll('.code-wrap pre, .docs-table-wrap');
  const update = () => {
    for (const block of blocks) {
      if (block.scrollWidth > block.clientWidth) block.tabIndex = 0;
      else block.removeAttribute('tabindex');
    }
  };
  update();
  window.addEventListener('resize', update);
}

function initOutageBoard() {
  const board = document.getElementById('outage-board');
  if (!board) return;
  board.addEventListener('change', (e) => {
    const outage = e.target.value;
    for (const node of board.querySelectorAll('.node')) {
      node.dataset.normal ??= node.dataset.state;
      node.dataset.state = OUTAGES[outage][node.dataset.node] ?? node.dataset.normal;
      node.querySelector('.node-state').textContent = t(`state_${node.dataset.state}`);
    }
    for (const topic of ['checks', 'alerts', 'console']) {
      document.getElementById(`out-${topic}`).textContent = t(`${outage}_${topic}`);
    }
  });
}

// Search without capitals and accents.
const simplify = (text) =>
  text
    .normalize('NFD')
    .replace(/\p{M}/gu, '')
    .toLowerCase();

const tokenize = (text) => simplify(text).split(/[^a-z0-9_/-]+/).filter(Boolean);

const searchCache = new Map();
function loadSearchIndex(indexUrl) {
  if (!searchCache.has(indexUrl)) {
    const promise = fetch(indexUrl)
      .then((response) => {
        if (!response.ok) throw new Error(`HTTP ${response.status}`);
        return response.json();
      })
      .then((sections) =>
        sections.map((s) => ({
          ...s,
          inPage: simplify(s.page),
          inTitle: simplify(s.title),
          pageTokens: tokenize(s.page),
          titleTokens: tokenize(s.title),
          inText: simplify(s.text),
          textTokens: tokenize(s.text),
        }))
      )
      .catch((err) => {
        searchCache.delete(indexUrl);
        throw err;
      });
    searchCache.set(indexUrl, promise);
  }
  return searchCache.get(indexUrl);
}

function scoreSection(s, words, fullQuery) {
  let score = 0;
  for (const w of words) {
    const inTitle = s.inTitle.includes(w);
    const inPage = s.inPage.includes(w);
    const inText = s.inText.includes(w);
    if (!inTitle && !inPage && !inText) return 0;

    if (s.titleTokens.includes(w)) score += 64;
    else if (s.titleTokens.some((tok) => tok.startsWith(w))) score += 44;
    else if (inTitle) score += 24;

    if (s.pageTokens.includes(w)) score += 32;
    else if (s.pageTokens.some((tok) => tok.startsWith(w))) score += 20;
    else if (inPage) score += 12;

    if (inText) {
      let hits = 0;
      let pos = 0;
      while (hits < 5 && (pos = s.inText.indexOf(w, pos)) !== -1) {
        hits++;
        pos += w.length;
      }
      const exactBody = s.textTokens.includes(w);
      const prefixBody = !exactBody && s.textTokens.some((tok) => tok.startsWith(w));
      score += (exactBody ? 14 : prefixBody ? 9 : 4) + hits * 2;
    }
  }
  if (fullQuery.length >= 2) {
    if (s.inTitle.includes(fullQuery)) score += 36;
    if (s.inPage.includes(fullQuery)) score += 20;
    if (s.inText.includes(fullQuery)) score += 12;
  }
  if (!s.url.includes('#') && words.some((w) => s.pageTokens.some((tok) => tok.startsWith(w)))) {
    score += 10;
  }
  return score;
}

function rankSections(sections, rawQuery) {
  const fullQuery = simplify(rawQuery.trim());
  const words = fullQuery.split(/\s+/).filter(Boolean);
  if (words.length === 0) return { words, results: [] };
  const scored = [];
  for (const s of sections) {
    const score = scoreSection(s, words, fullQuery);
    if (score > 0) scored.push({ ...s, score });
  }
  scored.sort((a, b) => b.score - a.score || a.title.length - b.title.length);
  return { words, results: scored };
}

function excerpt(text, words) {
  const norm = simplify(text);
  let at = -1;
  for (const w of words) {
    const idx = norm.indexOf(w);
    if (idx >= 0 && (at < 0 || idx < at)) at = idx;
  }
  if (at < 0) return text.slice(0, 128);
  const start = at < 40 ? 0 : text.lastIndexOf(' ', at - 30) + 1;
  return `${start ? '… ' : ''}${text.slice(start, start + 128)}${start + 128 < text.length ? '…' : ''}`;
}

/** Accent-insensitive safe DOM highlight using <mark> without innerHTML. */
function appendHighlighted(el, text, words) {
  if (!words.length || !text) {
    el.append(document.createTextNode(text));
    return;
  }
  // Map each normalized character back to its original string index.
  const chars = [...text];
  let norm = '';
  const origIdx = [];
  for (let i = 0; i < chars.length; i++) {
    const n = simplify(chars[i]);
    for (let k = 0; k < n.length; k++) {
      norm += n[k];
      origIdx.push(i);
    }
  }
  const ranges = [];
  for (const w of words) {
    let pos = 0;
    while (w.length > 0 && (pos = norm.indexOf(w, pos)) !== -1) {
      const start = origIdx[pos];
      const end = origIdx[Math.min(pos + w.length - 1, origIdx.length - 1)] + 1;
      ranges.push([start, end]);
      pos += w.length;
    }
  }
  if (!ranges.length) {
    el.append(document.createTextNode(text));
    return;
  }
  ranges.sort((a, b) => a[0] - b[0] || b[1] - a[1]);
  const merged = [];
  for (const [s, e] of ranges) {
    if (merged.length && s <= merged.at(-1)[1]) merged.at(-1)[1] = Math.max(merged.at(-1)[1], e);
    else merged.push([s, e]);
  }
  let cursor = 0;
  for (const [s, e] of merged) {
    if (s > cursor) el.append(document.createTextNode(chars.slice(cursor, s).join('')));
    const mark = document.createElement('mark');
    mark.textContent = chars.slice(s, e).join('');
    el.append(mark);
    cursor = e;
  }
  if (cursor < chars.length) el.append(document.createTextNode(chars.slice(cursor).join('')));
}

function searchCountLabel(n) {
  if (n === 0) return t('search_none');
  if (n === 1) return t('search_one');
  return t('search_many').replace('{n}', n);
}

function initGlobalSearch() {
  const openBtn = document.getElementById('site-search-open');
  const modal = document.getElementById('site-search-modal');
  const input = document.getElementById('site-search-input');
  const closeBtn = document.getElementById('site-search-close');
  const count = document.getElementById('site-search-count');
  const list = document.getElementById('site-search-list');
  if (!openBtn || !modal || !input || !list) return;

  const indexUrl = openBtn.dataset.index;
  const docsBase = openBtn.dataset.docs;
  let activeIndex = -1;
  let opener = null;

  const setActive = (idx) => {
    const items = [...list.querySelectorAll('[role="option"]')];
    if (!items.length) {
      activeIndex = -1;
      input.removeAttribute('aria-activedescendant');
      return;
    }
    activeIndex = (idx + items.length) % items.length;
    items.forEach((item, i) => {
      const selected = i === activeIndex;
      item.setAttribute('aria-selected', String(selected));
      if (selected) {
        input.setAttribute('aria-activedescendant', item.id);
        item.scrollIntoView({ block: 'nearest' });
      }
    });
  };

  const renderResults = async () => {
    const typed = input.value;
    if (!typed.trim()) {
      count.textContent = t('search_prompt');
      list.replaceChildren();
      input.setAttribute('aria-expanded', 'false');
      setActive(-1);
      return;
    }
    let sections;
    try {
      sections = await loadSearchIndex(indexUrl);
    } catch {
      count.textContent = t('search_failed');
      list.replaceChildren();
      input.setAttribute('aria-expanded', 'false');
      return;
    }
    if (typed !== input.value) return;
    const { words, results } = rankSections(sections, typed);
    count.textContent = searchCountLabel(results.length);
    const top = results.slice(0, 20);
    input.setAttribute('aria-expanded', String(top.length > 0));
    list.replaceChildren(
      ...top.map((s, idx) => {
        const item = document.createElement('li');
        item.id = `site-search-opt-${idx}`;
        item.setAttribute('role', 'option');
        item.setAttribute('aria-selected', String(idx === 0));
        const link = document.createElement('a');
        link.href = docsBase + s.url;
        link.tabIndex = -1;
        const titleEl = document.createElement('span');
        titleEl.className = 'search-result-title';
        const label = s.title === s.page ? s.page : `${s.page} › ${s.title}`;
        appendHighlighted(titleEl, label, words);
        const textEl = document.createElement('p');
        appendHighlighted(textEl, excerpt(s.text, words), words);
        link.append(titleEl, textEl);
        item.addEventListener('mousemove', () => setActive(idx));
        item.append(link);
        return item;
      })
    );
    setActive(top.length ? 0 : -1);
  };

  const openModal = () => {
    if (!modal.hidden) return;
    opener = document.activeElement instanceof HTMLElement ? document.activeElement : openBtn;
    modal.hidden = false;
    syncBodyModalLock();
    loadSearchIndex(indexUrl).catch(() => {});
    input.focus();
    input.select();
    renderResults();
  };

  const closeModal = () => {
    if (modal.hidden) return;
    modal.hidden = true;
    syncBodyModalLock();
    if (opener?.isConnected) opener.focus();
  };

  openBtn.addEventListener('click', openModal);
  closeBtn.addEventListener('click', closeModal);
  modal.querySelector('[data-close-search]')?.addEventListener('click', closeModal);
  input.addEventListener('input', renderResults);

  input.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      setActive(activeIndex + 1);
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      setActive(activeIndex - 1);
    } else if (e.key === 'Enter') {
      const selected = list.querySelector('[role="option"][aria-selected="true"] a');
      if (selected) {
        e.preventDefault();
        selected.click();
      }
    } else if (e.key === 'Escape') {
      e.preventDefault();
      closeModal();
    }
  });

  list.addEventListener('click', (e) => {
    if (e.target.closest('a')) closeModal();
  });

  document.addEventListener('keydown', (e) => {
    const lightboxOpen = document.getElementById('site-lightbox')?.hidden === false;
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      if (lightboxOpen) document.getElementById('site-lightbox-close')?.click();
      if (modal.hidden) openModal();
      else closeModal();
      return;
    }
    if (e.key === '/' && !e.ctrlKey && !e.metaKey && !e.altKey && modal.hidden && !lightboxOpen && !isTypingTarget(e.target)) {
      e.preventDefault();
      openModal();
      return;
    }
    if (modal.hidden) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      closeModal();
      return;
    }
    if (e.key === 'Tab') {
      trapFocus(modal, e, input);
    }
  });
}

function initSearch() {
  const input = document.getElementById('docs-search');
  if (!input) return;
  const results = document.getElementById('docs-results');
  const count = document.getElementById('docs-results-count');
  const list = document.getElementById('docs-results-list');
  const nav = document.getElementById('docs-nav');
  let activeIndex = -1;

  const setActive = (idx) => {
    const items = [...list.querySelectorAll('li')];
    if (!items.length) {
      activeIndex = -1;
      return;
    }
    activeIndex = (idx + items.length) % items.length;
    items.forEach((item, i) => item.classList.toggle('active', i === activeIndex));
    items[activeIndex]?.scrollIntoView({ block: 'nearest' });
  };

  const search = async () => {
    const typed = input.value;
    const hasQuery = typed.trim().length > 0;
    results.hidden = !hasQuery;
    nav.hidden = hasQuery;
    if (!hasQuery) {
      activeIndex = -1;
      return;
    }
    let sections;
    try {
      sections = await loadSearchIndex(input.dataset.index);
    } catch {
      count.textContent = t('search_failed');
      return;
    }
    if (typed !== input.value) return;
    const { words, results: found } = rankSections(sections, typed);
    count.textContent = searchCountLabel(found.length);
    const top = found.slice(0, 20);
    list.replaceChildren(
      ...top.map((s, idx) => {
        const item = document.createElement('li');
        if (idx === 0) item.className = 'active';
        const link = document.createElement('a');
        const text = document.createElement('p');
        link.href = input.dataset.docs + s.url;
        appendHighlighted(link, s.title === s.page ? s.page : `${s.page} › ${s.title}`, words);
        appendHighlighted(text, excerpt(s.text, words), words);
        item.addEventListener('mousemove', () => setActive(idx));
        item.append(link, text);
        return item;
      })
    );
    activeIndex = top.length ? 0 : -1;
  };

  input.addEventListener('focus', () => loadSearchIndex(input.dataset.index).catch(() => {}), { once: true });
  input.addEventListener('input', search);
  input.addEventListener('keydown', (e) => {
    if (results.hidden) return;
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      setActive(activeIndex + 1);
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      setActive(activeIndex - 1);
    } else if (e.key === 'Escape') {
      input.value = '';
      search();
    }
  });
  document.getElementById('docs-search-form').addEventListener('submit', (e) => {
    e.preventDefault();
    const target = list.querySelector('li.active a') || list.querySelector('a');
    target?.click();
  });
  // A result on the same page only changes the anchor: give the menu back.
  list.addEventListener('click', (e) => {
    if (!e.target.closest('a')) return;
    input.value = '';
    search();
  });
}

function initScrollspy() {
  const article = document.querySelector('.docs-content');
  const toc = document.getElementById('docs-toc');
  if (!article || !toc) return;
  const headings = [...article.querySelectorAll('h2[id], h3[id]')];
  if (!headings.length) {
    toc.hidden = true;
    return;
  }
  const tocLinks = new Map([...toc.querySelectorAll('a[href^="#"]')].map((a) => [a.getAttribute('href').slice(1), a]));
  const sideLinks = new Map(
    [...document.querySelectorAll('#docs-nav .sidebar-sub[href^="#"]')].map((a) => [a.getAttribute('href').slice(1), a])
  );
  let activeId = headings[0].id;

  const setActive = (id) => {
    if (!id) return;
    activeId = id;
    for (const [key, link] of tocLinks) {
      link.classList.toggle('active', key === id);
      if (key === id) link.setAttribute('aria-current', 'location');
      else link.removeAttribute('aria-current');
    }
    // Highlight nearest parent h2 in left sidebar if current heading is h3.
    let h2Id = id;
    if (!sideLinks.has(id)) {
      const idx = headings.findIndex((h) => h.id === id);
      for (let i = idx; i >= 0; i--) {
        if (headings[i].tagName === 'H2') {
          h2Id = headings[i].id;
          break;
        }
      }
    }
    for (const [key, link] of sideLinks) {
      link.classList.toggle('active', key === h2Id);
    }
  };

  if ('IntersectionObserver' in window) {
    const visible = new Set();
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (entry.isIntersecting) visible.add(entry.target.id);
          else visible.delete(entry.target.id);
        }
        if (visible.size > 0) {
          const first = headings.find((h) => visible.has(h.id));
          if (first) setActive(first.id);
        } else {
          // Pick the last heading scrolled above the viewport top threshold.
          let current = headings[0].id;
          for (const h of headings) {
            if (h.getBoundingClientRect().top <= 120) current = h.id;
            else break;
          }
          setActive(current);
        }
      },
      { rootMargin: '-88px 0px -65% 0px', threshold: 0 }
    );
    headings.forEach((h) => observer.observe(h));
  }
  setActive(location.hash ? safeDecodeHash(location.hash) : activeId);
  window.addEventListener('hashchange', () => {
    const h = safeDecodeHash(location.hash);
    if (tocLinks.has(h)) setActive(h);
  });
}

function initLangHashPreserve() {
  const link = document.getElementById('lang-switch');
  const mapEl = document.getElementById('anchor-map');
  if (!link || !mapEl) return;
  let map = {};
  try {
    map = JSON.parse(mapEl.textContent || '{}');
  } catch {
    map = {};
  }
  const baseHref = link.getAttribute('href').split('#')[0];
  const sync = () => {
    const raw = safeDecodeHash(location.hash);
    if (!raw) {
      link.setAttribute('href', baseHref);
      return;
    }
    const target = map[raw] ?? raw;
    link.setAttribute('href', `${baseHref}#${encodeURIComponent(target)}`);
  };
  sync();
  window.addEventListener('hashchange', sync);
  link.addEventListener('click', sync);
}

function initReferenceFilter() {
  const article = document.querySelector('[data-doc-page="reference"]');
  if (!article) return;
  const varsHeading = article.querySelector('#variables');
  if (!varsHeading) return;

  // Gather all variable subsections (h3 + optional note paragraph + table wrapper) under #variables.
  const groups = [];
  let cursor = varsHeading.nextElementSibling;
  let current = null;
  while (cursor && cursor.tagName !== 'H2' && !cursor.classList.contains('docs-edit')) {
    if (cursor.tagName === 'H3') {
      current = { heading: cursor, extras: [], wrap: null, rows: [] };
      groups.push(current);
    } else if (current) {
      if (cursor.classList.contains('docs-table-wrap')) {
        current.wrap = cursor;
        current.rows = [...cursor.querySelectorAll('tbody tr')].map((tr) => ({
          tr,
          text: simplify(tr.textContent || ''),
        }));
      } else {
        current.extras.push(cursor);
      }
    }
    cursor = cursor.nextElementSibling;
  }
  const totalRows = groups.reduce((sum, g) => sum + g.rows.length, 0);
  if (!totalRows) return;

  const bar = document.createElement('div');
  bar.className = 'ref-filter-bar needs-js';
  const label = document.createElement('label');
  label.htmlFor = 'ref-var-filter';
  label.className = 'sr-only';
  label.textContent = t('ref_filter_label');
  const input = document.createElement('input');
  input.type = 'search';
  input.id = 'ref-var-filter';
  input.className = 'search-input ref-filter-input';
  input.placeholder = t('ref_filter_placeholder');
  input.autocomplete = 'off';
  const status = document.createElement('p');
  status.className = 'ref-filter-count';
  status.setAttribute('role', 'status');
  status.textContent = t('ref_filter_all').replace('{n}', totalRows);
  bar.append(label, input, status);

  // Place right before the first h3 under #variables.
  groups[0].heading.before(bar);

  input.addEventListener('input', () => {
    const words = simplify(input.value).split(/\s+/).filter(Boolean);
    let shown = 0;
    for (const g of groups) {
      let groupShown = 0;
      const headMatch = words.length > 0 && words.every((w) => simplify(g.heading.textContent || '').includes(w));
      for (const row of g.rows) {
        const match = words.length === 0 || headMatch || words.every((w) => row.text.includes(w));
        row.tr.hidden = !match;
        if (match) {
          groupShown++;
          shown++;
        }
      }
      const hideGroup = words.length > 0 && groupShown === 0;
      g.heading.hidden = hideGroup;
      if (g.wrap) g.wrap.hidden = hideGroup;
      g.extras.forEach((el) => {
        el.hidden = hideGroup;
      });
    }
    if (words.length === 0) status.textContent = t('ref_filter_all').replace('{n}', totalRows);
    else if (shown === 0) status.textContent = t('ref_filter_none');
    else status.textContent = t('ref_filter_count').replace('{shown}', shown).replace('{total}', totalRows);
  });
}

initTheme();
initDisclosure(document.getElementById('mobile-menu-btn'), document.getElementById('nav-links'), 'open');
initDisclosure(document.getElementById('docs-toc-toggle'), document.getElementById('docs-nav'), 'open');
initTabs();
initLightbox();
initCopy();
initHeadingAnchors();
initScrollable();
initOutageBoard();
initGlobalSearch();
initSearch();
initScrollspy();
initLangHashPreserve();
initReferenceFilter();
