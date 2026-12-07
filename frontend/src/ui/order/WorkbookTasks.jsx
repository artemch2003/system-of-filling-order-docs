import { useEffect, useId, useRef, useState } from "react";
import { createWorkbookTask, downloadJobFile, getJobReport, listJobFiles, pollJob, submitWorkbookTaskEdits } from "../../api/jobs.js";
import { ORDER_BRANDS } from "../../features/brands/brandPresentation.js";
import { userFacingError } from "../../features/help/errors.js";
import { fileMatchesAccept } from "../../features/jobs/uploadCopy.js";
import { workbookModes } from "../../features/jobs/workbookTasks.js";
import { IconAlert, IconCheck, IconChevron, IconDownload, IconFile, IconUpload, IconX } from "../icons.jsx";
import { PrimaryButton, ProgressBar } from "../widgets.jsx";
import { WorkbookTaskReview } from "./WorkbookTaskReview.jsx";

const excelAccept = ".xlsx,.xlsm,.xls";
const missingReport = "Отчёт обработки не найден.";
const resumePendingStatuses = ["queued", "processing", "finalizing"];
const workflowSteps = ["Файлы", "Сверка", "Выгрузка"];

export function WorkbookModeButtons({ mode, onChange, disabled = false }) {
  return (
    <div className="border-b border-line bg-surface px-4 py-3 sm:px-6">
      <div role="group" aria-label="Режим обработки" className="mx-auto grid max-w-[69rem] grid-cols-2 gap-1 rounded-xl bg-ground p-1 sm:grid-cols-4">
        {[["", "Бланк закупки"], ...Object.entries(workbookModes).map(([key, { label }]) => [key, label])].map(([value, label]) => (
          <button key={value} type="button" aria-pressed={mode === value} disabled={disabled} onClick={() => onChange(value)} className="min-h-11 rounded-lg border border-transparent px-2.5 py-2 text-center text-sm font-medium leading-snug text-ink-soft hover:text-ink aria-pressed:border-line aria-pressed:bg-surface aria-pressed:text-brand-strong aria-pressed:shadow-sm disabled:cursor-wait disabled:opacity-60 sm:px-3">
            {label}
          </button>
        ))}
      </div>
    </div>
  );
}

export function WorkbookTasks({ mode, resume, onModeChange, onHome, onJobReady, onDownload }) {
  const office = mode === "office_transfer";
  const balance = mode !== "transit_invoices";
  const title = workbookModes[mode].label;
  const description = office
    ? "Рассчитайте перемещение со склада в офис Тюмени до 25% общего остатка."
    : balance
      ? "Распределите остатки между Доставкой и Тюменью в нужной пропорции."
      : "Внесите позиции из оплаченных счетов ANGIOPHARM в актуальную таблицу.";
  const resumeJobId = resume?.jobId;
  const resumePending = Boolean(resumeJobId && resumePendingStatuses.includes(resume.status));
  const [jobId, setJobId] = useState(resumeJobId || "");
  const [task, setTask] = useState(resume?.workbookTask);
  const [files, setFiles] = useState(resume?.outputFiles || []);
  const [sourceFile, setSourceFile] = useState(null);
  const [warehouseFile, setWarehouseFile] = useState(null);
  const [invoiceFiles, setInvoiceFiles] = useState([]);
  const [officeBrand, setOfficeBrand] = useState("angiopharm");
  const [phase, setPhase] = useState(resumePending ? "Открываю задачу" : "");
  const [error, setError] = useState(() => {
    if (!resumeJobId || resumePending) return "";
    if (resume.error) return userFacingError({ message: resume.error }, "Не удалось открыть задачу.");
    if (resume.status === "failed") return "Не удалось обработать файлы.";
    if (!resume.workbookTask) return missingReport;
    return resume.workbookError ? userFacingError({ message: resume.workbookError }, "Не удалось подготовить Excel. Попробуйте ещё раз.") : "";
  });
  const [reviewRevision, setReviewRevision] = useState(0);
  const [hasUnexportedChanges, setHasUnexportedChanges] = useState(Boolean(resume?.workbookError));
  const [downloadError, setDownloadError] = useState("");
  const controller = useRef(null);
  const reviewHeading = useRef(null);
  const outputsHeading = useRef(null);
  const pending = Boolean(phase);
  const ready = Boolean(sourceFile && (balance ? warehouseFile : invoiceFiles.length > 0));
  const activeStep = !task ? 0 : files.length && !hasUnexportedChanges ? 2 : 1;

  useEffect(() => {
    const lifetime = new AbortController();
    controller.current = lifetime;
    return () => lifetime.abort();
  }, []);

  useEffect(() => {
    if (!resumePending) return;
    const { signal } = controller.current;

    async function openTask() {
      try {
        const job = await pollJob(resumeJobId, { signal });
        if (job.status === "failed") throw new Error(job.error?.message);
        const [report, output] = await Promise.all([getJobReport(job.id), listJobFiles(job.id)]);
        if (!report.workbook_task) throw new Error(missingReport);
        if (signal.aborted) return;
        setTask(report.workbook_task);
        setFiles(output.files);
        setReviewRevision((previous) => previous + 1);
        if (job.error?.message) {
          setHasUnexportedChanges(true);
          setError(userFacingError(job.error, "Не удалось подготовить Excel. Попробуйте ещё раз."));
        }
      } catch (failure) {
        if (!signal.aborted) setError(userFacingError(failure, "Не удалось открыть задачу."));
      } finally {
        if (!signal.aborted) setPhase("");
      }
    }

    openTask();
  }, [resumeJobId, resumePending]);

  useEffect(() => {
    if (task && !resumeJobId && reviewRevision === 0) reviewHeading.current?.focus();
  }, [task, resumeJobId, reviewRevision]);

  useEffect(() => {
    if (reviewRevision && files.length && !hasUnexportedChanges) outputsHeading.current?.focus();
  }, [reviewRevision, files.length, hasUnexportedChanges]);

  async function prepare(event) {
    event.preventDefault();
    if (pending || !sourceFile || (balance ? !warehouseFile : invoiceFiles.length === 0)) return;
    const { signal } = controller.current;
    setError("");
    setPhase("Читаю файлы");
    try {
      const created = await createWorkbookTask({ mode: workbookModes[mode].request, sourceFile, warehouseFile, invoiceFiles, brand: office ? officeBrand : "" });
      if (signal.aborted) return;
      setJobId(created.id);
      onJobReady?.(created.id);
      const job = await pollJob(created.id, { signal, onUpdate: (item) => setPhase(item.message || "Сопоставляю позиции") });
      if (job.status === "failed") throw new Error(job.error?.message);
      const report = await getJobReport(job.id);
      if (!report.workbook_task) throw new Error(missingReport);
      if (!signal.aborted) setTask(report.workbook_task);
    } catch (failure) {
      if (!signal.aborted) setError(userFacingError(failure, "Не удалось обработать файлы."));
    } finally {
      if (!signal.aborted) setPhase("");
    }
  }

  async function finalize(edits) {
    if (pending) return;
    const { signal } = controller.current;
    setError("");
    setPhase("Готовлю Excel");
    try {
      const submitted = await submitWorkbookTaskEdits(jobId, edits);
      const job = await pollJob(submitted.id || jobId, { signal });
      if (job.status !== "completed") throw new Error(job.error?.message);
      const [report, output] = await Promise.all([getJobReport(job.id), listJobFiles(job.id)]);
      if (!report.workbook_task) throw new Error(missingReport);
      if (signal.aborted) return;
      setTask(report.workbook_task);
      setFiles(output.files);
      setReviewRevision((previous) => previous + 1);
      setHasUnexportedChanges(false);
    } catch (failure) {
      if (!signal.aborted) setError(userFacingError(failure, "Не удалось подготовить Excel. Попробуйте ещё раз."));
    } finally {
      if (!signal.aborted) setPhase("");
    }
  }

  async function download(file) {
    setDownloadError("");
    try {
      const result = await downloadJobFile(jobId, file.id);
      onDownload(result.blob, result.fileName || file.name);
    } catch (failure) {
      setDownloadError(userFacingError(failure, "Не удалось скачать файл."));
    }
  }

  return (
    <>
      {!jobId ? <WorkbookModeButtons mode={mode} onChange={onModeChange} disabled={pending} /> : null}
      <section className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto max-w-6xl space-y-5 px-4 pb-8 pt-4 sm:space-y-6 sm:px-6 sm:pt-6">
          <header>
            <button type="button" onClick={onHome} className="inline-flex min-h-11 items-center gap-1.5 rounded-control py-1 text-sm font-medium text-ink-soft hover:text-brand-strong">
              <span aria-hidden="true"><IconChevron className="h-4 w-4 rotate-90" /></span>
              К выгрузкам
            </button>
            <h1 className="mt-1 text-[clamp(1.6rem,4vw,2.1rem)] font-semibold leading-tight tracking-[-0.035em]">{title}</h1>
            {!task || office ? <p className="mt-2 max-w-[65ch] text-[15px] leading-relaxed text-ink-soft">{description}</p> : null}
            <WorkbookSteps activeStep={activeStep} />
          </header>
          {!task && !resumeJobId ? (
            <form onSubmit={prepare} className="overflow-hidden rounded-xl border border-line bg-surface">
              <div className="grid gap-5 p-4 sm:grid-cols-2 sm:gap-6 sm:p-6">
                {office ? (
                  <label className="grid max-w-xs gap-1.5 text-sm font-medium sm:col-span-2">Бренд
                    <select className="input" value={officeBrand} onChange={(event) => setOfficeBrand(event.target.value)} disabled={pending}>
                      {ORDER_BRANDS.map(({ id, label }) => <option key={id} value={id}>{label}</option>)}
                    </select>
                  </label>
                ) : null}
                <WorkbookFileSlot
                  title={office ? "Таблица офиса Тюмени" : balance ? "Первая таблица склада" : "Актуальная таблица"}
                  accept={excelAccept}
                  files={sourceFile ? [sourceFile] : []}
                  onPick={([file]) => setSourceFile(file || null)}
                  disabled={pending}
                />
                <WorkbookFileSlot
                  title={office ? "Таблица склада доставки" : balance ? "Вторая таблица склада" : "Оплаченные счета"}
                  accept={balance ? excelAccept : `${excelAccept},.pdf`}
                  hint={balance ? undefined : "Для PDF нужен текстовый слой."}
                  files={balance ? (warehouseFile ? [warehouseFile] : []) : invoiceFiles}
                  multiple={!balance}
                  onPick={(next) => {
                    if (balance) setWarehouseFile(next[0] || null);
                    else setInvoiceFiles(next);
                  }}
                  disabled={pending}
                />
              </div>
              <div className="flex flex-col gap-3 border-t border-line px-4 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-6">
                {balance && !office ? <span className="text-sm text-ink-soft">Порядок таблиц не важен</span> : null}
                <div className="sm:ml-auto [&>button]:min-h-11 [&>button]:w-full [&>button]:justify-center sm:[&>button]:w-auto">
                  <PrimaryButton type="submit" disabled={pending || !ready}>Сопоставить позиции</PrimaryButton>
                </div>
              </div>
            </form>
          ) : null}
          {error && !task ? <WorkbookAlert message={error} /> : null}
          {pending ? <div role="status" className="rounded-xl border border-line bg-surface px-4 pb-5 sm:px-6"><ProgressBar indeterminate label={phase} /></div> : null}
          {downloadError ? <WorkbookAlert message={downloadError} /> : null}
          {files.length ? (
            <WorkbookOutputs files={files} previous={hasUnexportedChanges} onDownload={download} headingRef={outputsHeading} />
          ) : null}
          {task ? <WorkbookTaskReview key={reviewRevision} task={task} pending={pending} exported={files.length > 0} dirty={hasUnexportedChanges} error={error} onFinalize={finalize} onChange={() => setHasUnexportedChanges(true)} headingRef={reviewHeading} /> : null}
        </div>
      </section>
    </>
  );
}

function WorkbookSteps({ activeStep }) {
  return (
    <ol aria-label="Этапы обработки" className="mt-5 flex flex-wrap items-center gap-x-3 gap-y-2 text-xs font-medium sm:gap-x-5 sm:text-sm">
      {workflowSteps.map((step, index) => (
        <li key={step} aria-current={index === activeStep ? "step" : undefined} className={`inline-flex items-center gap-1.5 ${index === activeStep ? "text-brand-strong" : "text-ink-soft"}`}>
          <span aria-hidden="true" className={`grid h-6 w-6 place-items-center rounded-full text-xs ${index === activeStep ? "bg-brand text-white" : index < activeStep ? "bg-brand-soft text-brand-strong" : "border border-line bg-surface"}`}>
            {index < activeStep ? <IconCheck className="h-4 w-4" /> : index + 1}
          </span>
          {step}
          {index < workflowSteps.length - 1 ? <span aria-hidden="true" className="ml-1 h-px w-3 bg-line sm:ml-2 sm:w-5" /> : null}
        </li>
      ))}
    </ol>
  );
}

function WorkbookFileSlot({ title, accept, files, hint, multiple = false, onPick, disabled }) {
  const inputId = useId();
  const descriptionId = useId();
  const inputRef = useRef(null);
  const [dragging, setDragging] = useState(false);
  const [invalid, setInvalid] = useState(false);
  const hasFiles = files.length > 0;
  const formats = accept.split(",").map((format) => format.slice(1).toUpperCase()).join(", ");

  function pick(picked) {
    if (!picked.length) return;
    const accepted = picked.every((file) => fileMatchesAccept(file, accept));
    setInvalid(!accepted);
    if (accepted) onPick(multiple ? [...files, ...picked] : picked.slice(0, 1));
  }

  return (
    <div
      className="min-w-0"
      onDragOver={(event) => {
        event.preventDefault();
        if (!disabled) setDragging(true);
      }}
      onDragLeave={(event) => { if (!(event.relatedTarget instanceof Node) || !event.currentTarget.contains(event.relatedTarget)) setDragging(false); }}
      onDrop={(event) => {
        event.preventDefault();
        setDragging(false);
        if (!disabled) pick([...event.dataTransfer.files]);
      }}
    >
      <p className="mb-2 text-sm font-semibold text-ink">{title}</p>
      <div className={`min-w-0 overflow-hidden rounded-lg border focus-within:ring-2 focus-within:ring-brand focus-within:ring-offset-2 ${dragging ? "border-brand bg-brand-soft" : hasFiles ? "border-line bg-surface" : "border-dashed border-slate-300 bg-ground/50 hover:border-brand/50"} ${disabled ? "opacity-65" : ""}`}>
        <input ref={inputRef} id={inputId} type="file" aria-label={title} aria-describedby={descriptionId} accept={accept} multiple={multiple} disabled={disabled} className="sr-only" onChange={(event) => {
          pick([...event.target.files]);
          event.target.value = "";
        }} />
        {hasFiles ? (
          <ul className="max-h-44 divide-y divide-line-soft overflow-y-auto">
            {files.map((file, index) => (
              <li key={`${file.name}:${file.lastModified}:${index}`} className="flex min-w-0 items-center gap-2.5 py-2 pl-3 pr-1">
                <span aria-hidden="true" className="grid h-9 w-9 shrink-0 place-items-center rounded-lg bg-brand-soft text-brand-strong"><IconFile className="h-4 w-4" /></span>
                <span className="min-w-0 flex-1 wrap-anywhere text-sm font-medium leading-snug text-ink">{file.name}</span>
                <button type="button" aria-label={`Удалить ${file.name}`} disabled={disabled} onClick={() => {
                  setInvalid(false);
                  onPick(files.filter((_, fileIndex) => fileIndex !== index));
                  inputRef.current?.focus({ preventScroll: true });
                }} className="grid h-11 w-11 shrink-0 place-items-center rounded-lg text-ink-soft hover:bg-neutral-soft hover:text-ink disabled:cursor-wait">
                  <IconX className="h-4 w-4" />
                </button>
              </li>
            ))}
          </ul>
        ) : null}
        <label htmlFor={inputId} className={`flex min-w-0 items-center justify-center gap-2 px-3 text-sm font-medium text-brand-strong ${disabled ? "cursor-wait" : "cursor-pointer hover:bg-brand-soft/60"} ${hasFiles ? "min-h-11 border-t border-line-soft py-2" : "min-h-28 flex-col py-5"}`}>
          <IconUpload className="h-5 w-5 shrink-0" />
          <span>{hasFiles ? (multiple ? "Добавить счета" : "Заменить файл") : (multiple ? "Выбрать файлы" : "Выбрать файл")}</span>
          {!hasFiles ? <span className="text-xs font-normal text-ink-soft">или перетащите сюда</span> : null}
        </label>
      </div>
      <p id={descriptionId} role={invalid ? "alert" : undefined} className={`mt-2 text-xs leading-relaxed ${invalid ? "text-red-800" : "text-ink-soft"}`}>
        {invalid ? `Выберите файл ${formats}.` : [formats, hint].filter(Boolean).join(". ")}
      </p>
    </div>
  );
}

function WorkbookAlert({ message }) {
  return (
    <p role="alert" className="flex items-start gap-2.5 rounded-xl border border-danger/20 bg-danger-soft px-4 py-3 text-sm text-red-800">
      <span aria-hidden="true"><IconAlert className="h-5 w-5 shrink-0" /></span>
      {message}
    </p>
  );
}

function WorkbookOutputs({ files, onDownload, headingRef, previous = false }) {
  return (
    <section aria-label="Готовые файлы" className="overflow-hidden rounded-xl border border-brand/20 bg-surface">
      <div className="flex items-center gap-2.5 border-b border-brand/14 bg-brand-soft/70 px-4 py-3.5 sm:px-6">
        <span aria-hidden="true" className="grid h-7 w-7 shrink-0 place-items-center rounded-full bg-surface text-brand-strong"><IconCheck className="h-4 w-4" /></span>
        <h2 ref={headingRef} tabIndex={-1} className="text-base font-semibold">{previous ? "Последняя готовая выгрузка" : "Выгрузка готова"}</h2>
      </div>
      <ul className="divide-y divide-line">
        {files.map((file) => (
          <li key={file.id}>
            <button type="button" aria-label={file.label || file.name} onClick={() => onDownload(file)} className="flex w-full items-center gap-3 px-4 py-3 text-left hover:bg-ground focus-visible:outline-offset-[-3px] sm:px-6">
              <span aria-hidden="true" className="grid h-9 w-9 shrink-0 place-items-center rounded-lg border border-line bg-surface text-ink-soft"><IconFile className="h-5 w-5" /></span>
              <span className="min-w-0 flex-1">
                <span className="block wrap-anywhere text-sm font-semibold">{file.label || file.name}</span>
                {file.label && file.label !== file.name ? <span className="mt-0.5 block wrap-anywhere text-xs leading-relaxed text-ink-soft">{file.name}</span> : null}
              </span>
              <span aria-hidden="true" className="flex shrink-0 items-center gap-2 rounded-control border border-brand/20 bg-brand-soft px-2.5 py-2 text-sm font-semibold text-brand-strong sm:px-3">
                <IconDownload className="h-4 w-4" />
                {!file.label?.startsWith("Скачать ") ? <span className="hidden sm:inline">Скачать</span> : null}
              </span>
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}
