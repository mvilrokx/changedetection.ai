import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const fakeClaude = 'http://127.0.0.1:18080';
const question = 'Is the e2e product in stock?';
const productURL = 'http://shop.e2e.test/e2e-product.html';

// nginx serves the live copy at productURL (e2e/nginx.conf), so the committed page never changes.
const committedPage = join(__dirname, '..', 'testpages', 'e2e-product.html');
const livePage = join(__dirname, '..', 'testpages', 'e2e-product.live.html');

type Step = { text: string; live: boolean };

// What the test keeps on the page's window.
declare global {
  interface Window {
    // Set by mark().
    e2eMark?: boolean;
    // Set by the test's init script, before the page's own scripts run.
    e2eSteps: Step[];
  }
}

function setStock(stock: 'Sold out' | 'In stock') {
  const soldOut = '<span id="stock">Sold out</span>';
  const page = readFileSync(committedPage, 'utf8');
  if (!page.includes(soldOut)) {
    throw new Error(`${committedPage} has no ${soldOut}`);
  }
  writeFileSync(livePage, page.replace(soldOut, `<span id="stock">${stock}</span>`));
}

// A reload or a navigation would lose the mark, so a page that still has it was updated in place.
async function mark(page: Page) {
  await page.evaluate(() => {
    window.e2eMark = true;
  });
}

async function expectStillMarked(page: Page) {
  expect(await page.evaluate(() => window.e2eMark), 'the page was reloaded').toBe(true);
}

// fakeclaude's GET /notifications: the body of every notification it has received.
async function notifications(request: APIRequestContext): Promise<string[]> {
  const response = await request.get(`${fakeClaude}/notifications`);
  return (await response.json()) as string[];
}

test('a monitor explores, starts, sees a change and notifies', async ({ page, request }) => {
  // Chrome reports each thing the Content Security Policy blocks as a console error. Datastar's expressions must all
  // run under the policy, so the test fails on any of them.
  const blocked: string[] = [];
  page.on('console', (msg) => {
    if (msg.type() === 'error' && msg.text().includes('Content Security Policy')) blocked.push(msg.text());
  });

  // The monitor page swaps the feed out once the exploration ends, so record each step as it appears, and whether it
  // came over the live stream rather than in the page's first HTML.
  await page.addInitScript(() => {
    const steps: Step[] = [];
    window.e2eSteps = steps;
    new MutationObserver((mutations) => {
      const live = document.readyState !== 'loading';
      for (const m of mutations) {
        for (const node of m.addedNodes) {
          if (!(node instanceof Element)) continue;
          const texts = node.matches('.feed-text') ? [node] : Array.from(node.querySelectorAll('.feed-text'));
          for (const t of texts) steps.push({ text: t.textContent, live });
        }
      }
    }).observe(document, { childList: true, subtree: true });
  });

  await test.step('reset the notifications and the page', async () => {
    expect((await request.delete(`${fakeClaude}/notifications`)).ok()).toBe(true);
    setStock('Sold out');
  });

  await test.step('set the default notification URL', async () => {
    await page.goto('/settings');
    await page.getByLabel('Default notification URLs').fill('generic+http://fakeclaude:8080/notify');
    await page.locator('#app-settings').getByRole('button', { name: 'Save' }).click();
    await expect(page.locator('#app-settings-message')).toHaveText('Saved.');
  });

  await test.step('create a monitor and watch the exploration', async () => {
    await page.goto('/monitors/new');
    await page.getByLabel('Question').fill(question);
    await page.getByLabel('Page URL').fill(productURL);
    await page.getByRole('button', { name: 'Explore the page' }).click();
    await page.waitForURL(/\/monitors\/\d+$/);

    await expect(page.locator('#monitor-header').getByText('Waiting for review')).toBeVisible({ timeout: 90_000 });
    await expect(page.locator('#monitor-header .answer-text')).toContainText('Sold out');
    await expect(page.locator('#monitor-header .state-proposed')).toHaveText('No');
    const steps = await page.evaluate(() => window.e2eSteps);
    expect(steps.map((s) => s.text)).toEqual([`Opened ${productURL}`, "Read the page's text", 'Testing the recipe']);
    expect(steps.filter((s) => s.live).length, 'no step arrived over the live stream').toBeGreaterThan(0);
  });

  // The monitor page's URL ends in its id.
  const id = page.url().replace(/.*\//, '');

  await test.step('start monitoring', async () => {
    await mark(page);
    await page.getByRole('button', { name: 'Start monitoring' }).click();
    await expect(page.locator('#monitor-header').getByText('Active', { exact: true })).toBeVisible();
    await expectStillMarked(page);
  });

  await test.step('edit the condition in place', async () => {
    const condition = 'the e2e product can be bought';
    await page.getByRole('button', { name: 'Edit' }).click();
    await page.getByLabel('Notify me when').fill(condition);
    await page.getByRole('button', { name: 'Save condition' }).click();
    await expect(page.locator('#condition-message')).toContainText('Saved.');
    await expect(page.locator('#condition-text')).toHaveText(condition);
    await expect(page.locator('#condition-form')).toBeHidden();
    await expectStillMarked(page);
  });

  const row = page.locator(`#monitor-${id}`);

  // Each row's actions are in its menu.
  async function rowAction(name: string) {
    await row.locator('.menu > summary').click();
    await row.getByRole('button', { name }).click();
  }

  await test.step('change the page and check now', async () => {
    setStock('In stock');
    await page.goto('/');
    await mark(page);
    await rowAction('Check now');
    await expect(row.locator('.menu')).not.toHaveAttribute('open');
    await expect(row.locator('.state-yes')).toHaveText('Yes', { timeout: 60_000 });
    await expect(row).toContainText('In stock');
    await expectStillMarked(page);
  });

  await test.step('the notification arrives', async () => {
    await expect
      .poll(() => notifications(request), { timeout: 60_000 })
      .toEqual([expect.stringMatching(/In stock|Is the e2e product in stock\?/)]);
  });

  await test.step('delete the monitor', async () => {
    page.once('dialog', (dialog) => dialog.accept());
    await rowAction('Delete');
    await expect(row).toHaveCount(0);
  });

  expect(blocked, 'the Content Security Policy blocked something').toEqual([]);
});
