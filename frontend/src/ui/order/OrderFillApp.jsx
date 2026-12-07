import { useEffect, useMemo, useRef, useState } from "react";
import {
  createOrderFillJob,
  downloadJobFile,
  FINALIZE_DONE_STATUSES,
  getJobReport,
  listJobFiles,
  pollJob,
  submitJobEdits,
} from "../../api/jobs.js";
import { blankSlotsForSource, brandLabel } from "../../features/brands/brandPresentation.js";
import { resumeStage, runOrderFillJob } from "../../features/jobs/orderJobWorkflow.js";
import { sameSelectedFile } from "../../features/jobs/uploadCopy.js";
import { isWorkbookTask } from "../../features/jobs/workbookTasks.js";
import { formatOrderMonthLabel } from "../../features/order/monthPolicy.js";
import { collectReviewEdits, downloadBlockerKeys, hasManualDeviations, initialEditState, patchEdit, rowKey, validateReviewEdits } from "../../features/order/reviewEdits.js";
import { needsEditResubmit } from "../../features/preview/previewEdits.js";
import { issueReportCsv, isCleanupIssueRow } from "../../features/report/issueReport.js";
import { combinedSummary, jobProgress, jobStatusText } from "../../features/report/reportModel.js";
import { matchingDecisionBanner } from "../../features/report/rowPresentation.js";
import { qualityWarningLines, qualityWarningSummary } from "../../features/report/qualityWarnings.js";
import { missingCompanyMessage } from "../../features/help/copy.js";
import { userFacingError } from "../../features/help/errors.js";
import { StageRail, TopBar } from "../chrome.jsx";
import { ErrorBoundary } from "../ErrorBoundary.jsx";
import { GhostButton, Modal } from "../widgets.jsx";
import { FillStage } from "./FillStage.jsx";
import { PreviewStage } from "./PreviewStage.jsx";
import { CommentGate } from "./review/CommentGate.jsx";
import { UploadStage } from "./SetupUpload.jsx";
import { WorkbookModeButtons, WorkbookTasks } from "./WorkbookTasks.jsx";

function triggerDownload(url, fileName) {
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = fileName;
  document.body.append(anchor);
  anchor.click();
  anchor.remove();
}

function triggerBlobDownload(blob, fileName) {
  const url = URL.createObjectURL(blob);
  triggerDownload(url, fileName || "файл");
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function OrderFillApp({ companyId, canSelectCompany = false, resumeJob, onHome, onHelp, onStage, onJobReady, embedded = false }) {
  const [stage, setStage] = useState(resumeStage(resumeJob));
  const [workbookMode, setWorkbookMode] = useState(isWorkbookTask(resumeJob?.type) ? resumeJob.type : "");
  const [brand, setBrand] = useState(resumeJob?.brand || "");
  const [month, setMonth] = useState(resumeJob?.month || "");
  const [recalculate, setRecalculate] = useState(false);
  const [sourceFile, setSourceFile] = useState(null);
  const [warehouseFile, setWarehouseFile] = useState(null);
  const [blankFiles, setBlankFiles] = useState({});
  const [processing, setProcessing] = useState(false);
  const [progress, setProgress] = useState(0);
  const [status, setStatus] = useState("");
  const [error, setError] = useState("");
  const [jobId, setJobId] = useState(resumeJob?.jobId || null);
  const [rows, setRows] = useState(resumeJob?.rows || []);
  const [results, setResults] = useState(resumeJob?.results || []);
  const [edits, setEdits] = useState(() => resumeJob?.edits || new Map());
  const [invalidKeys, setInvalidKeys] = useState(new Set());
  const [busy, setBusy] = useState(false);
  const [confirmLines, setConfirmLines] = useState(null);
  const [commentGateKeys, setCommentGateKeys] = useState(null);
  const [afterCommentGate, setAfterCommentGate] = useState("preview");
  const [banner, setBanner] = useState("");
  const [outputFiles, setOutputFiles] = useState(resumeJob?.outputFiles || []);
  const [finalized, setFinalized] = useState(Boolean(resumeJob?.finalized));
  const [budgetPricing, setBudgetPricing] = useState(() => resumeJob?.budgetPricing || []);
  const [includeBlankStocks, setIncludeBlankStocks] = useState(() => resumeJob?.includeBlankStocks || false);
  const [finalizedIncludeBlankStocks, setFinalizedIncludeBlankStocks] = useState(() => resumeJob?.includeBlankStocks || false);
  const [editsDirty, setEditsDirty] = useState(false);
  const [previewEpoch, setPreviewEpoch] = useState(0);
  const [leaveUploadConfirm, setLeaveUploadConfirm] = useState(false);
  const [acknowledgedDuplicates, setAcknowledgedDuplicates] = useState(() => new Set());
  const acknowledgedKeysRef = useRef(new Set());
  const mounted = useRef(false);

  function rememberAcknowledgedKeys(keys = new Set()) {
    const next = keys instanceof Set ? keys : new Set(keys);
    acknowledgedKeysRef.current = next;
    setAcknowledgedDuplicates(next);
  }

  function commentBlockers() {
    return validateReviewEdits(rows, edits);
  }

  function matchingBlockers(acknowledgedKeys = acknowledgedKeysRef.current) {
    const comments = new Set(commentBlockers());
    return downloadBlockerKeys(rows, edits, acknowledgedKeys).filter((key) => !comments.has(key));
  }

  useEffect(() => {
    onStage?.(stage);
  }, [stage, onStage]);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  const monthLabel = formatOrderMonthLabel(month);
  const uploadSlots = blankSlotsForSource(sourceFile?.name);
  const filesReady = Boolean(sourceFile && uploadSlots.filter((slot) => !slot.optional).every((slot) => blankFiles[slot.id]));
  const summary = useMemo(() => combinedSummary(results, rows), [results, rows]);

  function resetResult() {
    setJobId(null);
    setRows([]);
    setResults([]);
    setEdits(new Map());
    setBudgetPricing([]);
    setInvalidKeys(new Set());
    setCommentGateKeys(null);
    setOutputFiles([]);
    setFinalized(false);
    setIncludeBlankStocks(false);
    setFinalizedIncludeBlankStocks(false);
    setEditsDirty(false);
    setPreviewEpoch(0);
    setError("");
    setStatus("");
    setProgress(0);
    setProcessing(false);
    rememberAcknowledgedKeys(new Set());
  }

  async function processFiles() {
    const blanks = uploadSlots.map((slot) => blankFiles[slot.id]).filter(Boolean);
    if (!sourceFile || (!recalculate && blanks.length < 1)) return;
    if (sameSelectedFile(sourceFile, warehouseFile)) {
      setError("Один файл нельзя использовать и для офиса, и для склада доставки.");
      return;
    }
    if (!companyId) {
      setError(missingCompanyMessage(canSelectCompany));
      return;
    }

    setProcessing(true);
    setError("");
    setProgress(0.08);
    setStatus("Отправляю файлы...");
    try {
      const result = await runOrderFillJob({
        api: { createOrderFillJob, pollJob, getJobReport },
        command: {
          sourceFile,
          warehouseFile,
          blankFiles: recalculate ? [] : blanks,
          recalculate,
          orderMonth: month,
          companyId,
        },
        onStatus: (text, job) => {
          setStatus((prev) => (prev === text ? prev : text));
          if (!job) return;
          const next = jobProgress(job);
          setProgress((prev) => (prev === next ? prev : next));
        },
      });
      if (!mounted.current) return;
      setJobId(result.jobId);
      onJobReady?.(result.jobId);
      setBrand(result.job?.brand || "");
      setMonth(result.job?.order_month || "");
      setRows(result.rows);
      setResults(result.results);
      setEdits(initialEditState(result.rows));
      setEditsDirty(false);
      if (recalculate) {
        const files = await listJobFiles(result.jobId);
        setOutputFiles(files.files || []);
        setFinalized(true);
        setStage("preview");
      } else setStage("fill");
      setStatus("");
      setProgress(1);
    } catch (err) {
      setError(userFacingError(err, "Не удалось обработать файлы."));
      setStatus("");
      setProgress(0);
    } finally {
      setProcessing(false);
    }
  }

  function updateEdit(key, patch) {
    const reviewedPatch=Object.hasOwn(patch,"value") && !Object.hasOwn(patch,"budgetApplied") ? {...patch,budgetApplied:false} : patch;
    setEdits((prev) => patchEdit(prev, key, reviewedPatch));
    setEditsDirty(true);
    setInvalidKeys((prev) => {
      if (!prev.has(key)) return prev;
      const copy = new Set(prev);
      copy.delete(key);
      return copy;
    });
  }

  function downloadIssueReport() {
    const issueRows = rows.filter(isCleanupIssueRow);
    if (!issueRows.length) {
      setBanner("Нет спорных строк для отчета.");
      return;
    }
    const blob = new Blob([`\ufeff${issueReportCsv(issueRows, (row) => edits.get(rowKey(row)) || { comment: "" })}`], {
      type: "text/csv;charset=utf-8",
    });
    triggerBlobDownload(blob, "отчет для исправления в 1С.csv");
  }

  async function openPreview(acknowledgedKeys = acknowledgedKeysRef.current) {
    if (!jobId) {
      setBanner("Сначала заполните бланк.");
      return;
    }
    rememberAcknowledgedKeys(acknowledgedKeys);
    const invalid = commentBlockers();
    if (invalid.length) {
      setInvalidKeys(new Set(invalid));
      setCommentGateKeys(invalid);
      setAfterCommentGate("preview");
      setBanner("");
      return;
    }
    const matching = matchingBlockers(acknowledgedKeys);
    if (matching.length) {
      setInvalidKeys(new Set(matching));
      setBanner(matchingDecisionBanner);
      return;
    }
    proceedToPreview();
  }

  function confirmCommentGate() {
    const invalid = commentBlockers();
    if (invalid.length) {
      setInvalidKeys(new Set(invalid));
      setCommentGateKeys(invalid);
      return;
    }
    setCommentGateKeys(null);
    setInvalidKeys(new Set());
    const matching = matchingBlockers();
    if (matching.length) {
      setInvalidKeys(new Set(matching));
      setBanner(matchingDecisionBanner);
      return;
    }
    if (afterCommentGate === "download") {
      downloadFiles();
      return;
    }
    proceedToPreview();
  }

  function proceedToPreview() {
    setBanner("");
    const warnings = qualityWarningSummary({ rows, results, edits });
    const lines = qualityWarningLines(warnings, { skipDuplicates: true });
    if (lines.length) {
      setConfirmLines(lines);
      return;
    }
    submitAndPreview();
  }

  async function persistEditsIfNeeded({ confirm = false } = {}) {
    if (!needsEditResubmit({
      finalized,
      dirty: editsDirty,
      confirm,
      hasDeviations: hasManualDeviations(rows, edits),
    }) && includeBlankStocks === finalizedIncludeBlankStocks) {
      return false;
    }
    setStatus("Сохраняю правки...");
    const payload = collectReviewEdits(rows, edits);
    const editedJob = await submitJobEdits(jobId, payload, { includeBlankStocks, budgetPricing });
    const finalJob = await pollJob(editedJob.id, {
      until: FINALIZE_DONE_STATUSES,
      onUpdate: (job) => setStatus(jobStatusText(job)),
    });
    if (finalJob.status === "failed") {
      throw new Error(finalJob.error?.message || "Не удалось подготовить файлы.");
    }
    setEditsDirty(false);
    setFinalized(true);
    setFinalizedIncludeBlankStocks(includeBlankStocks);
    setPreviewEpoch((epoch) => epoch + 1);
    return true;
  }

  async function submitAndPreview() {
    setConfirmLines(null);
    setBusy(true);
    try {
      await persistEditsIfNeeded();
      setStatus("Открываю файлы...");
      const listed = await listJobFiles(jobId);
      setOutputFiles(listed.files);
      setStage("preview");
      setStatus("Собираю сетку...");
    } catch (err) {
      setStatus("Ошибка");
      setBanner(userFacingError(err, "Не удалось сохранить правки."));
    } finally {
      setBusy(false);
    }
  }

  function backToFill() {
    setStage("fill");
    setStatus("");
  }

  async function downloadFiles() {
    if (!jobId) return;
    const invalid = commentBlockers();
    if (invalid.length) {
      setInvalidKeys(new Set(invalid));
      setCommentGateKeys(invalid);
      setAfterCommentGate("download");
      return;
    }
    const matching = matchingBlockers();
    if (matching.length) {
      setInvalidKeys(new Set(matching));
      setBanner(matchingDecisionBanner);
      return;
    }
    setBusy(true);
    try {
      await persistEditsIfNeeded({ confirm: true });
      setStatus("Скачиваю файлы...");
      const listed = await listJobFiles(jobId);
      const files = listed.files || [];
      if (!files.length) {
        throw new Error("Нет готовых файлов для скачивания.");
      }
      setOutputFiles(files);
      for (const file of files) {
        const download = await downloadJobFile(jobId, file.id);
        triggerBlobDownload(download.blob, download.fileName || file.name);
      }
      setStatus("Файлы скачаны");
    } catch (err) {
      setStatus(userFacingError(err, "Не удалось скачать файлы."));
    } finally {
      setBusy(false);
    }
  }

  if (workbookMode) {
    return (
      <div className="flex h-full flex-col bg-[var(--color-ground)]">
        <WorkbookTasks key={workbookMode} mode={workbookMode} onModeChange={setWorkbookMode} resume={resumeJob} onHome={onHome} onDownload={triggerBlobDownload} onJobReady={onJobReady} />
      </div>
    );
  }

  return (
    <div className="flex h-full flex-col bg-[var(--color-ground)]">
      {!embedded ? (
        <TopBar
          brandLabel={brandLabel(brand)}
          monthLabel={monthLabel}
          stage={stage}
          format="order"
          onHome={onHome}
          onHelp={onHelp}
        />
      ) : null}
      {stage === "upload" ? <WorkbookModeButtons mode="" onChange={setWorkbookMode} disabled={processing} /> : null}
      {stage !== "failed" ? (
      <StageRail
        stage={stage}
        brandLabel={brandLabel(brand)}
        monthLabel={monthLabel}
        filesReady={filesReady}
        onGoto={(next) => {
          if (next === "upload" && (stage === "fill" || stage === "preview")) {
            setLeaveUploadConfirm(true);
            return;
          }
          setStage(next);
        }}
      />
      ) : null}
      <main className="relative min-h-0 flex-1 overflow-hidden">
        {stage === "failed" && (
          <div className="grid h-full place-items-center bg-[var(--color-ground)] px-6">
            <div className="max-w-md text-center">
              <h2 className="text-[22px] font-semibold tracking-tight">Не получилось обработать</h2>
              <p role="alert" className="mt-2 text-[15px] leading-relaxed text-[var(--color-ink-soft)]">
                {userFacingError({ message: resumeJob?.error }, "Не получилось обработать файлы.")}
              </p>
              <div className="mt-5 flex justify-center">
                <GhostButton onClick={onHome}>К выгрузкам</GhostButton>
              </div>
            </div>
          </div>
        )}
        {(stage === "upload" || stage === "processing") && (
          <UploadStage
            recalculate={recalculate}
            onRecalculate={(value) => { setRecalculate(value); if (value && !month) setMonth(new Date().toISOString().slice(0, 7)); resetResult(); }}
            orderMonth={month}
            onOrderMonth={(value) => { setMonth(value); resetResult(); }}
            sourceFile={sourceFile}
            warehouseFile={warehouseFile}
            blankFiles={blankFiles}
            onSource={(file) => {
              const previousSlots = blankSlotsForSource(sourceFile?.name)
                .map((slot) => slot.id)
                .join();
              const nextSlots = blankSlotsForSource(file?.name)
                .map((slot) => slot.id)
                .join();
              setSourceFile(file);
              resetResult();
              if (sameSelectedFile(file, warehouseFile)) {
                setWarehouseFile(null);
                setError("Один файл нельзя использовать и для офиса, и для склада доставки.");
              }
              if (previousSlots !== nextSlots) setBlankFiles({});
            }}
            onWarehouse={(file) => {
              if (sameSelectedFile(sourceFile, file)) {
                setWarehouseFile(null);
                setError("Один файл нельзя использовать и для офиса, и для склада доставки.");
                return;
              }
              setWarehouseFile(file);
              resetResult();
            }}
            onBlank={(id, file) => {
              setBlankFiles((prev) => ({ ...prev, [id]: file }));
              resetResult();
            }}
            onHome={onHome}
            onProcess={processFiles}
            processing={processing}
            status={status}
            progress={progress}
            error={error}
          />
        )}
        {stage === "fill" && (
          <FillStage
            brand={brand}
            rows={rows}
            edits={edits}
            onEdit={updateEdit}
            pricing={budgetPricing}
            onPricingChange={(pricing) => { setBudgetPricing(pricing); setEditsDirty(true); }}
            invalidKeys={invalidKeys}
            summary={summary}
            status={status}
            busy={busy}
            banner={banner}
            onDownloadFiles={openPreview}
            includeBlankStocks={includeBlankStocks}
            onIncludeBlankStocksChange={setIncludeBlankStocks}
            onIssueReport={downloadIssueReport}
            acknowledgedDuplicates={acknowledgedDuplicates}
            onAcknowledgedDuplicates={(next) => {
              const keys = typeof next === "function" ? next(acknowledgedDuplicates) : next;
              rememberAcknowledgedKeys(keys);
            }}
          />
        )}
        {stage === "preview" && (
          <ErrorBoundary
            key={jobId || "preview"}
            fallback={(err) => (
              <div className="grid h-full place-items-center bg-[var(--color-ground)] px-6">
                <div className="max-w-md text-center">
                  <h2 className="text-[22px] font-semibold tracking-tight">Не получилось открыть файлы</h2>
                  <p className="mt-2 text-[15px] leading-relaxed text-[var(--color-ink-soft)]">
                    {userFacingError(err, "Попробуйте вернуться к правкам и открыть ещё раз.")}
                  </p>
                  {err?.message ? (
                    <p className="mt-3 break-all font-mono text-[12px] text-[var(--color-ink-faint)]">{String(err.message)}</p>
                  ) : null}
                  <div className="mt-5 flex justify-center">
                    <GhostButton onClick={backToFill}>Назад к правкам</GhostButton>
                  </div>
                </div>
              </div>
            )}
          >
            <PreviewStage
              files={outputFiles}
              jobId={jobId}
              status={status}
              busy={busy}
              rows={rows}
              edits={edits}
              onEdit={updateEdit}
            pricing={budgetPricing}
            onPricingChange={(pricing) => { setBudgetPricing(pricing); setEditsDirty(true); }}
              refreshKey={previewEpoch}
              onBack={backToFill}
              onReady={() => setStatus("")}
              onDownload={downloadFiles}
            />
          </ErrorBoundary>
        )}
      </main>
      {commentGateKeys && (
        <CommentGate
          rows={rows.filter((row) => commentGateKeys.includes(rowKey(row)))}
          edits={edits}
          onEdit={updateEdit}
          onCancel={() => setCommentGateKeys(null)}
          onConfirm={confirmCommentGate}
        />
      )}
      {confirmLines && !commentGateKeys && (
        <Modal
          title="Проверьте спорные строки"
          cancelLabel="Назад"
          confirmLabel="Продолжить проверку"
          onCancel={() => setConfirmLines(null)}
          onConfirm={submitAndPreview}
        >
          {confirmLines.join("\n")}
        </Modal>
      )}
      {leaveUploadConfirm ? (
        <Modal
          title="Начать загрузку заново?"
          cancelLabel="Остаться"
          confirmLabel="Сбросить"
          onCancel={() => setLeaveUploadConfirm(false)}
          onConfirm={() => {
            setLeaveUploadConfirm(false);
            resetResult();
            setStage("upload");
          }}
        >
          Заполнение и проверка сбросятся. Файлы можно выбрать снова.
        </Modal>
      ) : null}
    </div>
  );
}
