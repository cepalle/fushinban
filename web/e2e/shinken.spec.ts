// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, test } from '@playwright/test';

const PACK_NAMES = ['http', 'kubernetes', 'linux', 'postgresql', 'redis', 'snmp-network'] as const;

test.describe('Shinken-Go v3 End-to-End Console Suite', () => {
  test('exercises full NOC workflow with zero console or uncaught page errors', async ({ page }) => {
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

    // 1. Login (admin / shinken-admin)
    await page.goto('/login');
    await expect(page.getByRole('heading', { name: 'Shinken-Go' })).toBeVisible();
    await page.getByLabel('Username').fill('admin');
    await page.getByLabel('Password').fill('shinken-admin');
    await page.getByRole('button', { name: 'Sign in' }).click();

    // 2. Tactical Overview (11 hosts, 21 services, LIVE SSE)
    await expect(page.getByRole('heading', { name: 'Tactical Overview' })).toBeVisible();
    await expect(page.getByText('LIVE SSE')).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText(/\d+\s*\/\s*11/)).toBeVisible();
    await expect(page.getByText(/\d+\s*\/\s*21/)).toBeVisible();

    // 3. Root Problems (payment-gw-01 & suppressed impacts)
    await page.getByRole('link', { name: 'Root Problems' }).click();
    await expect(page.getByRole('heading', { name: 'Root Problems' })).toBeVisible();
    await expect(page.getByRole('link', { name: /payment-gw-01/ }).first()).toBeVisible();
    await expect(page.getByText(/Suppressed Downstream Impacts/i).first()).toBeVisible();

    // 4. Hosts & Host Detail (web-01 perfdata chart + ExtInfo + comment add/delete)
    await page.getByRole('link', { name: 'Hosts' }).click();
    await expect(page.getByRole('heading', { name: 'Hosts' })).toBeVisible();
    await page.getByRole('link', { name: 'web-01', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'web-01' })).toBeVisible();
    await expect(page.getByTestId('extinfo-section')).toBeVisible();
    // Wait for perfdata SVG chart to render
    await expect(page.locator('svg[viewBox="0 0 760 220"]')).toBeVisible({ timeout: 15_000 });

    // Add & delete operator comment on web-01
    const e2eComment = `E2E comment ${Date.now()}`;
    await page.getByRole('button', { name: 'Comment' }).click();
    await page.getByPlaceholder('Reason or ticket reference...').fill(e2eComment);
    await page.getByRole('button', { name: 'Submit' }).click();
    await expect(page.getByText(e2eComment)).toBeVisible();

    const commentCard = page.locator('div.rounded-xl', { hasText: e2eComment }).first();
    await commentCard.getByRole('button', { name: 'Delete Comment' }).click();
    await expect(page.getByText(e2eComment)).not.toBeVisible();

    // 5. Services & BP Rule (E-Commerce Storefront)
    await page.getByRole('link', { name: 'Services' }).click();
    await expect(page.getByRole('heading', { name: 'Services' })).toBeVisible();
    await page.getByLabel('BP Rules only').check();
    await page.getByRole('link', { name: 'E-Commerce Storefront' }).click();
    await expect(page.getByRole('heading', { name: 'E-Commerce Storefront' })).toBeVisible();
    await expect(page.getByText('Business Process Rule')).toBeVisible();
    await expect(page.getByTestId('extinfo-section')).toBeVisible();

    // 6. Topology (6 Daemons + Impact DAG SVG)
    await page.getByRole('link', { name: 'Topology & Graph' }).click();
    await expect(page.getByRole('heading', { name: 'Topology & Impact Graph' })).toBeVisible();
    for (const role of ['arbiter', 'scheduler', 'poller', 'reactionner', 'broker', 'receiver']) {
      await expect(page.getByRole('heading', { name: new RegExp(`^${role}$`, 'i') })).toBeVisible();
    }
    await page.getByRole('button', { name: 'Impact DAG' }).click();
    const dagSvg = page.locator('svg[viewBox^="0 0 970"]');
    await expect(dagSvg).toBeVisible();
    expect(await dagSvg.locator('rect').count()).toBeGreaterThan(5);

    // 7. Config (Object Browser w/ Notification Ways & Triggers + Validator Sandbox + Config File Editor edit & rollback)
    await page.getByRole('link', { name: 'Config & Validator' }).click();
    await expect(page.getByRole('heading', { name: 'Config & Validator' })).toBeVisible();

    // Compiled Object Browser: Notification Ways & Triggers tabs
    await page.getByRole('tab', { name: /Notification Ways/i }).click();
    await expect(page.getByText('pager-critical-24x7', { exact: true })).toBeVisible();
    await page.getByRole('tab', { name: /Triggers/i }).click();
    await expect(page.getByText('high-latency-annotate', { exact: true })).toBeVisible();

    // Validator Sandbox
    await page.getByRole('button', { name: 'Validate', exact: true }).click();
    await expect(page.getByText(/Valid configuration/i)).toBeVisible();

    // Config File Editor: edit existing .cfg file, verify revision diff, then rollback
    const editorSection = page.getByRole('region', { name: 'Config File Editor and Revisions' });
    await expect(editorSection).toBeVisible();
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

    const revisionCard = editorSection.locator('[data-testid^="config-revision-"]', { hasText: commitMsg }).first();
    await expect(revisionCard).toBeVisible();
    await revisionCard.getByRole('button', { name: 'Diff' }).click();
    await expect(revisionCard.getByText(markerComment)).toBeVisible();
    await revisionCard.getByRole('button', { name: 'Rollback' }).click();
    await expect(editorSection.getByText(/Rolled back/i)).toBeVisible();
    await expect(fileTextarea).not.toHaveValue(new RegExp(markerComment));

    // Legacy Shinken 2.x / Nagios Auto-Converter & Importer: analyze, convert & import live
    const importerSection = page.getByRole('region', { name: 'Legacy Config Importer and Auto-Converter' });
    await expect(importerSection).toBeVisible();
    await importerSection.getByRole('button', { name: 'Analyze & Convert' }).click();
    await expect(importerSection.getByText(/Source:\s*shinken-2\.x/i)).toBeVisible();
    const migratedOut = importerSection.getByTestId('migrated-cfg-output');
    await expect(migratedOut).toContainText('builtin://check_icmp');
    await expect(migratedOut).toContainText('bp_rule');
    await importerSection.getByRole('button', { name: 'Import into Live Arbiter' }).click();
    await expect(importerSection.getByText(/Imported converted configuration into packs\/imported-legacy\.cfg/i)).toBeVisible();
    await page.getByRole('tab', { name: /^Hosts/i }).click();
    await expect(page.getByRole('link', { name: 'legacy-app-01', exact: true })).toBeVisible({ timeout: 10_000 });

    // 8. Monitoring Packs (browse 6 packs & install/verify)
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
    await expect(httpPackCard.getByText('Installed', { exact: true })).toBeVisible();

    // 9. Operations (Contact Downtime create/cancel + Raw Nagios Command + Retention stats & Prune)
    await page.getByRole('link', { name: 'Operations' }).click();
    await expect(page.getByRole('heading', { name: /Operations & Maintenance/i })).toBeVisible();

    // Contact Downtime create & cancel
    const dtNote = `E2E silence ${Date.now()}`;
    await page.getByLabel('Contact Name').fill('oncall-sre');
    await page.getByLabel('Comment').fill(dtNote);
    await page.getByRole('button', { name: 'Schedule Contact Downtime' }).click();
    const dtRow = page.locator('tr', { hasText: dtNote }).first();
    await expect(dtRow).toBeVisible();
    await dtRow.getByRole('button', { name: 'Cancel' }).click();
    await expect(dtRow.getByText('CANCELLED')).toBeVisible();

    // Raw Nagios External Command
    await page.getByRole('button', { name: 'Force Host Check' }).click();
    await page.getByRole('button', { name: 'Execute Command' }).click();
    await expect(page.getByText('FORCE_CHECK')).toBeVisible();

    // PostgreSQL Retention stats & Prune
    await expect(page.getByText('perfdata_points')).toBeVisible();
    await expect(page.getByText('perfdata_hourly')).toBeVisible();
    await page.getByRole('button', { name: 'Run Rollup & Prune Now' }).click();
    await expect(page.getByText(/Maintenance complete/i)).toBeVisible();

    // 10. Livestatus (Root Problem Hosts)
    await page.getByRole('link', { name: 'Livestatus' }).click();
    await expect(page.getByRole('heading', { name: 'Livestatus Query Console' })).toBeVisible();
    await page.getByRole('button', { name: 'Root Problem Hosts' }).click();
    await expect(page.getByRole('cell', { name: 'payment-gw-01' })).toBeVisible();

    // 11. Discovery (scan 127.0.0.1:8090 + validate .cfg)
    await page.getByRole('link', { name: 'Discovery' }).click();
    await expect(page.getByRole('heading', { name: 'Network Discovery' })).toBeVisible();
    await page.getByLabel(/Targets/i).fill('127.0.0.1');
    await page.getByLabel(/TCP Ports/i).fill('8090');
    await page.getByRole('button', { name: 'Run Scan' }).click();
    await expect(page.getByText(/1 host found/i)).toBeVisible({ timeout: 15_000 });
    await page.getByRole('button', { name: 'Validate in Sandbox' }).click();
    await expect(page.getByText(/Sandbox Valid/i)).toBeVisible();

    // 12. Users RBAC CRUD
    await page.getByRole('link', { name: 'Users & RBAC' }).click();
    await expect(page.getByRole('heading', { name: /Users & RBAC/i })).toBeVisible();
    const tempUser = `e2e_user_${Date.now().toString().slice(-5)}`;
    await page.getByRole('button', { name: 'New User' }).click();
    const createDialog = page.getByRole('dialog');
    await createDialog.getByLabel('Username').fill(tempUser);
    await createDialog.getByLabel('Display Name').fill('E2E Temp User');
    await createDialog.getByLabel('Role').selectOption('viewer');
    await createDialog.getByLabel('Password').fill('e2e-password-123');
    await createDialog.getByRole('button', { name: 'Create User' }).click();

    const userRow = page.locator('tr', { hasText: tempUser }).first();
    await expect(userRow).toBeVisible();

    await userRow.getByRole('button', { name: 'Edit' }).click();
    const editDialog = page.getByRole('dialog');
    await editDialog.getByLabel('Role').selectOption('operator');
    await editDialog.getByLabel('Display Name').fill('E2E Updated Operator');
    await editDialog.getByRole('button', { name: 'Save Changes' }).click();
    await expect(userRow.getByText('E2E Updated Operator')).toBeVisible();
    await expect(userRow.getByText('operator', { exact: true })).toBeVisible();

    await userRow.getByRole('button', { name: 'Delete' }).click();
    const deleteDialog = page.getByRole('dialog');
    await deleteDialog.getByRole('button', { name: 'Confirm Delete' }).click();
    await expect(page.locator('tr', { hasText: tempUser })).toHaveCount(0);

    // 13. History & Audit
    await page.getByRole('link', { name: 'History & Audit' }).click();
    await expect(page.getByRole('heading', { name: /History & Audit/i })).toBeVisible();
    await page.getByRole('button', { name: 'Audit Log' }).click();
    await expect(page.getByText('RAW_EXTERNAL_COMMAND').first()).toBeVisible();

    // 14. Zero console errors & zero uncaught page errors
    expect(consoleErrors, `Console errors: ${consoleErrors.join('\n')}`).toEqual([]);
    expect(pageErrors, `Uncaught page errors: ${pageErrors.join('\n')}`).toEqual([]);
  });
});
