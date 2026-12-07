import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import console from "node:console";
import { randomBytes } from "node:crypto";
import { readFile } from "node:fs/promises";
import process from "node:process";
import { setTimeout as delay } from "node:timers/promises";
import { fileURLToPath, URL } from "node:url";
import { chromium, expect, request } from "@playwright/test";
import { checkInboundReplay } from "./educational-inbound.mjs";

const [, , flag, project] = process.argv;
assert.ok(flag === "--project" && /^of-acceptance-[a-z0-9][a-z0-9-]*$/.test(project || ""),
  "Usage: node frontend/e2e/educational-acceptance.mjs --project of-acceptance-<unique-id>");
const fixture = (name) => fileURLToPath(new URL("../../testdata/educational/" + name, import.meta.url));

function docker(...args) {
  return execFileSync("docker", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
}

function findService(service) {
  const id = docker("ps", "--filter", `label=com.docker.compose.project=${project}`,
    "--filter", `label=com.docker.compose.service=${service}`, "--format", "{{.ID}}");
  assert.match(id, /^[0-9a-f]{12,64}$/, `Expected one running ${service} in ${project}`);
  return id;
}

const identity = findService("identity-service");
const postgres = findService("postgres");
const frontend = findService("frontend");
const port = JSON.parse(docker("inspect", "--format", '{{json (index .NetworkSettings.Ports "80/tcp")}}', frontend));
assert.ok(port?.length === 1 && port[0].HostIp === "127.0.0.1", "The acceptance frontend must bind to IPv4 loopback");
const baseURL = `http://127.0.0.1:${port[0].HostPort}`;
const apiOptions = { baseURL, extraHTTPHeaders: { Origin: baseURL, "X-Requested-With": "fetch" } };

function query(sql) {
  return docker("exec", postgres, "sh", "-ec",
    'exec psql -X -At -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "$1"', "sh", sql);
}

async function json(responsePromise) {
  const response = await responsePromise;
  assert.ok(response.ok(), `${new URL(response.url()).pathname} returned HTTP ${response.status()}`);
  return response.json();
}

async function acceptInvite(client, token) {
  await json(client.post("/api/v1/auth/invite", { data: { token, password: randomBytes(24).toString("base64url") } }));
}

async function addCompany(admin, name, slug) {
  return json(admin.post("/api/v1/companies", { data: { name, login_slug: slug } }));
}

async function addUser(admin, client, company, role, login) {
  const result = await json(admin.post(`/api/v1/companies/${company.id}/users`, { data: { role, login } }));
  await acceptInvite(client, result.invite_url.split("/").pop());
}

async function verifyCompanyUI(browserContext) {
  const page = await browserContext.newPage();
  const expected = "Учебная компания CRUD";
  const slug = "educational-crud";
  const sql = "SELECT name, matching_mode, disabled_at IS NOT NULL FROM companies WHERE login_slug = 'educational-crud'";
  await page.goto("/companies");
  const nameInput = page.getByRole("textbox", { name: "Название", exact: true });
  const slugInput = page.getByRole("textbox", { name: "Адрес входа, латиницей" });
  const create = page.getByRole("button", { name: "Создать", exact: true });
  await nameInput.fill(expected);
  await slugInput.fill(slug);
  await browserContext.setOffline(true);
  await create.click();
  await expect(page.getByRole("alert")).toBeVisible();
  await expect(nameInput).toHaveValue(expected);
  await expect(slugInput).toHaveValue(slug);
  assert.equal(query(sql), "");
  await browserContext.setOffline(false);
  console.log("PASS offline save: error displayed; both inputs retained; SQL returned zero rows");

  await create.click();
  const card = page.getByRole("listitem").filter({ hasText: expected });
  await expect(card).toBeVisible();
  assert.equal(query(sql), expected + "|standard|f");
  await card.getByText("Умное сопоставление", { exact: true }).click();
  await expect(card.locator('input[value="smart"]')).toBeChecked();
  assert.equal(query(sql), expected + "|smart|f");
  await card.getByRole("button", { name: "Выключить" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Выключить", exact: true }).click();
  await expect(card.getByText("выключена", { exact: true })).toBeVisible();
  assert.equal(query(sql), expected + "|smart|t");
  console.log("PASS 1 CRUD: UI + SQL standard/active → smart/active → smart/disabled");

  docker("restart", identity);
  await expect.poll(() => docker("inspect", "--format", "{{.State.Health.Status}}", identity),
    { timeout: 90000, intervals: [1000] }).toBe("healthy");
  await page.reload();
  await expect(card.getByText("выключена", { exact: true })).toBeVisible();
  assert.equal(query(sql), expected + "|smart|t");
  console.log("PASS 3 backend restart: prior session opens company; SQL persists smart/disabled");
}

async function uploadOrder(page) {
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Загрузите файлы" })).toBeVisible();
  await page.getByLabel("Таблица продаж из 1С").setInputFiles(fixture("source.xlsx"));
  await page.getByLabel("Бланк", { exact: true }).setInputFiles(fixture("blank.xlsx"));
  const [created] = await Promise.all([
    page.waitForResponse((response) => new URL(response.url()).pathname === "/api/v1/jobs/order-fill" &&
      response.request().method() === "POST"),
    page.getByRole("button", { name: "Обработать" }).click(),
  ]);
  return json(created);
}

async function awaitStatus(client, url, expected) {
  let lastStatus;
  for (let attempt = 0; attempt < 120; attempt += 1) {
    const job = await json(client.get(url));
    lastStatus = job.status;
    if (lastStatus === expected) return;
    assert.notEqual(lastStatus, "failed", job.error?.message || job.error_message || "Job failed");
    await delay(500);
  }
  throw new Error(`Expected ${expected}, last server status: ${lastStatus}`);
}

async function verifyOrderAndAccess(browser, admin, clientA, clientB, owner) {
  const companyA = await addCompany(admin, "Учебная компания А", "educational-company-a");
  const companyB = await addCompany(admin, "Учебная компания Б", "educational-company-b");
  await addUser(admin, clientA, companyA, "purchaser", "educational-a");
  await addUser(admin, clientB, companyB, "purchaser", "educational-b");
  await addUser(admin, owner, companyA, "company_owner", "educational-owner");
  await checkInboundReplay({ admin, owner, companyId: companyA.id, project, baseURL });

  const page = await browser.newPage({ baseURL, storageState: await clientA.storageState() });
  page.setDefaultTimeout(30000);
  const job = await uploadOrder(page);
  const url = "/api/v1/jobs/" + job.id;
  await awaitStatus(clientA, url, "needs_review");
  await expect(page.getByRole("columnheader", { name: "Товар" })).toBeVisible({ timeout: 60000 });
  const report = await json(clientA.get(url + "/report"));
  assert.equal(report.rows.length, 1);
  assert.equal(report.rows[0].source_article, "A100");
  assert.equal(report.rows[0].inserted, 10);

  // The same actions are exercised first as company B, then as the owner of the order.
  assert.equal((await clientB.get(url + "/report")).status(), 404);
  assert.equal((await clientB.post(url + "/edits", { data: { edits: [] } })).status(), 404);
  assert.equal((await json(clientA.get(url))).status, "needs_review");
  console.log("PASS 6 access: B read/edit HTTP 404/404; A reads own report and state stays needs_review");

  await page.getByRole("button", { name: "Проверить файлы" }).click();
  const download = page.getByRole("button", { name: "Скачать файлы" });
  const warning = page.getByRole("button", { name: "Продолжить проверку" });
  await expect(warning.or(download)).toBeVisible({ timeout: 60000 });
  if (await warning.isVisible()) await warning.click();
  await expect(download).toBeEnabled({ timeout: 60000 });
  const [downloads] = await Promise.all([
    Promise.all(["source", "blank"].map((stem) => page.waitForEvent("download", {
      predicate: (item) => item.suggestedFilename().startsWith(stem),
      timeout: 60000,
    }))),
    download.click(),
  ]);
  for (const file of downloads) assert.equal(await file.failure(), null);
  await awaitStatus(clientA, url, "completed");
  const { files } = await json(clientA.get(url + "/files"));
  assert.equal(files.length, 2);
  assert.deepEqual(downloads.map((file) => file.suggestedFilename()).sort(), files.map((file) => file.name).sort());
  const blank = files.find((file) => file.label === "Скачать заполненный бланк");
  assert.ok(blank);
  const blankDownload = downloads.find((item) => item.suggestedFilename() === blank.name);
  const result = execFileSync("python3", [fixture("check_result.py")], {
    input: await readFile(await blankDownload.path()), encoding: "utf8",
  });
  await page.close();
  console.log("PASS order_fill: Chromium upload → review → preview → two Excel downloads;", result.trim());
}

async function main() {
  assert.equal(query("SELECT count(*) FROM companies"), "0", "Use a fresh dedicated educational database");
  const invite = docker("logs", identity).match(/\/invite\/([A-Za-z0-9_-]+)/);
  assert.ok(invite, "Start a fresh local Compose project with its bootstrap invitation");
  const browser = await chromium.launch();
  const browserContext = await browser.newContext(apiOptions);
  const clients = [];
  try {
    await acceptInvite(browserContext.request, invite[1]);
    const emptyName = await browserContext.request.post("/api/v1/companies", {
      data: { name: "", login_slug: "educational-empty-name" },
    });
    assert.equal(emptyName.status(), 400);
    assert.equal(query("SELECT count(*) FROM companies WHERE login_slug = 'educational-empty-name'"), "0");
    console.log("PASS 2 validation: empty required company name returned HTTP 400; SQL row count 0");
    await verifyCompanyUI(browserContext);
    for (let i = 0; i < 3; i += 1) clients.push(await request.newContext(apiOptions));
    await verifyOrderAndAccess(browser, browserContext.request, ...clients);
  } finally {
    await Promise.all(clients.map((client) => client.dispose()));
    await browser.close();
  }
}

await main();
