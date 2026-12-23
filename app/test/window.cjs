// Bedient die installierte App unter Windows wie ein Mensch: anmelden, hochladen, löschen.
const { chromium } = require('playwright-core');
const fs = require('fs');
const [folder, out] = process.argv.slice(2);

(async () => {
  let browser;
  for (let i = 0; !browser; i++) {
    try { browser = await chromium.connectOverCDP('http://127.0.0.1:9222'); }
    catch (e) { if (i > 40) throw e; await new Promise(r => setTimeout(r, 1000)); }
  }
  let page;
  for (let i = 0; !page; i++) {
    page = browser.contexts()[0].pages()[0];
    if (i > 30) throw new Error('Die App hat keine Seite geöffnet');
    await new Promise(r => setTimeout(r, 1000));
  }
  const shot = n => page.screenshot({ path: `${out}/${n}.png` });
  try {
    await page.waitForSelector('#password:visible');
    if (!await page.evaluate(() => typeof window.runtime?.OnFileDrop === 'function' && typeof window.runtime?.ClipboardSetText === 'function')) throw new Error('Fenster-Funktionen fehlen');
    await page.fill('#password', 'test-passwort-123');
    await page.click('#loginForm button');
    await page.waitForSelector('#drop:visible');
    await page.evaluate(p => choose([p]), folder);
    await page.waitForFunction(() => /Dateien?,/.test(document.querySelector('#chosenInfo').textContent));
    await shot('auswahl');
    await page.click('#toCloudflare');
    await page.waitForSelector('.job p.ok', { timeout: 60000 });
    await page.click('text=Link kopieren');
    await page.waitForSelector('text=Kopiert');
    await shot('fertig');
    const state = JSON.parse(fs.readFileSync(process.env.APPDATA + '/LaserUploadApp/state.json', 'utf8'));
    if (!state.token || Buffer.from(state.token, 'base64').length < 100) throw new Error('Anmeldung ist nicht mit DPAPI geschützt');
    await page.click('.job .danger');
    await page.click('#askYes');
    await page.waitForFunction(() => !document.querySelector('.job'), null, { timeout: 30000 });
    console.log('Fenster-Test bestanden');
    // Auch im Protokoll, damit das Bild ohne Anmeldung bei GitHub lesbar ist.
    console.log('BILD ' + (await page.screenshot({ type: 'jpeg', quality: 40 })).toString('base64'));
  } catch (e) { await shot('fehler').catch(() => {}); throw e; }
  process.exit(0);
})().catch(e => { console.error(e); process.exit(1); });
