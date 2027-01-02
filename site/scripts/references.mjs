// SPDX-License-Identifier: AGPL-3.0-or-later
// The references of the skills are copies of docs/en, so that a fact is written in one place.
//
//   node site/scripts/references.mjs           writes them, after a change in docs/en
//
// The build of the site, also run by the CI, fails when a copy is out of date.

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');
const SKILLS_DIR = path.join(ROOT, '.agents', 'plugins', 'fushinban', 'skills');
const PAGES_URL = 'https://cepalle.github.io/fushinban/';

const REFERENCES = {
  'fushinban-configure': ['configuration'],
  'fushinban-customize': ['checks', 'extend'],
  'fushinban-deploy-security': ['install', 'security', 'reference'],
  'fushinban-ha-operations': ['console', 'dashboards', 'playbooks', 'high-availability', 'scaling', 'storage', 'integrations'],
  'fushinban-migrate-legacy': ['migration', 'compatibility'],
};

const read = (file) => fs.readFileSync(file, 'utf8').replaceAll('\r\n', '\n');

/** Every reference: { file, content }. Links to a page that the skill does not have lead to the site. */
function expected() {
  return Object.entries(REFERENCES).flatMap(([skill, pages]) =>
    pages.map((page) => ({
      file: path.join(SKILLS_DIR, skill, 'references', `${page}.md`),
      content:
        `<!-- Copy of docs/en/${page}.md. Change that file, then run: node site/scripts/references.mjs -->\n\n` +
        read(path.join(ROOT, 'docs', 'en', `${page}.md`)).replace(/\]\(\.\/([a-z-]+)\.md(#[^)]*)?\)/g, (link, target, anchor = '') =>
          pages.includes(target) ? link : `](${PAGES_URL}docs/${target === 'index' ? '' : `${target}/`}${anchor})`
        ),
    }))
  );
}

function present() {
  return fs.readdirSync(SKILLS_DIR).flatMap((skill) => {
    const dir = path.join(SKILLS_DIR, skill, 'references');
    return fs.existsSync(dir) ? fs.readdirSync(dir).map((name) => path.join(dir, name)) : [];
  });
}

export function checkReferences() {
  const files = new Map(expected().map(({ file, content }) => [file, content]));
  const stale = [...files].filter(([file, content]) => !fs.existsSync(file) || read(file) !== content).map(([file]) => file);
  const extra = present().filter((file) => !files.has(file));
  if (stale.length || extra.length) {
    throw new Error(
      `the references of the skills differ from docs/en. Run: node site/scripts/references.mjs\n` +
        [...stale, ...extra].map((file) => path.relative(ROOT, file)).join('\n')
    );
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const files = expected();
  const wanted = new Set(files.map(({ file }) => file));
  present()
    .filter((file) => !wanted.has(file))
    .forEach((file) => fs.rmSync(file));
  for (const { file, content } of files) {
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, content);
  }
  console.log(`${files.length} references written`);
}
