import { apiClient } from "./client.js";
import { mapOutputFile, mapReport, toManualEditPayload } from "./mappers.js";

const TERMINAL_STATUSES = ["needs_review", "completed", "failed"];
export const FINALIZE_DONE_STATUSES = ["completed", "failed"];

export function isPollDone(status, until = TERMINAL_STATUSES) {
  return until.includes(status);
}

export const DEFAULT_POLL_INTERVAL_MS = 500;
export const DEFAULT_POLL_TIMEOUT_MS = 600000;

const absoluteUrl = (path) => apiClient.absoluteUrl(path);

export function createOrderFillJob({ sourceFile, blankFiles, warehouseFile = null, companyId, recalculate = false, orderMonth = "" }) {
  const formData = new FormData();
  formData.append("source_file", sourceFile);
  if (recalculate) {
    formData.append("mode", "recalculate");
    if (orderMonth) formData.append("order_month", orderMonth);
  }
  if (warehouseFile) formData.append("warehouse_file", warehouseFile);
  for (const file of blankFiles) formData.append("blank_files", file);
  if (companyId) formData.append("company_id", companyId);
  return apiClient.request("/api/v1/jobs/order-fill", {
    method: "POST",
    body: formData,
  });
}

export function createNorthMergeJob({ brand, blankFiles, tyumenSourceFile = null, warehouseFile = null, companyId }) {
  const formData = new FormData();
  formData.append("brand", brand);
  for (const entry of blankFiles) {
    const field = entry.variant === "home" ? "blank_home_files" : entry.variant === "proff" ? "blank_proff_files" : "blank_files";
    formData.append(field, entry.file || entry);
  }
  if (tyumenSourceFile) formData.append("tyumen_source_file", tyumenSourceFile);
  if (warehouseFile) formData.append("warehouse_file", warehouseFile);
  if (companyId) formData.append("company_id", companyId);
  return apiClient.request("/api/v1/jobs/north-merge", {
    method: "POST",
    body: formData,
  });
}

export function createWorkbookTask({ mode, sourceFile, warehouseFile, invoiceFiles = [], brand = "" }) {
  const formData = new FormData();
  formData.append("mode", mode);
  formData.append("source_file", sourceFile);
  if (brand) formData.append("brand", brand);
  if (warehouseFile) formData.append("warehouse_file", warehouseFile);
  for (const file of invoiceFiles) formData.append("invoice_files", file);
  return apiClient.request("/api/v1/jobs/order-fill", { method: "POST", body: formData });
}

export function getJob(jobId, { signal } = {}) {
  return apiClient.request(`/api/v1/jobs/${encodeURIComponent(jobId)}`, { signal });
}

export async function getJobReport(jobId) {
  return mapJobReportPayload(await apiClient.request(`/api/v1/jobs/${encodeURIComponent(jobId)}/report`));
}

export function mapJobReportPayload(payload) {
  if (payload && ("plan_rows" in payload || "has_tyumen_source" in payload || "workbook_task" in payload)) return payload;
  return mapReport(payload);
}

export function submitWorkbookTaskEdits(jobId, edits) {
  return apiClient.request(`/api/v1/jobs/${encodeURIComponent(jobId)}/edits`, {
    method: "POST",
    body: JSON.stringify({ edits }),
  });
}

export function submitJobEdits(jobId, edits, { includeBlankStocks = false, budgetPricing = [] } = {}) {
  return apiClient.request(`/api/v1/jobs/${encodeURIComponent(jobId)}/edits`, {
    method: "POST",
    body: JSON.stringify({ edits: edits.map(toManualEditPayload), include_blank_stocks: includeBlankStocks, budget_pricing: budgetPricing }),
  });
}

export async function listJobFiles(jobId) {
  const payload = await apiClient.request(`/api/v1/jobs/${encodeURIComponent(jobId)}/files`);
  return { files: (payload.files || []).map((file) => mapOutputFile(file, absoluteUrl)) };
}

export function jobFileDownloadPath(jobId, fileId) {
  return `/api/v1/jobs/${encodeURIComponent(jobId)}/files/${encodeURIComponent(fileId)}`;
}

export function downloadJobFile(jobId, fileId) {
  return apiClient.requestDownload(jobFileDownloadPath(jobId, fileId));
}

export async function pollJob(jobId, { intervalMs = DEFAULT_POLL_INTERVAL_MS, timeoutMs = DEFAULT_POLL_TIMEOUT_MS, onUpdate = () => {}, until = TERMINAL_STATUSES, signal } = {}) {
  const startedAt = Date.now();
  let lastSig = "";
  while (Date.now() - startedAt < timeoutMs) {
    signal?.throwIfAborted();
    const job = await getJob(jobId, { signal });
    signal?.throwIfAborted();
    const sig = `${job.status}:${job.progress ?? ""}:${job.message ?? ""}`;
    if (sig !== lastSig) {
      lastSig = sig;
      onUpdate(job);
    }
    if (isPollDone(job.status, until)) return job;
    await delay(intervalMs);
  }
  throw new Error("Задача выполняется слишком долго. Попробуйте обновить статус позже.");
}

function delay(ms) {
  return new Promise((resolve) => window.setTimeout(resolve, ms));
}
