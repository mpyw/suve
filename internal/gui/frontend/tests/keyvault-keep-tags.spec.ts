import { test, expect, type Page } from './fixtures/coverage';
import {
  setupWailsMocks,
  createAzureState,
  clickItemByName,
  getBindingArgs,
  navigateTo,
  recordBindingArgs,
  waitForItemList,
} from './fixtures/wails-mock';

// #1180: a new Key Vault version gets the tags and the content type of the current
// one unless the user clears this box. The other services have no such choice.

const keepTags = (page: Page) => page.getByRole('checkbox', { name: 'Keep tags and content type' });
const immediate = (page: Page) => page.getByRole('checkbox', { name: 'Apply immediately' });

async function openEdit(page: Page, service: string, item: string) {
  await page.goto('/');
  await waitForItemList(page);
  await navigateTo(page, service);
  await clickItemByName(page, item);
  await page.getByRole('button', { name: 'Edit' }).click();
}

// The mock starts Azure without staged changes, so stage one through the open form.
async function stageEdit(page: Page) {
  await page.locator('.modal-form textarea').fill('changed');
  await page.getByRole('button', { name: 'Stage', exact: true }).click();
  await expect(page.locator('.modal-form')).toHaveCount(0);
}

test.describe('Key Vault: keep tags on update', () => {
  test('an immediate edit keeps the tags unless the box is cleared', async ({ page }) => {
    await setupWailsMocks(page, createAzureState());
    await recordBindingArgs(page, ['SecretUpdate']);
    await openEdit(page, 'Key Vault', 'kv-secret');

    // Staging leaves the choice to the apply.
    await expect(immediate(page)).not.toBeChecked();
    await expect(keepTags(page)).toHaveCount(0);

    await immediate(page).check();
    await expect(keepTags(page)).toBeChecked();
    await keepTags(page).uncheck();
    await page.getByRole('button', { name: 'Save' }).click();
    await expect(page.locator('.modal-form')).toHaveCount(0);

    // The box is checked again in the next edit.
    await page.getByRole('button', { name: 'Edit' }).click();
    await expect(keepTags(page)).toBeChecked();
    await page.getByRole('button', { name: 'Save' }).click();
    await expect(page.locator('.modal-form')).toHaveCount(0);

    expect((await getBindingArgs(page, 'SecretUpdate')).map((args) => args[3])).toEqual([true, false]);
  });

  test('a new secret has no tags to keep', async ({ page }) => {
    await setupWailsMocks(page, createAzureState());
    await page.goto('/');
    await waitForItemList(page);
    await navigateTo(page, 'Key Vault');
    await page.getByRole('button', { name: '+ New' }).click();
    await immediate(page).check();
    await expect(keepTags(page)).toHaveCount(0);
  });

  test('AWS Secrets Manager has no such choice', async ({ page }) => {
    await setupWailsMocks(page);
    await openEdit(page, 'Secrets Manager', 'my-secret');
    await immediate(page).check();
    await expect(keepTags(page)).toHaveCount(0);
  });

  for (const all of [true, false]) {
    for (const keep of [true, false]) {
      test(`${all ? 'Apply All' : 'a Key Vault apply'} ${keep ? 'keeps' : 'drops'} the tags`, async ({ page }) => {
        const binding = all ? 'StagingApplyAll' : 'StagingApply';
        await setupWailsMocks(page, createAzureState());
        await recordBindingArgs(page, [binding]);
        await openEdit(page, 'Key Vault', 'kv-secret');
        await stageEdit(page);
        await navigateTo(page, 'App Configuration');
        await clickItemByName(page, 'app/config/key');
        await page.getByRole('button', { name: 'Edit' }).click();
        await stageEdit(page);
        await navigateTo(page, 'Staging');

        if (all) {
          await page.getByRole('button', { name: 'Apply All' }).click();
          await expect(page.getByText('Keep tags and content type (Key Vault)')).toBeVisible();
        } else {
          // App Configuration keeps its tags either way.
          const apply = (heading: string) =>
            page.locator('.section').filter({ has: page.getByRole('heading', { name: heading }) }).getByRole('button', { name: 'Apply', exact: true });
          await apply('App Configuration').click();
          await expect(keepTags(page)).toHaveCount(0);
          await page.getByRole('button', { name: 'Cancel' }).click();
          await apply('Key Vault').click();
        }

        await expect(keepTags(page)).toBeChecked();
        if (!keep) await keepTags(page).uncheck();
        await page.locator('.form-actions').getByRole('button', { name: 'Apply', exact: true }).click();
        await expect(page.getByRole('button', { name: 'Close' }).last()).toBeVisible();

        expect(await getBindingArgs(page, binding)).toEqual([all ? [false, !keep] : ['secret', false, !keep]]);
      });
    }
  }
});
