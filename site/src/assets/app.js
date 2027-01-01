// Fushinban site (no dependencies). Every page can be read without this file:
// it adds the theme button, the tabs, the copy buttons, the outage board and the search.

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
  for (const group of document.querySelectorAll('[data-tabs]')) {
    const list = group.querySelector('.tabs');
    const tabs = [...list.querySelectorAll('.tab-btn')];
    const panelOf = (tab) => document.getElementById(tab.dataset.tab);
    const select = (selected) => {
      for (const tab of tabs) {
        const on = tab === selected;
        tab.classList.toggle('active', on);
        tab.setAttribute('aria-selected', String(on));
        tab.tabIndex = on ? 0 : -1;
        panelOf(tab).classList.toggle('active', on);
      }
    };
    list.setAttribute('role', 'tablist');
    tabs.forEach((tab, i) => {
      const panel = panelOf(tab);
      tab.id = `tab-${panel.id}`;
      tab.setAttribute('role', 'tab');
      tab.setAttribute('aria-controls', panel.id);
      panel.setAttribute('role', 'tabpanel');
      panel.setAttribute('aria-labelledby', tab.id);
      panel.tabIndex = 0;
      tab.addEventListener('click', () => select(tab));
      tab.addEventListener('keydown', (e) => {
        const next = { ArrowRight: i + 1, ArrowLeft: i - 1, Home: 0, End: tabs.length - 1 }[e.key];
        if (next === undefined) return;
        e.preventDefault();
        const target = tabs[(next + tabs.length) % tabs.length];
        select(target);
        target.focus();
      });
    });
    select(tabs[0]);
  }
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

function excerpt(text, word) {
  const at = simplify(text).indexOf(word);
  if (at < 0) return text.slice(0, 110);
  const start = at < 40 ? 0 : text.lastIndexOf(' ', at - 30) + 1;
  return `${start ? '… ' : ''}${text.slice(start, start + 110)}`;
}

function initSearch() {
  const input = document.getElementById('docs-search');
  if (!input) return;
  const results = document.getElementById('docs-results');
  const count = document.getElementById('docs-results-count');
  const list = document.getElementById('docs-results-list');
  const nav = document.getElementById('docs-nav');
  let index;

  const load = () => {
    index ??= fetch(input.dataset.index)
      .then((response) => {
        if (!response.ok) throw new Error(`HTTP ${response.status}`);
        return response.json();
      })
      .then((sections) =>
        sections.map((s) => ({ ...s, inTitle: simplify(`${s.title} ${s.page}`), inText: simplify(s.text) }))
      )
      .catch((err) => {
        index = undefined;
        throw err;
      });
    return index;
  };

  const search = async () => {
    const words = simplify(input.value).split(/\s+/).filter(Boolean);
    results.hidden = words.length === 0;
    nav.hidden = words.length > 0;
    if (words.length === 0) return;
    const typed = input.value;
    let sections;
    try {
      sections = await load();
    } catch {
      count.textContent = t('search_failed');
      return;
    }
    if (typed !== input.value) return;
    const found = sections
      .filter((s) => words.every((w) => s.inTitle.includes(w) || s.inText.includes(w)))
      .map((s) => ({ ...s, score: words.filter((w) => s.inTitle.includes(w)).length }))
      .sort((a, b) => b.score - a.score);
    count.textContent =
      found.length === 0
        ? t('search_none')
        : found.length === 1
          ? t('search_one')
          : t('search_many').replace('{n}', found.length);
    list.replaceChildren(
      ...found.slice(0, 20).map((s) => {
        const item = document.createElement('li');
        const link = document.createElement('a');
        const text = document.createElement('p');
        link.href = input.dataset.docs + s.url;
        link.textContent = s.title === s.page ? s.page : `${s.page} › ${s.title}`;
        text.textContent = excerpt(s.text, words[0]);
        item.append(link, text);
        return item;
      })
    );
  };

  input.addEventListener('focus', () => load().catch(() => {}), { once: true });
  input.addEventListener('input', search);
  document.getElementById('docs-search-form').addEventListener('submit', (e) => {
    e.preventDefault();
    list.querySelector('a')?.click();
  });
  // A result on the same page only changes the anchor: give the menu back.
  list.addEventListener('click', (e) => {
    if (!e.target.closest('a')) return;
    input.value = '';
    search();
  });
}

initTheme();
initDisclosure(document.getElementById('mobile-menu-btn'), document.getElementById('nav-links'), 'open');
initDisclosure(document.getElementById('docs-toc-toggle'), document.getElementById('docs-nav'), 'open');
initTabs();
initCopy();
initScrollable();
initOutageBoard();
initSearch();
