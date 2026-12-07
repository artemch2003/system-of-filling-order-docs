import { expect, test } from "@playwright/test";

const jobID = "workbook-job";
const jobPath = `/api/v1/jobs/${jobID}`;
const xlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet";

const workbookFile = (name, mimeType = xlsx) => ({ name, mimeType, buffer: Buffer.from(name) });

async function routeWorkbookTask(page, task, files, { hasPreviousExport = false } = {}) {
  const uploads = [];
  const submissions = [];
  const downloads = [];
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (path === "/api/v1/auth/me") {
      await route.fulfill({ json: {
        id: "user-1", login: "buyer", role: "purchaser", company_id: "company-1",
        company_name: "Тестовая компания", two_factor_enabled: true,
      } });
      return;
    }
    if (path === "/api/v1/jobs" && request.method() === "GET") {
      await route.fulfill({ json: { jobs: [] } });
      return;
    }
    if (path === "/api/v1/jobs/order-fill" && request.method() === "POST") {
      uploads.push(request.postDataBuffer().toString("utf8"));
      await route.fulfill({ status: 202, json: { id: jobID } });
      return;
    }
    if (path === jobPath) {
      await route.fulfill({ json: {
        id: jobID, type: task.kind, brand: "angiopharm", status: submissions.length ? "completed" : "needs_review",
      } });
      return;
    }
    if (path === `${jobPath}/report`) {
      await route.fulfill({ json: { workbook_task: task } });
      return;
    }
    if (path === `${jobPath}/edits` && request.method() === "POST") {
      submissions.push(request.postDataJSON());
      await route.fulfill({ json: { id: jobID, status: "finalizing" } });
      return;
    }
    if (path === `${jobPath}/files`) {
      await route.fulfill({ json: { files: hasPreviousExport || submissions.length ? files : [] } });
      return;
    }
    const download = files.find((file) => path === `${jobPath}/files/${file.id}`);
    if (download) {
      downloads.push(download.id);
      await route.fulfill({
        body: "mock workbook", contentType: xlsx,
        headers: { "Content-Disposition": `attachment; filename="${download.name}"` },
      });
      return;
    }
    await route.fulfill({ status: 404, json: { message: `Unexpected ${request.method()} ${path}` } });
  });
  return { uploads, submissions, downloads };
}

test("warehouse balance recalculates both shares and submits manual quantity", async ({ page }) => {
  const { uploads, submissions, downloads } = await routeWorkbookTask(page, {
    kind: "warehouse_balance", tyumen_share: 30,
    balance: { brand: "angiopharm", rows: [
      { key: "cream", article: "0001", name: "Крем", warning: "", delivery_stock: 50, tyumen_stock: 10, quantity: 8 },
    ] },
  }, [{ id: "balance", name: "balance.xlsx", label: "Таблица перемещения" }]);

  await page.goto("/jobs/new");
  await page.getByRole("button", { name: "Между складами" }).click();
  await page.getByLabel("Первая таблица склада").setInputFiles(workbookFile("Тюмень.xlsx"));
  await page.getByLabel("Вторая таблица склада").setInputFiles(workbookFile("Доставка.xlsx"));
  await expect(page.getByText("Тюмень.xlsx", { exact: true })).toBeVisible();
  await expect(page.getByText("Доставка.xlsx", { exact: true })).toBeVisible();
  let releaseUpload;
  const uploadGate = new Promise((resolve) => { releaseUpload = resolve; });
  await page.route("**/api/v1/jobs/order-fill", async (route) => {
    await uploadGate;
    await route.fallback();
  });
  await page.getByRole("button", { name: "Сопоставить позиции" }).click();
  try {
    await expect(page.getByRole("button", { name: "Товар в пути", exact: true })).toBeDisabled();
  } finally {
    releaseUpload();
  }
  const quantity = page.getByLabel("Количество: Крем");
  await expect(quantity).toHaveValue("8");
  await expect(page.getByRole("heading", { name: "Сверка позиций" })).toBeFocused();
  expect(uploads).toHaveLength(1);
  expect(uploads[0]).toContain('name="mode"\r\n\r\nwarehouse-balance');
  expect(uploads[0]).toContain('name="source_file"; filename="Тюмень.xlsx"');
  expect(uploads[0]).toContain('name="warehouse_file"; filename="Доставка.xlsx"');

  await expect(page).toHaveURL(new RegExp(`/jobs/${jobID}$`));
  await page.reload();
  await expect(quantity).toHaveValue("8");
  await expect(page.getByLabel("Тюмень, %")).toHaveValue("30");
  await page.getByLabel("Доставка, %").fill("60");
  await expect(page.getByLabel("Тюмень, %")).toHaveValue("40");
  await expect(quantity).toHaveValue("14");
  await quantity.fill("51");
  const finalize = page.getByRole("button", { name: "Подготовить Excel" });
  await expect(finalize).toBeDisabled();
  await quantity.fill("12.0");
  await finalize.click();

  const download = page.getByRole("button", { name: "Таблица перемещения" });
  await expect(download).toBeVisible();
  const exported = page.getByRole("heading", { name: "Выгрузка готова", exact: true });
  await expect(exported).toBeFocused();
  expect(await exported.evaluate((heading) => heading.closest("section").nextElementSibling?.getAttribute("aria-label"))).toBe("Сверка позиций");
  await expect(page.getByRole("button", { name: "Обновить Excel" })).toHaveCount(0);
  expect(submissions).toEqual([{ edits: [
    { key: "cream", field: "quantity", value: "12" },
    { key: "", field: "tyumen_share", value: "40" },
  ] }]);
  await download.click();
  await expect.poll(() => downloads).toEqual(["balance"]);
});

test("invoice flow assigns a row manually and confirms remaining unmatched items", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 700 });
  const { uploads, submissions, downloads } = await routeWorkbookTask(page, {
    kind: "transit_invoices",
    transit: {
      products: [{ row: 5, article: "0002", name: "Гель из таблицы" }],
      rows: [
        { key: "gel", article: "0002", name: "Гель из счёта", quantity: 3, target_row: null },
        { key: "mask", article: "0003", name: `Маска из счёта ${"СверхдлинноеНазваниеМаски".repeat(15)}`, quantity: 1, target_row: null },
      ],
    },
  }, [
    { id: "transit", name: "transit.xlsx", label: "Таблица с товаром в пути" },
    { id: "unmatched", name: "unmatched.xlsx", label: "Несопоставленные позиции" },
  ]);

  await page.goto("/jobs/new");
  await page.getByRole("button", { name: "Товар в пути", exact: true }).click();
  const longName = `${"ПоступленияАктуальнаяТаблица".repeat(7)}.xlsx`;
  await page.getByLabel("Актуальная таблица").setInputFiles(workbookFile(longName));
  await expect(page.getByText(longName, { exact: true })).toBeVisible();
  const invoices = page.getByLabel("Оплаченные счета");
  await invoices.setInputFiles(workbookFile("Счёт.pdf", "application/pdf"));
  await invoices.setInputFiles(workbookFile("Лишний счёт.xlsx"));
  await invoices.setInputFiles(workbookFile("Второй счёт.xlsx"));
  await page.getByRole("button", { name: "Удалить Лишний счёт.xlsx" }).click();
  await expect(invoices).toBeFocused();
  await expect(page.getByText("Счёт.pdf", { exact: true })).toBeVisible();
  await expect(page.getByText("Второй счёт.xlsx", { exact: true })).toBeVisible();
  await expect(page.getByText("Лишний счёт.xlsx", { exact: true })).toHaveCount(0);
  expect(await page.locator("html").evaluate((root) => root.scrollWidth)).toBe(320);
  await page.getByRole("button", { name: "Сопоставить позиции" }).click();
  const finalize = page.getByRole("button", { name: "Подготовить Excel" });
  await expect(finalize).toBeDisabled();
  expect(uploads).toHaveLength(1);
  expect(uploads[0]).toContain('name="mode"\r\n\r\ntransit-invoices');
  expect(uploads[0]).toContain(`name="source_file"; filename="${longName}"`);
  expect(uploads[0]).toContain('name="invoice_files"; filename="Счёт.pdf"');
  expect(uploads[0]).toContain('name="invoice_files"; filename="Второй счёт.xlsx"');

  await page.getByRole("button", { name: "На проверку 2" }).click();
  await page.getByRole("button", { name: "Выбрать товар для 0002" }).click();
  const picker = page.getByRole("dialog", { name: "Товар в актуальной таблице" });
  await expect(picker.getByRole("button", { name: "Применить" })).toBeInViewport();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("button", { name: "Выбрать товар для 0002" })).toBeFocused();
  await page.getByRole("button", { name: "Выбрать товар для 0002" }).click();
  await picker.getByRole("searchbox", { name: "Найти товар в актуальной таблице" }).fill("гель");
  await picker.getByRole("radio", { name: "0002 · Гель из таблицы Строка 5" }).check();
  await picker.getByRole("button", { name: "Применить" }).click();
  await expect(page.getByRole("button", { name: "На проверку 1" })).toBeFocused();
  await expect(page.getByRole("row", { name: /Гель из счёта/ })).toHaveCount(0);
  await page.getByRole("button", { name: "Все позиции 2" }).click();
  await page.getByLabel("Количество: Гель из счёта").fill("2.5");
  await expect(page.getByRole("row", { name: /Гель из счёта/ }).getByText("0002 · Гель из таблицы", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "На проверку 1" }).click();
  await expect(page.getByRole("row", { name: /Гель из счёта/ })).toHaveCount(0);
  await expect(page.getByRole("row", { name: /Маска из счёта/ })).toBeVisible();
  const review = page.getByRole("region", { name: "Таблица сверки" });
  expect(await review.evaluate((table) => table.scrollWidth === table.clientWidth)).toBe(true);
  expect(await page.locator("html").evaluate((root) => root.scrollWidth)).toBe(320);
  await page.setViewportSize({ width: 360, height: 320 });
  await page.getByRole("button", { name: "Выбрать товар для 0003" }).click();
  await expect(picker.getByRole("button", { name: "Применить" })).toBeInViewport();
  await picker.getByRole("button", { name: "Закрыть" }).click();
  await page.setViewportSize({ width: 320, height: 700 });
  await expect(finalize).toBeDisabled();
  await page.getByRole("checkbox", { name: /Отдельно выгрузить несопоставленные позиции \(1\)/ }).check();
  await finalize.click();

  await expect(page.getByRole("button", { name: "Таблица с товаром в пути" })).toBeVisible();
  expect(submissions).toEqual([{ edits: [
    { key: "gel", field: "quantity", value: "2.5" },
    { key: "gel", field: "target_row", value: "5" },
    { key: "", field: "confirm_unmatched", value: "true" },
  ] }]);
  await page.reload();
  await page.getByRole("button", { name: "Таблица с товаром в пути" }).click();
  await expect.poll(() => downloads).toEqual(["transit"]);
  await page.getByRole("button", { name: "Несопоставленные позиции" }).click();
  await expect.poll(() => downloads).toEqual(["transit", "unmatched"]);
});

test("resuming a finalizing workbook locks edits and a rejected retry keeps the previous export", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 760 });
  const { submissions } = await routeWorkbookTask(page, {
    kind: "warehouse_balance", tyumen_share: 30,
    balance: { rows: [
      { key: "cream", article: "0001", name: "Крем", delivery_stock: 50, tyumen_stock: 10, quantity: 8 },
      ...Array.from({ length: 40 }, (_, index) => ({ key: `product-${index}`, article: String(index + 2), name: `Товар ${index + 2}`, delivery_stock: 10, tyumen_stock: 3, quantity: 1 })),
    ] },
  }, [{ id: "balance", name: "balance.xlsx", label: "Таблица перемещения" }], { hasPreviousExport: true });
  let status = "finalizing";
  await page.route(`**${jobPath}`, (route) => route.fulfill({ json: {
    id: jobID,
    type: "warehouse_balance",
    status: submissions.length === 1 ? "needs_review" : status,
    error: submissions.length === 1 ? { message: "Проверьте количество для перемещения." } : undefined,
  } }));

  await page.goto(`/jobs/${jobID}`);
  const quantity = page.getByLabel("Количество: Крем");
  await expect(quantity).toBeDisabled();
  await expect(page.getByText("Открываю задачу")).toBeVisible();
  status = "completed";
  await expect(quantity).toBeEnabled();
  const download = page.getByRole("button", { name: "Таблица перемещения" });
  await expect(download).toBeVisible();
  const review = page.getByRole("region", { name: "Таблица сверки" });
  expect(await review.evaluate((table) => table.scrollHeight > table.clientHeight)).toBe(true);

  await quantity.fill("2.0");
  const finalize = page.getByRole("button", { name: "Обновить Excel" });
  await finalize.click();
  await expect(page.getByRole("alert")).toHaveText("Проверьте количество для перемещения.");
  await expect(page.getByRole("alert")).toBeFocused();
  await expect(page.getByRole("alert")).toBeInViewport();
  await expect(quantity).toHaveValue("2.0");
  await expect(download).toBeVisible();
  await expect(page.getByText("Последняя готовая выгрузка")).toBeVisible();

  await finalize.click();
  await expect(quantity).toHaveValue("8");
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(download).toBeVisible();
  expect(submissions).toEqual([
    { edits: [{ key: "cream", field: "quantity", value: "2" }] },
    { edits: [{ key: "cream", field: "quantity", value: "2" }] },
  ]);
});

test("a completed workbook without a review report shows an error", async ({ page }) => {
  await routeWorkbookTask(page, { kind: "transit_invoices" }, []);
  await page.route(`**${jobPath}`, (route) => route.fulfill({ json: {
    id: jobID, type: "transit_invoices", status: "completed",
  } }));
  await page.route(`**${jobPath}/report`, (route) => route.fulfill({ json: { workbook_task: null } }));
  await page.goto(`/jobs/${jobID}`);
  await expect(page.getByRole("alert")).toHaveText("Отчёт обработки не найден.");
  await expect(page.getByText("Открываю задачу")).toHaveCount(0);
});
