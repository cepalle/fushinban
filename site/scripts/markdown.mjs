// SPDX-License-Identifier: AGPL-3.0-or-later
// The part of Markdown that docs/ uses, turned into HTML: headings, paragraphs, lists, tables,
// code, quotes, GFM callouts, themed screenshots, and curated inline SVG diagrams.
// Anything else makes the build fail, so that a page is never published half rendered.

export function escapeHtml(text) {
  return String(text).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;');
}

/** The anchor that GitHub gives to a heading. */
export function slugify(text) {
  return text
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s_-]/gu, '')
    .trim()
    .replace(/\s/g, '-');
}

/** Text without its Markdown marks. */
export function plainText(text) {
  return text
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    .replace(/(\*\*|\*|`)(.+?)\1/g, '$2')
    .replaceAll('\\|', '|');
}

/** `code`, [links](url), **bold** and *italic*. */
export function renderInline(text, link = (url) => url) {
  const codes = [];
  let html = text.replace(/`([^`]+)`/g, (_, code) => `\u0000${codes.push(`<code>${escapeHtml(code)}</code>`) - 1}\u0000`);
  html = escapeHtml(html)
    .replace(/\[([^\]]+)\]\(([^)\s]+)\)/g, (_, label, url) => `<a href="${escapeHtml(link(url))}">${label}</a>`)
    .replace(/\*\*(.+?)\*\*/g, '<strong>$1</strong>')
    .replace(/\*([^*\s](?:[^*]*[^*\s])?)\*/g, '<em>$1</em>');
  return html.replace(/\u0000(\d+)\u0000/g, (_, index) => codes[index]);
}

function splitRow(line) {
  return line
    .trim()
    .replace(/^\||\|$/g, '')
    .split(/(?<!\\)\|/)
    .map((cell) => cell.trim().replaceAll('\\|', '|'));
}

const FENCE = /^```(\S*)\s*$/;
const HEADING = /^(#{1,4}) (.+)$/;
const ITEM = /^(-|\d+\.) (.*)$/;
const IMAGE = /^!\[([^\]]+)\]\(([^)\s]+)(?:\s+"([^"]+)")?\)\s*$/;
const DIAGRAM = /^<!--\s*diagram:([a-z0-9-]+)\s*-->$/;
const CALLOUT = /^\[!(NOTE|TIP|WARNING|CAUTION)\]\s*(.*)$/i;
const startsBlock = (line) =>
  FENCE.test(line) || HEADING.test(line) || ITEM.test(line) || IMAGE.test(line) || DIAGRAM.test(line) || /^[|>]/.test(line);

/**
 * Render a page. The result also lists what the build checks and indexes:
 * headings ({ level, text, id }), links, code blocks, inline codes, media, callouts and searchable sections.
 */
export function renderMarkdown(
  source,
  {
    link = (url) => url,
    code = (html) => `<pre><code>${html}</code></pre>`,
    image = null,
    diagram = null,
    calloutTitle = (type) => type.toUpperCase(),
    headingAnchorLabel = (text) => `Copy link to ${text}`,
  } = {}
) {
  const page = {
    title: '',
    description: '',
    headings: [],
    links: [],
    blocks: [],
    codes: [],
    media: [],
    callouts: [],
    sections: [],
    html: '',
  };
  const ids = new Set();

  const inline = (text) => {
    for (const [, span] of text.matchAll(/`([^`]+)`/g)) page.codes.push(span);
    page.sections.at(-1)?.text.push(plainText(text));
    return renderInline(text, (url) => {
      page.links.push(url);
      return link(url);
    });
  };

  const render = (lines) => {
    const out = [];
    let i = 0;
    while (i < lines.length) {
      const line = lines[i];
      if (line.trim() === '') {
        i++;
        continue;
      }

      const fence = line.match(FENCE);
      if (fence) {
        const end = lines.indexOf('```', i + 1);
        if (end < 0) throw new Error(`code block never closed: ${line}`);
        const text = lines.slice(i + 1, end).join('\n');
        page.blocks.push({ language: fence[1], text });
        page.sections.at(-1)?.text.push(text);
        out.push(code(escapeHtml(text), fence[1]));
        i = end + 1;
        continue;
      }

      const diag = line.trim().match(DIAGRAM);
      if (diag) {
        if (!diagram) throw new Error(`diagram handler not configured: ${line}`);
        page.media.push(`diagram:${diag[1]}`);
        out.push(diagram(diag[1]));
        i++;
        continue;
      }

      const img = line.trim().match(IMAGE);
      if (img) {
        if (!image) throw new Error(`image handler not configured: ${line}`);
        const [, alt, src, caption] = img;
        page.media.push(`image:${src}`);
        out.push(image({ alt, src, caption: caption ?? alt }));
        i++;
        continue;
      }

      const heading = line.match(HEADING);
      if (heading) {
        const level = heading[1].length;
        const text = plainText(heading[2]);
        const id = slugify(text);
        if (ids.has(id)) throw new Error(`two headings have the anchor #${id}`);
        ids.add(id);
        page.headings.push({ level, text, id });
        page.sections.push({ title: text, id: level === 1 ? '' : id, text: [] });
        if (level === 1) {
          page.title = text;
        } else {
          const anchor =
            level === 2 || level === 3
              ? `<a class="heading-anchor" href="#${id}" aria-label="${escapeHtml(headingAnchorLabel(text))}" data-copy-anchor="#${id}">#</a>`
              : '';
          out.push(`<h${level} id="${id}">${renderInline(heading[2])}${anchor}</h${level}>`);
        }
        i++;
        continue;
      }

      if (line.startsWith('|')) {
        const rows = [];
        while (i < lines.length && lines[i].startsWith('|')) rows.push(splitRow(lines[i++]));
        const [head, rule, ...body] = rows;
        if (!rule?.every((cell) => /^:?-+:?$/.test(cell))) throw new Error(`table without a header: ${line}`);
        if (body.some((row) => row.length !== head.length)) throw new Error(`uneven table: ${line}`);
        const labels = head.map(plainText);
        out.push(
          '<div class="docs-table-wrap" tabindex="0" role="region" aria-label="' +
            `${escapeHtml(`${page.headings.at(-1).text} — ${labels[0]}`)}"><table class="docs-table"><thead><tr>` +
            head.map((cell) => `<th scope="col">${inline(cell)}</th>`).join('') +
            '</tr></thead><tbody>' +
            body
              .map(
                (row) =>
                  '<tr>' +
                  row
                    .map((cell, n) =>
                      n === 0
                        ? `<th scope="row">${inline(cell)}</th>`
                        : `<td${cell ? ` data-label="${escapeHtml(labels[n])}"` : ''}>${inline(cell)}</td>`
                    )
                    .join('') +
                  '</tr>'
              )
              .join('') +
            '</tbody></table></div>'
        );
        continue;
      }

      if (line.startsWith('>')) {
        const quote = [];
        while (i < lines.length && lines[i].startsWith('>')) quote.push(lines[i++].replace(/^> ?/, ''));
        const callout = quote[0]?.trim().match(CALLOUT);
        if (callout) {
          const type = callout[1].toLowerCase();
          const bodyLines = callout[2] ? [callout[2], ...quote.slice(1)] : quote.slice(1);
          page.callouts.push(type);
          out.push(
            `<aside class="callout callout-${type}" role="note">` +
              `<p class="callout-title">${escapeHtml(calloutTitle(type))}</p>` +
              `${render(bodyLines)}` +
              `</aside>`
          );
        } else {
          out.push(`<blockquote>${render(quote)}</blockquote>`);
        }
        continue;
      }

      const item = line.match(ITEM);
      if (item) {
        const ordered = item[1] !== '-';
        const items = [];
        while (i < lines.length) {
          const next = lines[i].match(ITEM);
          if (!next || (next[1] !== '-') !== ordered) break;
          const indent = next[1].length + 1;
          const content = [next[2]];
          i++;
          // Indented lines belong to the item, with the blank lines between them.
          while (i < lines.length) {
            if (lines[i].startsWith(' '.repeat(indent))) {
              content.push(lines[i++].slice(indent));
            } else if (lines[i].trim() === '' && lines[i + 1]?.startsWith(' '.repeat(indent))) {
              content.push('');
              i++;
            } else {
              break;
            }
          }
          items.push(content);
          while (lines[i]?.trim() === '' && ITEM.test(lines[i + 1] ?? '')) i++;
        }
        const tasks = items.every(([first]) => /^\[ \] /.test(first));
        const start = ordered && item[1] !== '1.' ? ` start="${parseInt(item[1], 10)}"` : '';
        const tag = ordered ? 'ol' : 'ul';
        out.push(
          `<${tag}${start}${tasks ? ' class="checklist"' : ''}>` +
            items
              .map(([first, ...rest]) => `<li>${inline(first.replace(/^\[ \] /, ''))}${rest.length ? render(rest) : ''}</li>`)
              .join('') +
            `</${tag}>`
        );
        continue;
      }

      const paragraph = [];
      while (i < lines.length && lines[i].trim() !== '' && !(paragraph.length && startsBlock(lines[i]))) {
        paragraph.push(lines[i++].trim());
      }
      const text = paragraph.join(' ');
      if (/^\s|^<|!\[|^(---|\*\*\*|===)$/.test(line)) throw new Error(`unsupported Markdown: ${line}`);
      if (!page.description) page.description = plainText(text);
      out.push(`<p>${inline(text)}</p>`);
    }
    return out.join('\n');
  };

  page.html = render(source.replaceAll('\r\n', '\n').split('\n'));
  if (!page.title || !page.description) throw new Error('a page starts with a title and a paragraph');
  return page;
}
