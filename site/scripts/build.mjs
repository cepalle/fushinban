// SPDX-License-Identifier: AGPL-3.0-or-later
// Zero-dependency static site & skill-archive builder for GitHub Pages.
// Generates pure-JS PKZIP (.zip) and USTAR+gzip (.tar.gz) archives identically on Windows and Linux.

import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import zlib from 'node:zlib';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const SITE_DIR = path.resolve(__dirname, '..');
const SRC_DIR = path.join(SITE_DIR, 'src');
const DIST_DIR = path.join(SITE_DIR, 'dist');
const DOWNLOADS_DIR = path.join(DIST_DIR, 'downloads');
const RAW_DIR = path.join(DOWNLOADS_DIR, 'raw');
const REPO_ROOT = path.resolve(SITE_DIR, '..');
const PLUGIN_ROOT = path.join(REPO_ROOT, '.agents', 'plugins', 'shinken-go');
const OPENAPI_PATH = path.join(REPO_ROOT, 'api', 'openapi.yaml');

const SKILL_META = {
  'shinken-configure': {
    title: 'Configure',
    titleFr: 'Configurer',
    summary:
      'Hosts, services, templates, realms, time periods, contacts, escalations, business processes and modulations, in files or in the live editor.',
    summaryFr:
      'Hôtes, services, modèles, royaumes, plages horaires, contacts, escalades, processus métier et modulations, dans les fichiers ou dans l’éditeur en direct.',
  },
  'shinken-customize': {
    title: 'Extend',
    titleFr: 'Étendre',
    summary: 'Triggers, your own monitoring packs and plugins, event handlers, notifications and discovery rules.',
    summaryFr:
      'Triggers, packs de surveillance et plugins à vous, gestionnaires d’événements, notifications et règles de découverte.',
  },
  'shinken-migrate-legacy': {
    title: 'Migrate from Nagios or Shinken',
    titleFr: 'Migrer depuis Nagios ou Shinken',
    summary:
      'Moves an existing installation without touching the original, with its states, acknowledgements, downtimes, comments, history and measurements.',
    summaryFr:
      'Reprend une installation existante sans toucher à l’original, avec ses états, acquittements, maintenances, commentaires, historique et mesures.',
  },
  'shinken-ha-operations': {
    title: 'Operate a cluster',
    titleFr: 'Exploiter un cluster',
    summary: 'Failover, scaling, passive checks, retention and troubleshooting, one role at a time.',
    summaryFr: 'Bascule, montée en charge, contrôles passifs, rétention et dépannage, rôle par rôle.',
  },
  'shinken-deploy-security': {
    title: 'Deploy and secure',
    titleFr: 'Déployer et sécuriser',
    summary: 'Docker Compose or Kubernetes, single sign-on, HTTPS and mutual TLS, users and roles, monitoring of Shinken-Go itself.',
    summaryFr:
      'Docker Compose ou Kubernetes, connexion unique, HTTPS et TLS mutuel, utilisateurs et rôles, surveillance de Shinken-Go lui-même.',
  },
};

// Precomputed IEEE 802.3 CRC-32 table.
const CRC_TABLE = new Uint32Array(256);
for (let i = 0; i < 256; i++) {
  let c = i;
  for (let k = 0; k < 8; k++) {
    c = (c & 1) !== 0 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  }
  CRC_TABLE[i] = c >>> 0;
}

function crc32(buf) {
  let crc = 0xffffffff;
  for (let i = 0; i < buf.length; i++) {
    crc = CRC_TABLE[(crc ^ buf[i]) & 0xff] ^ (crc >>> 8);
  }
  return (crc ^ 0xffffffff) >>> 0;
}

function sha256Hex(buf) {
  return crypto.createHash('sha256').update(buf).digest('hex');
}

function dosDateTime(date) {
  const year = Math.max(1980, date.getUTCFullYear());
  const dosDate = ((year - 1980) << 9) | ((date.getUTCMonth() + 1) << 5) | date.getUTCDate();
  const dosTime = (date.getUTCHours() << 11) | (date.getUTCMinutes() << 5) | Math.floor(date.getUTCSeconds() / 2);
  return { dosDate, dosTime };
}

function isExecutableEntry(relPath) {
  return relPath.endsWith('.sh') || relPath.endsWith('.ps1');
}

/**
 * Build a standards-compliant PKZIP archive with UTF-8 flag, deflate compression,
 * CRC-32, and Unix external file attributes (0o755 for scripts, 0o644 for docs).
 */
function buildZip(entries) {
  const fixedDate = new Date('2026-01-01T00:00:00Z');
  const { dosDate, dosTime } = dosDateTime(fixedDate);
  const localParts = [];
  const centralParts = [];
  let offset = 0;

  for (const entry of entries) {
    const nameBuf = Buffer.from(entry.name.replaceAll('\\', '/'), 'utf8');
    const rawData = entry.data;
    const crc = crc32(rawData);
    const deflated = zlib.deflateRawSync(rawData, { level: 9 });
    const useDeflate = deflated.length < rawData.length;
    const compData = useDeflate ? deflated : rawData;
    const method = useDeflate ? 8 : 0;
    const flags = 0x0800; // UTF-8 filenames
    const unixMode = (entry.executable ? 0o100755 : 0o100644) >>> 0;

    // Local file header (30 bytes + name)
    const lh = Buffer.alloc(30);
    lh.writeUInt32LE(0x04034b50, 0);
    lh.writeUInt16LE(20, 4); // version needed: 2.0
    lh.writeUInt16LE(flags, 6);
    lh.writeUInt16LE(method, 8);
    lh.writeUInt16LE(dosTime, 10);
    lh.writeUInt16LE(dosDate, 12);
    lh.writeUInt32LE(crc, 14);
    lh.writeUInt32LE(compData.length, 18);
    lh.writeUInt32LE(rawData.length, 22);
    lh.writeUInt16LE(nameBuf.length, 26);
    lh.writeUInt16LE(0, 28); // extra len

    localParts.push(lh, nameBuf, compData);

    // Central directory header (46 bytes + name)
    const cd = Buffer.alloc(46);
    cd.writeUInt32LE(0x02014b50, 0);
    cd.writeUInt16LE(0x0314, 4); // made by: Unix (3), spec 2.0 (20)
    cd.writeUInt16LE(20, 6); // version needed: 2.0
    cd.writeUInt16LE(flags, 8);
    cd.writeUInt16LE(method, 10);
    cd.writeUInt16LE(dosTime, 12);
    cd.writeUInt16LE(dosDate, 14);
    cd.writeUInt32LE(crc, 16);
    cd.writeUInt32LE(compData.length, 20);
    cd.writeUInt32LE(rawData.length, 24);
    cd.writeUInt16LE(nameBuf.length, 28);
    cd.writeUInt16LE(0, 30); // extra len
    cd.writeUInt16LE(0, 32); // comment len
    cd.writeUInt16LE(0, 34); // disk start
    cd.writeUInt16LE(0, 36); // internal attrs
    cd.writeUInt32LE((unixMode << 16) >>> 0, 38); // external attrs
    cd.writeUInt32LE(offset, 42);

    centralParts.push(cd, nameBuf);
    offset += lh.length + nameBuf.length + compData.length;
  }

  const centralBuf = Buffer.concat(centralParts);
  const eocd = Buffer.alloc(22);
  eocd.writeUInt32LE(0x06054b50, 0);
  eocd.writeUInt16LE(0, 4);
  eocd.writeUInt16LE(0, 6);
  eocd.writeUInt16LE(entries.length, 8);
  eocd.writeUInt16LE(entries.length, 10);
  eocd.writeUInt32LE(centralBuf.length, 12);
  eocd.writeUInt32LE(offset, 16);
  eocd.writeUInt16LE(0, 20);

  return Buffer.concat([...localParts, centralBuf, eocd]);
}

function verifyZipBuffer(zipBuf, label, expectedCount) {
  if (zipBuf.length < 22) {
    throw new Error(`Invalid zip ${label}: buffer too small (${zipBuf.length} bytes)`);
  }
  if (zipBuf.readUInt32LE(0) !== 0x04034b50) {
    throw new Error(`Invalid zip ${label}: bad local file header signature`);
  }
  const eocdPos = zipBuf.length - 22;
  if (zipBuf.readUInt32LE(eocdPos) !== 0x06054b50) {
    throw new Error(`Invalid zip ${label}: bad EOCD signature`);
  }
  const totalDisk = zipBuf.readUInt16LE(eocdPos + 8);
  const totalEntries = zipBuf.readUInt16LE(eocdPos + 10);
  const cdSize = zipBuf.readUInt32LE(eocdPos + 12);
  const cdOffset = zipBuf.readUInt32LE(eocdPos + 16);
  if (totalDisk !== totalEntries) {
    throw new Error(`Invalid zip ${label}: entry count mismatch (${totalDisk} vs ${totalEntries})`);
  }
  if (typeof expectedCount === 'number' && totalEntries !== expectedCount) {
    throw new Error(`Invalid zip ${label}: expected ${expectedCount} entries, found ${totalEntries}`);
  }
  if (cdOffset + cdSize !== eocdPos) {
    throw new Error(`Invalid zip ${label}: central directory bounds mismatch`);
  }
  let pos = cdOffset;
  let seen = 0;
  while (pos < eocdPos) {
    if (pos + 46 > eocdPos || zipBuf.readUInt32LE(pos) !== 0x02014b50) {
      throw new Error(`Invalid zip ${label}: bad central directory header at offset ${pos}`);
    }
    const nameLen = zipBuf.readUInt16LE(pos + 28);
    const extraLen = zipBuf.readUInt16LE(pos + 30);
    const commentLen = zipBuf.readUInt16LE(pos + 32);
    const entryName = zipBuf.subarray(pos + 46, pos + 46 + nameLen).toString('utf8');
    if (!entryName) {
      throw new Error(`Invalid zip ${label}: empty entry filename at index ${seen}`);
    }
    pos += 46 + nameLen + extraLen + commentLen;
    seen += 1;
  }
  if (seen !== totalEntries) {
    throw new Error(`Invalid zip ${label}: parsed ${seen} central directory entries, EOCD claims ${totalEntries}`);
  }
}

function writeOctal(buf, offset, length, value) {
  const oct = Math.floor(value).toString(8).padStart(length - 1, '0');
  buf.write(`${oct}\0`, offset, length, 'ascii');
}

/**
 * Build a deterministic USTAR + gzip (.tar.gz) archive with pure Node built-ins.
 */
function buildTarGz(entries) {
  const chunks = [];
  const mtime = Math.floor(new Date('2026-01-01T00:00:00Z').getTime() / 1000);

  for (const entry of entries) {
    const fullName = entry.name.replaceAll('\\', '/');
    let namePart = fullName;
    let prefixPart = '';
    if (Buffer.byteLength(fullName, 'utf8') > 100) {
      let splitIdx = fullName.lastIndexOf('/');
      while (splitIdx > 0) {
        const p = fullName.slice(0, splitIdx);
        const n = fullName.slice(splitIdx + 1);
        if (Buffer.byteLength(n, 'utf8') <= 100 && Buffer.byteLength(p, 'utf8') <= 155) {
          prefixPart = p;
          namePart = n;
          break;
        }
        splitIdx = fullName.lastIndexOf('/', splitIdx - 1);
      }
    }
    if (Buffer.byteLength(namePart, 'utf8') > 100 || Buffer.byteLength(prefixPart, 'utf8') > 155) {
      throw new Error(`TAR path too long for USTAR header: ${fullName}`);
    }

    const header = Buffer.alloc(512, 0);
    header.write(namePart, 0, 100, 'utf8');
    writeOctal(header, 100, 8, entry.executable ? 0o755 : 0o644);
    writeOctal(header, 108, 8, 0);
    writeOctal(header, 116, 8, 0);
    writeOctal(header, 124, 12, entry.data.length);
    writeOctal(header, 136, 12, mtime);
    header.fill(0x20, 148, 156); // spaces during checksum calc
    header.write('0', 156, 1, 'ascii'); // regular file
    header.write('ustar\0', 257, 6, 'ascii');
    header.write('00', 263, 2, 'ascii');
    if (prefixPart) {
      header.write(prefixPart, 345, 155, 'utf8');
    }

    let sum = 0;
    for (let i = 0; i < 512; i++) sum += header[i];
    header.write(`${sum.toString(8).padStart(6, '0')}\0 `, 148, 8, 'ascii');

    chunks.push(header, entry.data);
    const rem = entry.data.length % 512;
    if (rem !== 0) {
      chunks.push(Buffer.alloc(512 - rem, 0));
    }
  }

  // Two 512-byte zero blocks terminate a tar archive.
  chunks.push(Buffer.alloc(1024, 0));
  return zlib.gzipSync(Buffer.concat(chunks), { level: 9 });
}

function verifyTarGzBuffer(tgzBuf, label) {
  const inflated = zlib.gunzipSync(tgzBuf);
  if (inflated.length < 1024 || inflated.length % 512 !== 0) {
    throw new Error(`Invalid tar.gz ${label}: unexpected inflated size ${inflated.length}`);
  }
  const magic = inflated.subarray(257, 262).toString('ascii');
  if (magic !== 'ustar') {
    throw new Error(`Invalid tar.gz ${label}: missing ustar magic`);
  }
}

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

function main() {
  if (!fs.existsSync(PLUGIN_ROOT)) {
    throw new Error(`Plugin root not found: ${PLUGIN_ROOT}`);
  }
  if (!fs.existsSync(SRC_DIR)) {
    throw new Error(`Site src directory not found: ${SRC_DIR}`);
  }

  // Clean and recreate dist directory.
  fs.rmSync(DIST_DIR, { recursive: true, force: true });
  fs.mkdirSync(RAW_DIR, { recursive: true });

  // Copy static site source files and disable Jekyll processing.
  copyDirRecursive(SRC_DIR, DIST_DIR);
  writeFileEnsure(path.join(DIST_DIR, '.nojekyll'), '');

  // Build full agent plugin archives (.zip & .tar.gz).
  const pluginFiles = walkFilesSorted(PLUGIN_ROOT);
  const pluginEntries = pluginFiles.map((f) => ({
    name: `shinken-go/${f.rel}`,
    data: fs.readFileSync(f.abs),
    executable: isExecutableEntry(f.rel),
  }));

  const pluginZip = buildZip(pluginEntries);
  verifyZipBuffer(pluginZip, 'shinken-go-agent-plugin.zip', pluginEntries.length);
  writeFileEnsure(path.join(DOWNLOADS_DIR, 'shinken-go-agent-plugin.zip'), pluginZip);

  const pluginTgz = buildTarGz(pluginEntries);
  verifyTarGzBuffer(pluginTgz, 'shinken-go-agent-plugin.tar.gz');
  writeFileEnsure(path.join(DOWNLOADS_DIR, 'shinken-go-agent-plugin.tar.gz'), pluginTgz);

  // Copy plugin.json & rules/AGENTS.md raw files.
  const pluginJsonBuf = fs.readFileSync(path.join(PLUGIN_ROOT, 'plugin.json'));
  writeFileEnsure(path.join(RAW_DIR, 'plugin.json'), pluginJsonBuf);

  const agentsMdBuf = fs.readFileSync(path.join(PLUGIN_ROOT, 'rules', 'AGENTS.md'));
  writeFileEnsure(path.join(RAW_DIR, 'AGENTS.md'), agentsMdBuf);

  // Copy OpenAPI 3.1 spec for direct download from Docs.
  let openApiMeta = null;
  if (fs.existsSync(OPENAPI_PATH)) {
    const openApiBuf = fs.readFileSync(OPENAPI_PATH);
    writeFileEnsure(path.join(RAW_DIR, 'openapi.yaml'), openApiBuf);
    openApiMeta = {
      path: './downloads/raw/openapi.yaml',
      size: openApiBuf.length,
      sha256: sha256Hex(openApiBuf),
    };
  }

  // Build per-skill archives and metadata manifest.
  const skillsDir = path.join(PLUGIN_ROOT, 'skills');
  const skillNames = fs
    .readdirSync(skillsDir, { withFileTypes: true })
    .filter((d) => d.isDirectory())
    .map((d) => d.name)
    .sort();

  const skills = [];
  const scripts = [];

  for (const name of skillNames) {
    const dir = path.join(skillsDir, name);
    const skillFiles = walkFilesSorted(dir);
    const skillMdPath = path.join(dir, 'SKILL.md');
    const skillMdRaw = fs.readFileSync(skillMdPath, 'utf8');
    const parsed = parseFrontmatter(skillMdRaw);
    const meta = SKILL_META[name];
    if (!meta) {
      throw new Error(`Missing SKILL_META entry for skill "${name}" in site/scripts/build.mjs`);
    }

    const entries = [];
    const fileList = [];
    const references = [];

    for (const f of skillFiles) {
      const buf = fs.readFileSync(f.abs);
      const exec = isExecutableEntry(f.rel);
      entries.push({
        name: `${name}/${f.rel}`,
        data: buf,
        executable: exec,
      });
      fileList.push({
        path: f.rel,
        size: buf.length,
        executable: exec,
        rawUrl: `./downloads/raw/${name}/${f.rel}`,
      });
      writeFileEnsure(path.join(RAW_DIR, name, f.rel), buf);

      if (f.rel.startsWith('references/') && f.rel.endsWith('.md')) {
        references.push({
          name: path.basename(f.rel),
          path: f.rel,
          rawUrl: `./downloads/raw/${name}/${f.rel}`,
          content: buf.toString('utf8'),
        });
      }
      if (f.rel.startsWith('scripts/')) {
        scripts.push({
          name: path.basename(f.rel),
          skill: name,
          size: buf.length,
          sha256: sha256Hex(buf),
          rawUrl: `./downloads/raw/${name}/${f.rel}`,
          platform: f.rel.endsWith('.ps1') ? 'Windows (PowerShell)' : 'Linux / macOS (Bash)',
        });
      }
    }

    const zipName = `skill-${name}.zip`;
    const zipBuf = buildZip(entries);
    verifyZipBuffer(zipBuf, zipName, entries.length);
    writeFileEnsure(path.join(DOWNLOADS_DIR, zipName), zipBuf);

    skills.push({
      id: name,
      name: parsed.name || name,
      title: meta.title,
      titleFr: meta.titleFr,
      summary: meta.summary,
      summaryFr: meta.summaryFr,
      description: parsed.description,
      zipUrl: `./downloads/${zipName}`,
      zipSize: zipBuf.length,
      zipSha256: sha256Hex(zipBuf),
      rawSkillUrl: `./downloads/raw/${name}/SKILL.md`,
      files: fileList,
      markdown: parsed.body,
      references,
    });
  }

  const manifest = {
    generatedAt: new Date().toISOString(),
    repo: 'cepalle/shinken-go',
    repoUrl: 'https://github.com/cepalle/shinken-go',
    pagesUrl: 'https://cepalle.github.io/shinken-go/',
    plugin: {
      name: 'shinken-go',
      fileCount: pluginEntries.length,
      zip: {
        url: './downloads/shinken-go-agent-plugin.zip',
        size: pluginZip.length,
        sha256: sha256Hex(pluginZip),
      },
      tarGz: {
        url: './downloads/shinken-go-agent-plugin.tar.gz',
        size: pluginTgz.length,
        sha256: sha256Hex(pluginTgz),
      },
      pluginJsonUrl: './downloads/raw/plugin.json',
    },
    rules: {
      name: 'AGENTS.md',
      url: './downloads/raw/AGENTS.md',
      size: agentsMdBuf.length,
      sha256: sha256Hex(agentsMdBuf),
      content: agentsMdBuf.toString('utf8'),
    },
    openApi: openApiMeta,
    scripts,
    skills,
  };

  writeFileEnsure(path.join(DIST_DIR, 'skills-manifest.json'), `${JSON.stringify(manifest, null, 2)}\n`);

  console.log(
    `Built site/dist successfully: ${skills.length} skills, ${pluginEntries.length} plugin files, ` +
      `bundle zip=${pluginZip.length}B, tar.gz=${pluginTgz.length}B`
  );
}

main();
