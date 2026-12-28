// Screenshot of a Frigate page. Run it through with-frigate-token.sh:
//   with-frigate-token.sh -- node screenshot.mjs [PATH] [FILE]
// Needs Playwright: npm install --no-save playwright && npx playwright install chromium
import { createRequire } from 'node:module';
import { join } from 'node:path';

const { SITE_TOKEN, SITE_BASE } = process.env;
if (!SITE_TOKEN || !SITE_BASE) throw new Error('run this through with-frigate-token.sh');
const [path = '/', file = 'frigate.png'] = process.argv.slice(2);
// Playwright is looked up in the current directory, not beside this script.
const { chromium } = createRequire(join(process.cwd(), 'x.js'))('playwright');

const browser = await chromium.launch();
try {
  // The token goes on every request, also on Frigate's WebSocket, so no other site may be reached.
  const context = await browser.newContext({
    viewport: { width: 1280, height: 800 },
    extraHTTPHeaders: { authorization: `Bearer ${SITE_TOKEN}` },
  });
  await context.route(
    (url) => url.origin !== SITE_BASE,
    (route) => route.abort(),
  );
  const page = await context.newPage();
  await page.goto(SITE_BASE + path, { waitUntil: 'load' });
  if (new URL(page.url()).origin !== SITE_BASE) throw new Error(`ended up at ${new URL(page.url()).origin}, not in Frigate`);
  await page.waitForFunction(() => document.querySelector('#root')?.innerText.trim(), undefined, { timeout: 20000 });
  await page.waitForTimeout(1500);
  await page.screenshot({ path: file });
  console.log(`${await page.title()} ${page.url()} -> ${file}`);
} finally {
  await browser.close();
}
