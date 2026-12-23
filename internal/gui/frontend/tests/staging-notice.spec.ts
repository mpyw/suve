import { test, expect, type Page } from './fixtures/coverage';
import {
  setupWailsMocks,
  clickItemByName,
  createStagedForExportState,
  navigateTo,
  waitForItemList,
  type MockState,
} from './fixtures/wails-mock';

// #1169: a staging write without effect must not look like one that staged the
// change. #1173: neither must an export that could not clear the staging area.

const notice = (page: Page) => page.getByTestId('staging-notice');

async function open(page: Page, state: Partial<MockState>) {
  await setupWailsMocks(page, state);
  await page.goto('/');
  await waitForItemList(page);
}

test.describe('Staging notice', () => {
  test('a parameter edit without a change says that nothing was staged', async ({ page }) => {
    await open(page, { stagingOutcome: { skipped: true } });
    await clickItemByName(page, '/app/config');
    await page.getByRole('button', { name: 'Edit' }).click();
    await page.getByRole('button', { name: 'Stage' }).click();

    await expect(page.locator('.modal-backdrop')).not.toBeVisible();
    await expect(notice(page)).toContainText('/app/config: No change — it matches the current one; nothing staged.');

    await notice(page).getByRole('button', { name: 'Dismiss' }).click();
    await expect(notice(page)).toHaveCount(0);
  });

  test('a secret edit back to the current value says that it was unstaged', async ({ page }) => {
    await open(page, { stagingOutcome: { unstaged: true } });
    await navigateTo(page, 'Secret');
    await clickItemByName(page, 'my-secret');
    await page.getByRole('button', { name: 'Edit' }).click();
    await page.getByRole('button', { name: 'Stage' }).click();

    await expect(notice(page)).toContainText('my-secret: Reverted to the base value — change auto-unstaged.');
  });

  test('deleting a staged create says that nothing is left to delete', async ({ page }) => {
    await open(page, { stagingOutcome: { unstaged: true } });
    await clickItemByName(page, '/app/config');
    await page.getByRole('button', { name: 'Delete' }).click();
    await page.getByRole('button', { name: 'Stage Delete' }).click();

    await expect(notice(page)).toContainText('/app/config: Removed the staged create — nothing left to delete.');
  });

  test('a change that is staged shows no notice', async ({ page }) => {
    await open(page, {});
    await clickItemByName(page, '/app/config');
    await page.getByRole('button', { name: 'Edit' }).click();
    await page.locator('#param-value').fill('edited-value');
    await page.getByRole('button', { name: 'Stage' }).click();

    await expect(page.locator('.modal-backdrop')).not.toBeVisible();
    await expect(notice(page)).toHaveCount(0);
  });

  test('an export that could not clear the staging area says so', async ({ page }) => {
    await setupWailsMocks(page, { ...createStagedForExportState(), stagingExportClearError: 'disk full' });
    await page.goto('/');
    await navigateTo(page, 'Staging');
    await page.waitForSelector('.entry-item');
    await page.getByRole('button', { name: /Export \/ Import/ }).click();
    await page.getByTestId('export-param').click();
    await page.locator('.modal button[type="submit"]').click();
    await page.getByRole('button', { name: /Continue without encryption/ }).click();

    await expect(page.locator('.modal-title')).toHaveText(/Export Complete/);
    await expect(page.getByTestId('export-clear-error')).toContainText('still staged');
    await expect(page.getByTestId('export-clear-error')).toContainText('disk full');
  });
});
