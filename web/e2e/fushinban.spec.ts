// SPDX-License-Identifier: AGPL-3.0-or-later

import { randomUUID } from 'node:crypto';
import { expect, test, type Page } from '@playwright/test';

const PACK_NAMES = [
  'cloud-aws',
  'cloud-azure',
  'cloud-cloudflare',
  'cloud-gcp',
  'cloud-ovh',
  'cloud-scaleway',
  'http',
  'kubernetes',
  'linux',
  'postgresql',
  'redis',
  'snmp-network',
] as const;

async function loginAs(page: Page, username: string, password: string): Promise<void> {
  await page.goto('/login');
  await expect(page.getByRole('heading', { name: 'Fushinban' })).toBeVisible();
  await expect(page.getByLabel('Username')).toHaveValue('');
  await expect(page.getByLabel('Password')).toHaveValue('');
  await page.getByLabel('Username').fill(username);
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Tactical Overview' })).toBeVisible();
}

function attachErrorCollector(page: Page): { consoleErrors: string[]; pageErrors: string[] } {
  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];
  page.on('console', (msg) => {
    if (msg.type() === 'error') {
      consoleErrors.push(msg.text());
    }
  });
  page.on('pageerror', (err) => {
    pageErrors.push(err.message);
  });
  return { consoleErrors, pageErrors };
}

test.describe('Authentication & Cookie Session Lifecycle', () => {
  test('logs in via HttpOnly cookie without localStorage JWT, survives reload, and logs out cleanly', async ({
    page,
  }) => {
    const { consoleErrors, pageErrors } = attachErrorCollector(page);

    await loginAs(page, 'admin', 'fushinban-admin');
    await expect(page.getByText('LIVE SSE')).toBeVisible({ timeout: 15_000 });

    // Security invariant: ZERO JWT stored in localStorage.
    const storedKeys = await page.evaluate(() => Object.keys(window.localStorage));
    expect(storedKeys.filter((key) => /token|user/i.test(key))).toEqual([]);

    // Reload restores authenticated session via GET /api/v1/auth/me cookie session.
    await page.reload();
    await expect(page.getByRole('heading', { name: 'Tactical Overview' })).toBeVisible();

    // Real POST /api/v1/auth/logout clears session cookie and redirects to /login.
    await page.getByRole('button', { name: 'Sign out' }).click();
    await expect(page).toHaveURL(/\/login$/);

    await page.goto('/');
    await expect(page).toHaveURL(/\/login$/);

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});

test.describe('RBAC Enforcement (Viewer Restrictions)', () => {
  test('viewer cannot access admin config file editing, maintenance prune, or user management', async ({
    page,
  }) => {
    const { consoleErrors, pageErrors } = attachErrorCollector(page);
    const viewerUsername = `e2e_viewer_${randomUUID().slice(0, 8)}`;
    const viewerPassword = 'viewer-password-123';

    // Admin provisions temporary viewer account.
    await loginAs(page, 'admin', 'fushinban-admin');
    await page.getByRole('link', { name: 'Users & RBAC' }).click();
    await page.getByRole('button', { name: 'New User' }).click();
    const createDialog = page.getByRole('dialog');
    await createDialog.getByLabel('Username').fill(viewerUsername);
    await createDialog.getByLabel('Display Name').fill('E2E Read-Only Viewer');
    await createDialog.getByLabel('Role').selectOption('viewer');
    await createDialog.getByLabel('Password').fill(viewerPassword);
    await createDialog.getByRole('button', { name: 'Create User' }).click();
    await expect(page.locator('tr', { hasText: viewerUsername })).toBeVisible();

    await page.getByRole('button', { name: 'Sign out' }).click();
    await expect(page).toHaveURL(/\/login$/);

    try {
      await loginAs(page, viewerUsername, viewerPassword);

      // Users & RBAC link hidden for viewer and direct URL shows access notice.
      await expect(page.getByRole('link', { name: 'Users & RBAC' })).toHaveCount(0);
      await page.goto('/users');
      await expect(page.getByText('Administrator Access Required')).toBeVisible();

      // Operations: viewer cannot run maintenance prune or contact downtime commands.
      await page.getByRole('link', { name: 'Operations' }).click();
      await expect(page.getByRole('button', { name: 'Schedule Contact Downtime' })).toBeDisabled();
      await expect(page.getByRole('button', { name: 'Execute Command' })).toBeDisabled();
      await expect(page.getByRole('button', { name: /Run Rollup & Prune Now/i })).toHaveCount(0);

      // Config: viewer sees read-only notice and no Hot Reload / Save button.
      await page.getByRole('link', { name: 'Config & Validator' }).click();
      await expect(page.getByRole('button', { name: /Hot Reload Arbiter/i })).toHaveCount(0);
      await expect(
        page.getByText(/Admin or delegated config editor role required to save changes/i),
      ).toBeVisible();

      await page.getByRole('button', { name: 'Sign out' }).click();
      await expect(page).toHaveURL(/\/login$/);
    } finally {
      await page.context().clearCookies();
      // Clean up temporary viewer account as admin.
      await loginAs(page, 'admin', 'fushinban-admin');
      await page.getByRole('link', { name: 'Users & RBAC' }).click();
      const row = page.locator('tr', { hasText: viewerUsername }).first();
      if ((await row.count()) > 0) {
        await row.getByRole('button', { name: 'Delete' }).click();
        await page.getByRole('dialog').getByRole('button', { name: 'Confirm Delete' }).click();
        await expect(page.locator('tr', { hasText: viewerUsername })).toHaveCount(0);
      }
    }

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});

test.describe('Error UX & Zero False-Green NOC Views', () => {
  test('displays degraded alert banner on HTTP 500 instead of false-green zero-problems message', async ({
    page,
  }) => {
    await loginAs(page, 'admin', 'fushinban-admin');

    await page.route('**/api/v1/problems/**', (route) =>
      route.fulfill({
        status: 500,
        contentType: 'application/problem+json',
        body: JSON.stringify({
          type: 'https://cepalle.github.io/fushinban/problems/internal_error',
          title: 'Internal Server Error',
          status: 500,
          detail: 'injected database outage',
          code: 'internal_error',
          request_id: 'e2e-500-check',
        }),
      }),
    );

    await page.getByRole('link', { name: 'Root Problems' }).click();
    await expect(page.getByTestId('query-error-banner')).toBeVisible();
    await expect(page.getByText(/injected database outage/i)).toBeVisible();
    await expect(page.getByText(/Zero root problems detected/i)).toHaveCount(0);

    await page.unroute('**/api/v1/problems/**');
  });
});

test.describe('From the whole installation to the cause, and dashboards', () => {
  test('goes from the explorer to the cause of a problem in the details panel, and back', async ({ page }) => {
    const { consoleErrors, pageErrors } = attachErrorCollector(page);
    await loginAs(page, 'admin', 'fushinban-admin');

    await page.getByRole('link', { name: 'Explorer', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'Explorer' })).toBeVisible();
    const details = page.getByTestId('inspector');
    await page.getByRole('link', { name: 'What is wrong here?' }).click();
    await expect(details.getByRole('heading', { name: 'Whole installation' })).toBeVisible();
    await details.getByRole('link', { name: 'Its problems' }).click();
    await expect(page).toHaveURL(/\/problems/);

    await page.getByRole('button', { name: 'Host', exact: true }).click();
    await page.getByRole('link', { name: /payment-gw-01/ }).first().click();
    await expect(details.getByRole('heading', { name: 'payment-gw-01' })).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(details).toHaveCount(0);

    // What only suffers from it leads to it.
    await page.goto('/explore?inspect=' + encodeURIComponent('object?host=checkout-worker-01'));
    await expect(details.getByRole('heading', { name: 'checkout-worker-01' })).toBeVisible();
    await details.getByRole('link', { name: /payment-gw-01/ }).first().click();
    await expect(details.getByRole('heading', { name: 'payment-gw-01' })).toBeVisible();
    await page.goBack();
    await expect(details.getByRole('heading', { name: 'checkout-worker-01' })).toBeVisible();

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });

  test('makes a dashboard from a template, changes how fine an element is, and deletes it', async ({ page }) => {
    const { consoleErrors, pageErrors } = attachErrorCollector(page);
    const name = `E2E dashboard ${Date.now()}`;
    await loginAs(page, 'admin', 'fushinban-admin');

    await page.getByRole('link', { name: 'Dashboards' }).click();
    await page.getByRole('button', { name: 'New dashboard' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('radio', { name: /Control room/ }).check();
    await dialog.getByLabel('Name').fill(name);
    await dialog.getByRole('button', { name: 'Create the dashboard' }).click();
    await expect(page.getByRole('heading', { name })).toBeVisible();

    // Each figure leads to what it counts.
    await expect(page.getByRole('link', { name: /^\d+\s*To handle/ })).toHaveAttribute('href', /^\/problems\?/);

    // A new one opens ready to be changed.
    await page.getByRole('button', { name: /^Settings of/ }).first().click();
    await page.getByRole('button', { name: 'Lines' }).click();
    await page.getByRole('button', { name: 'Save', exact: true }).click();
    await expect(page.getByRole('button', { name: 'Edit', exact: true })).toBeVisible();
    await page.reload();
    await expect(page.getByRole('heading', { name })).toBeVisible();
    await expect(page.getByRole('table').first()).toBeVisible();

    await page.getByRole('button', { name: `Delete ${name}` }).click();
    await page.getByRole('dialog').getByRole('button', { name: 'Delete', exact: true }).click();
    await expect(page.getByText(`"${name}" is deleted.`)).toBeVisible();
    await expect(page.getByRole('link', { name })).toHaveCount(0);

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});

test.describe('Monitoring Views, Pagination & Canvas Impact Graph', () => {
  test('navigates Overview, Root Problems, Hosts, Services, and Topology (6 Daemons + Canvas DAG)', async ({
    page,
  }) => {
    const { consoleErrors, pageErrors } = attachErrorCollector(page);
    await loginAs(page, 'admin', 'fushinban-admin');

    // Tactical Overview (11 hosts, 21 services, LIVE SSE)
    await expect(page.getByText('LIVE SSE')).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText(/\d+\s*\/\s*11/)).toBeVisible();
    await expect(page.getByText(/\d+\s*\/\s*21/)).toBeVisible();

    // Root Problems
    await page.getByRole('link', { name: 'Root Problems' }).click();
    await expect(page.getByRole('heading', { name: 'Root Problems' })).toBeVisible();
    await expect(page.getByRole('link', { name: /payment-gw-01/ }).first()).toBeVisible();
    await page.getByRole('button', { name: 'One by one' }).click();
    await expect(page.getByTestId('pagination-bar')).toBeVisible();
    await expect(page.getByRole('link', { name: /payment-gw-01/ }).first()).toBeVisible();
    await expect(page.getByText(/Suppressed Downstream Impacts/i).first()).toBeVisible();

    // Hosts inventory + Detail (perfdata chart + 7d/30d/90d ranges + ExtInfo + comment CRUD)
    await page.getByRole('link', { name: 'Hosts' }).click();
    await expect(page.getByRole('heading', { name: 'Hosts' })).toBeVisible();
    await expect(page.getByTestId('pagination-bar')).toBeVisible();
    await page.getByRole('link', { name: 'web-01', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'web-01' })).toBeVisible();
    await expect(page.getByTestId('extinfo-section')).toBeVisible();
    await expect(page.locator('svg[viewBox="0 0 760 220"]')).toBeVisible({ timeout: 15_000 });
    await page.getByRole('button', { name: '30d' }).click();

    const e2eComment = `E2E comment ${Date.now()}`;
    await page.getByRole('button', { name: 'Comment', exact: true }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByPlaceholder('Reason or ticket reference...').fill(e2eComment);
    await dialog.getByRole('button', { name: 'Submit' }).click();
    await expect(page.getByText(e2eComment)).toBeVisible();

    const commentCard = page.locator('div.rounded-xl', { hasText: e2eComment }).first();
    await commentCard.getByRole('button', { name: 'Delete Comment' }).click();
    await expect(page.getByText(e2eComment)).not.toBeVisible();

    // Services & BP Rule
    await page.getByRole('link', { name: 'Services' }).click();
    await expect(page.getByRole('heading', { name: 'Services' })).toBeVisible();
    await page.getByRole('button', { name: 'BP Rules only' }).click();
    await page.getByRole('link', { name: 'E-Commerce Storefront' }).click();
    await expect(page.getByRole('heading', { name: 'E-Commerce Storefront' })).toBeVisible();
    await expect(page.getByText('Business Process Rule')).toBeVisible();
    await expect(page.getByTestId('extinfo-section')).toBeVisible();

    // Topology (6 Daemons + Canvas Impact DAG + Accessible Node List)
    await page.getByRole('link', { name: 'Topology & Graph' }).click();
    await expect(page.getByRole('heading', { name: /Topology & Impact Graph/i })).toBeVisible();
    for (const role of ['arbiter', 'scheduler', 'poller', 'reactionner', 'broker', 'receiver']) {
      await expect(page.getByRole('heading', { name: new RegExp(`^${role}$`, 'i') })).toBeVisible();
    }
    await page.getByRole('tab', { name: /Impact DAG/i }).click();
    await expect(page.getByTestId('impact-graph-canvas')).toBeVisible();
    await page.getByRole('button', { name: /Accessible Node List/i }).click();
    await expect(page.getByTestId('impact-graph-accessible-list')).toBeVisible();

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});

test.describe('Configuration Editor, Validator & Legacy Importer', () => {
  test('validates sandbox, edits and rolls back live .cfg with optimistic lock, and imports legacy config', async ({
    page,
  }) => {
    const { consoleErrors, pageErrors } = attachErrorCollector(page);
    await loginAs(page, 'admin', 'fushinban-admin');

    await page.getByRole('link', { name: 'Config & Validator' }).click();
    await expect(page.getByRole('heading', { name: /Config & Validator/i })).toBeVisible();

    // Compiled Object Browser (lazy-loaded on Compiled Objects section): Notification Ways & Triggers tabs
    await page.getByRole('tab', { name: 'Compiled Objects' }).click();
    await page.getByRole('tab', { name: /Notification Ways/i }).click();
    await expect(page.getByText('pager-critical-24x7', { exact: true })).toBeVisible();
    await page.getByRole('tab', { name: /Triggers/i }).click();
    await expect(page.getByText('high-latency-annotate', { exact: true })).toBeVisible();

    // Validator Sandbox
    await page.getByRole('tab', { name: 'Validator Sandbox' }).click();
    await page.getByRole('button', { name: 'Validate', exact: true }).click();
    await expect(page.getByText(/Valid configuration/i)).toBeVisible();

    // Config File Editor: edit, verify diff, rollback
    await page.getByRole('tab', { name: 'File Editor' }).click();
    const editorSection = page.getByRole('region', { name: 'Config File Editor and Revisions' });
    const fileTextarea = editorSection.getByLabel('Config file content');
    await expect(fileTextarea).not.toBeDisabled({ timeout: 10_000 });
    await expect(fileTextarea).not.toHaveValue('', { timeout: 10_000 });

    const markerComment = `# e2e-marker-${Date.now()}`;
    const originalContent = await fileTextarea.inputValue();
    await fileTextarea.fill(`${originalContent.trimEnd()}\n${markerComment}\n`);
    const commitMsg = `E2E edit ${Date.now()}`;
    await editorSection.getByLabel('Commit Message').fill(commitMsg);
    await editorSection.getByRole('button', { name: 'Save & Hot Reload' }).click();
    await expect(editorSection.getByText(/Saved .* & reloaded Arbiter/i)).toBeVisible();

    const revisionCard = editorSection
      .locator('[data-testid^="config-revision-"]', { hasText: commitMsg })
      .first();
    await expect(revisionCard).toBeVisible();
    await revisionCard.getByRole('button', { name: 'Diff' }).click();
    await expect(revisionCard.getByText(markerComment)).toBeVisible();
    await revisionCard.getByRole('button', { name: 'Rollback' }).click();
    await page.getByRole('dialog').getByRole('button', { name: 'Confirm Rollback' }).click();
    await expect(editorSection.getByText(/Rolled back/i)).toBeVisible();
    await expect(fileTextarea).not.toHaveValue(new RegExp(markerComment));

    // Legacy Importer
    await page.getByRole('tab', { name: 'Legacy Importer' }).click();
    const importerSection = page.getByRole('region', {
      name: 'Legacy Config Importer and Auto-Converter',
    });
    await importerSection.getByRole('button', { name: 'Analyze & Convert' }).click();
    await expect(importerSection.getByText(/Source:\s*shinken-2\.x/i)).toBeVisible();
    await expect(importerSection.getByTestId('migrated-cfg-output')).toContainText(
      'builtin://check_icmp',
    );
    try {
      await importerSection.getByRole('button', { name: 'Import into Live Arbiter' }).click();
      await expect(
        importerSection.getByText(/Imported converted configuration into packs\/imported-legacy\.cfg/i),
      ).toBeVisible();
    } finally {
      // Remove the imported file so the demo stack stays idempotent across repeated E2E runs.
      const origin = new URL(page.url()).origin;
      await page.request.delete('/api/v1/config/file?path=packs%2Fimported-legacy.cfg', {
        headers: { Origin: origin },
      });
    }

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});

test.describe('Operations, Packs, Discovery, Livestatus, Users & Audit', () => {
  test('exercises packs, operations maintenance, livestatus, discovery, users CRUD, and audit log', async ({
    page,
  }) => {
    const { consoleErrors, pageErrors } = attachErrorCollector(page);
    await loginAs(page, 'admin', 'fushinban-admin');

    // Monitoring Packs
    await page.getByRole('link', { name: 'Monitoring Packs' }).click();
    await expect(page.getByRole('heading', { name: 'Monitoring Packs' })).toBeVisible();
    for (const packName of PACK_NAMES) {
      await expect(page.getByTestId(`pack-card-${packName}`)).toBeVisible();
    }
    const httpPackCard = page.getByTestId('pack-card-http');
    await httpPackCard.getByRole('button', { name: /Preview \.cfg files/i }).click();
    await expect(httpPackCard.locator('pre')).toBeVisible();
    await httpPackCard.getByRole('button', { name: /Install Pack|Reinstall Pack/i }).click();
    await expect(page.getByText(/Installed pack http/i)).toBeVisible();

    // Operations (Contact Downtime, Raw Pipe, Maintenance Prune)
    await page.getByRole('link', { name: 'Operations' }).click();
    const dtNote = `E2E silence ${Date.now()}`;
    await page.getByLabel('Contact Name').fill('oncall-sre');
    await page.getByLabel('Comment').fill(dtNote);
    await page.getByRole('button', { name: 'Schedule Contact Downtime' }).click();
    const dtRow = page.locator('tr', { hasText: dtNote }).first();
    await expect(dtRow).toBeVisible();
    await dtRow.getByRole('button', { name: 'Cancel' }).click();
    await expect(dtRow.getByText('CANCELLED')).toBeVisible();

    await page.getByRole('button', { name: 'Force Host Check' }).click();
    await page.getByRole('button', { name: 'Execute Command' }).click();
    await expect(page.getByText('FORCE_CHECK', { exact: true })).toBeVisible();

    await expect(page.getByText('perfdata_points')).toBeVisible();
    await page.getByRole('button', { name: 'Run Rollup & Prune Now' }).click();
    await page.getByRole('dialog').getByRole('button', { name: 'Confirm Rollup & Prune' }).click();
    await expect(page.getByText(/Maintenance complete/i)).toBeVisible();

    // Livestatus
    await page.getByRole('link', { name: 'Livestatus' }).click();
    await page.getByRole('button', { name: 'Root Problem Hosts' }).click();
    await expect(page.getByRole('cell', { name: 'payment-gw-01' })).toBeVisible();

    // Discovery
    await page.getByRole('link', { name: 'Discovery' }).click();
    await page.getByLabel(/Targets/i).fill('127.0.0.1');
    const pagePort = new URL(page.url()).port;
    const discoveryPorts =
      process.env.FUSHINBAN_E2E_DISCOVERY_PORT ||
      (pagePort && pagePort !== '8090' ? `8090,${pagePort}` : '8090');
    await page.getByLabel(/TCP Ports/i).fill(discoveryPorts);
    await page.getByRole('button', { name: 'Run Scan' }).click();
    await expect(page.getByText(/1 host found/i)).toBeVisible({ timeout: 15_000 });
    await page.getByRole('button', { name: 'Validate in Sandbox' }).click();
    await expect(page.getByText(/Sandbox Valid/i)).toBeVisible();

    // Users CRUD
    await page.getByRole('link', { name: 'Users & RBAC' }).click();
    const tempUser = `e2e_user_${randomUUID().slice(0, 8)}`;
    await page.getByRole('button', { name: 'New User' }).click();
    const createDialog = page.getByRole('dialog');
    await createDialog.getByLabel('Username').fill(tempUser);
    await createDialog.getByLabel('Display Name').fill('E2E Temp User');
    await createDialog.getByLabel('Role').selectOption('viewer');
    await createDialog.getByLabel('Password').fill('e2e-password-123');
    await createDialog.getByRole('button', { name: 'Create User' }).click();

    const userRow = page.locator('tr', { hasText: tempUser }).first();
    try {
      await expect(userRow).toBeVisible();

      await userRow.getByRole('button', { name: 'Edit' }).click();
      const editDialog = page.getByRole('dialog');
      await editDialog.getByLabel('Role').selectOption('operator');
      await editDialog.getByLabel('Display Name').fill('E2E Updated Operator');
      await editDialog.getByRole('button', { name: 'Save Changes' }).click();
      await expect(userRow.getByText('E2E Updated Operator')).toBeVisible();
    } finally {
      if ((await userRow.count()) > 0) {
        await userRow.getByRole('button', { name: 'Delete' }).click();
        await page.getByRole('dialog').getByRole('button', { name: 'Confirm Delete' }).click();
        await expect(page.locator('tr', { hasText: tempUser })).toHaveCount(0);
      }
    }

    // History & Audit
    await page.getByRole('link', { name: 'History & Audit' }).click();
    await page.getByRole('tab', { name: 'Audit Log' }).click();
    await expect(page.getByText('RAW_EXTERNAL_COMMAND').first()).toBeVisible();

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});

test.describe('Nagios Classic Web UI & JSON CGIs', () => {
  test('reuses Web Console session cookie across /nagios/ pages, cmd.cgi, and statusjson.cgi with JS-safe IDs', async ({
    page,
  }) => {
    const { consoleErrors, pageErrors } = attachErrorCollector(page);
    await loginAs(page, 'admin', 'fushinban-admin');

    await expect(page.getByRole('link', { name: /Nagios Classic UI/i })).toHaveAttribute(
      'href',
      '/nagios/cgi-bin/tac.cgi',
    );

    // Classic Tactical Overview & Service Status reuse the HttpOnly session cookie directly.
    await page.goto('/nagios/cgi-bin/tac.cgi');
    await expect(page.locator('body')).toContainText(/Tactical Status Overview/i);
    await expect(page.locator('body')).toContainText(/Logged in as admin/i);

    await page.goto('/nagios/cgi-bin/status.cgi?host=all');
    await expect(page.locator('body')).toContainText('web-01');

    // Submit a host comment via the classic cmd.cgi HTML form.
    const marker = `E2E-NagiosCGI-${Date.now()}`;
    await page.goto('/nagios/cgi-bin/cmd.cgi?cmd_typ=1&host=web-01');
    await page.locator('input[name="com_data"]').fill(marker);
    await page.locator('input[type="submit"]').click();
    await expect(page.locator('body')).toContainText(/successfully submitted/i);

    // Query statusjson.cgi and verify the comment appears with a JS-safe numeric comment_id.
    let commentId: number | null = null;
    await expect
      .poll(
        async () => {
          const res = await page.request.get(
            '/nagios/cgi-bin/statusjson.cgi?query=commentlist&details=true',
          );
          if (!res.ok()) return null;
          const body = (await res.json()) as {
            result: { type_code: number };
            data?: { commentlist?: Record<string, { comment_id: number; comment_data: string }> };
          };
          if (body.result.type_code !== 0) return null;
          for (const [key, item] of Object.entries(body.data?.commentlist ?? {})) {
            if (item.comment_data === marker) {
              expect(Number.isSafeInteger(item.comment_id)).toBe(true);
              expect(String(item.comment_id)).toBe(key);
              commentId = item.comment_id;
              return item.comment_id;
            }
          }
          return null;
        },
        { timeout: 10_000 },
      )
      .not.toBeNull();

    // Delete the comment using the parsed JS number comment_id via POST cmd.cgi (HTTP 200).
    const origin = new URL(page.url()).origin;
    const delRes = await page.request.post('/nagios/cgi-bin/cmd.cgi', {
      headers: { Origin: origin },
      form: { cmd_typ: '2', cmd_mod: '2', com_id: String(commentId) },
    });
    expect(delRes.status()).toBe(200);

    // Deleting the same comment a second time must return 404 (not 502 Bad Gateway).
    const delAgain = await page.request.post('/nagios/cgi-bin/cmd.cgi', {
      headers: { Origin: origin },
      form: { cmd_typ: '2', cmd_mod: '2', com_id: String(commentId) },
    });
    expect(delAgain.status()).toBe(404);

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});

test.describe('Narrow screens', () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test('shows the lists as cards that fit the screen and can still be sorted', async ({ page }) => {
    await loginAs(page, 'admin', 'fushinban-admin');
    for (const path of ['/hosts', '/services', '/history', '/downtimes']) {
      await page.goto(path);
      await expect(page.locator('table.card-table tbody tr').first()).toBeVisible();
      await expect(page.locator('table.card-table thead')).toBeHidden();
      const overflow = await page
        .locator('table.card-table')
        .evaluate((table) => table.scrollWidth - (table.parentElement?.clientWidth ?? 0));
      expect(overflow, path).toBeLessThanOrEqual(0);
    }

    await page.goto('/hosts');
    await page.getByLabel('Sort by').selectOption('name');
    await expect(page).toHaveURL(/\?sort=name$/);
    await expect(page.locator('table.card-table tbody a').first()).toHaveText('business-services');

    // The last card can be reached: the virtual list measures cards, not one-line rows.
    await page.getByTestId('hosts-virtual-scroll').evaluate(async (el) => {
      el.scrollIntoView({ block: 'end' });
      for (let i = 0; i < 20; i++) {
        el.scrollTop = el.scrollHeight;
        await new Promise((resolve) => requestAnimationFrame(resolve));
      }
    });
    await expect(page.getByRole('link', { name: 'web-02' })).toBeInViewport();
  });
});
