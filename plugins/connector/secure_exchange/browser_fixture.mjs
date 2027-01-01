// Actual synthetic browser fixture; no live browser/account access.
import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";

const { chromium } = await import(pathToFileURL(process.env.WICK_SECURE_EXCHANGE_PLAYWRIGHT).href);
const options = { headless: true, timeout: 15000 };
if (process.env.WICK_SECURE_EXCHANGE_CHROMIUM) {
  options.executablePath = process.env.WICK_SECURE_EXCHANGE_CHROMIUM;
  options.args = ["--no-zygote", "--single-process", "--disable-dev-shm-usage"];
}
console.log("Launching synthetic Chromium");
const browser = await chromium.launch(options);
try {
  console.log("Synthetic Chromium launched");
  const page = await browser.newPage({ viewport: { width: 375, height: 800 } });
  page.setDefaultTimeout(8000);
  const url = process.env.WICK_EXCHANGE_FIXTURE_URL + "/exchange/#";
  const pageErrors = [];
  page.on("pageerror", (error) => pageErrors.push(error.message));
  const ready = async () => {
    await page.waitForFunction(() => document.getElementById("ex-title").textContent === "Transfer ready");
  };
  await page.goto(url + process.env.WICK_EXCHANGE_FIXTURE_TEMPLATE);
  await page.locator("#ex-template").waitFor({ state: "visible" });
  console.log("Template UI ready");
  assert.equal(await page.locator("#ex-template").inputValue(), "ENV_KEY=\nOTHER=");
  await page.locator("#ex-send").click();
  await page.waitForFunction(() => document.getElementById("ex-status").dataset.error === "true");
  await page.locator("#ex-template").fill("ENV_KEY=dummy-key\nOTHER=hello world");
  await page.locator("#ex-template-toggle").click();
  assert.equal(await page.locator("#ex-template").getAttribute("data-masked"), "true");
  await page.locator("#ex-send").click();
  await ready();
  console.log("Template submitted");
  assert.equal(await page.locator("#ex-template").inputValue(), "");
  await page.goto(url + process.env.WICK_EXCHANGE_FIXTURE_FORM);
  await page.locator("#ex-field-0").waitFor({ state: "visible" });
  console.log("Form UI ready");
  assert.equal(await page.locator("#ex-field-0").getAttribute("type"), "password");
  assert.equal(await page.locator("#ex-field-0").getAttribute("data-private"), "true");
  assert.equal(await page.locator("#ex-field-0").getAttribute("required"), "");
  assert.equal(await page.locator("#ex-field-0").getAttribute("autocomplete"), "off");
  assert.equal(await page.locator("#ex-field-0").inputValue(), "");
  await page.locator("#ex-send").click();
  await page.waitForFunction(() => document.getElementById("ex-status").dataset.error === "true");
  await page.getByLabel(/API key/).fill("dummy-secret");
  await page.getByLabel("Notes").fill("line one\nline two");
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
  await page.locator("#ex-send").click();
  await ready();
  console.log("Form submitted");
  assert.equal(await page.locator("#ex-fields input").count(), 0);
  assert.deepEqual(pageErrors, []);
  console.log("Actual browser template and masked form fixture passed");
} finally {
  await browser.close();
}
