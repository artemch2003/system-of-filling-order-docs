import { useRef, useState } from "react";
import { blankSlotsForSource, looksLikeChristinaSource } from "../../features/brands/brandPresentation.js";
import { excelAcceptHint, fileMatchesAccept, legacyExcelAccept, legacyExcelAcceptHint, orderSelectedCount, orderUploadSteps, selectedFileCountLabel } from "../../features/jobs/uploadCopy.js";
import { IconCheck, IconChevron, IconFile, IconUpload } from "../icons.jsx";
import { PrimaryButton, ProgressBar, StageHeading } from "../widgets.jsx";

export function UploadStage({
  recalculate = false,
  onRecalculate,
  orderMonth = "",
  onOrderMonth,
  sourceFile,
  warehouseFile,
  blankFiles,
  onSource,
  onWarehouse,
  onBlank,
  onHome,
  onProcess,
  processing,
  status,
  progress,
  error,
}) {
  const [twoLocations, setTwoLocations] = useState(Boolean(warehouseFile));
  const slots = blankSlotsForSource(sourceFile?.name);
  const steps = orderUploadSteps();
  const ready = Boolean(sourceFile && (!twoLocations || warehouseFile) && (recalculate || slots.filter((slot) => !slot.optional).every((slot) => blankFiles[slot.id])));
  const selectedCount = orderSelectedCount(sourceFile, blankFiles, warehouseFile);
  return (
    <div className="mx-auto flex h-full max-w-2xl flex-col justify-center px-6">
      <StageHeading index="01" kicker="Бланк закупки" title="Загрузите файлы">
        <ol className="mt-3 max-w-lg list-none text-[16px] leading-relaxed text-[var(--color-ink-soft)]">
          {(recalculate ? [steps[0]] : steps).map((step) => (
            <li key={step.n}>
              {step.n}. {step.title}
            </li>
          ))}
        </ol>
        <p className="mt-2 text-[14px] text-[var(--color-ink-faint)]">
          {selectedFileCountLabel(selectedCount)}
          {looksLikeChristinaSource(sourceFile?.name) ? " Похоже, Christina: достаточно одного бланка." : ""}
        </p>
      </StageHeading>

      <label className="mt-5 flex cursor-pointer items-center gap-3 text-[15px]">
        <input type="checkbox" checked={recalculate} disabled={processing} onChange={(event) => onRecalculate?.(event.target.checked)} />
        Пересчёт таблицы без бланка поставщика
      </label>
      {recalculate ? <label className="mt-3 block text-[14px]">Месяц заказа<input type="month" aria-label="Месяц заказа" className="input mt-1" value={orderMonth} onChange={(event) => onOrderMonth?.(event.target.value)} disabled={processing} /></label> : null}
      {recalculate ? <p className="mt-2 text-[13px] text-[var(--color-ink-soft)]">Обновим рекомендации, сохраним заказ по факту и комментарии.</p> : null}
      <label className="mt-7 flex min-h-11 cursor-pointer items-center gap-3 rounded-xl border border-[var(--color-line)] bg-[var(--color-surface)] px-4 py-3 text-[15px] font-medium transition-colors hover:border-[var(--color-ink-faint)]">
        <input
          type="checkbox"
          checked={twoLocations}
          onChange={(event) => {
            setTwoLocations(event.target.checked);
            if (!event.target.checked) onWarehouse(null);
          }}
        />
        <span>
          Учитывать второй склад Тюмени
          <span className="mt-0.5 block text-[13px] font-normal text-[var(--color-ink-soft)]">Продажи и остатки офиса и склада будут объединены перед расчётом.</span>
        </span>
      </label>

      <div className={`mt-4 grid gap-4 ${slots.length > 1 || twoLocations ? "sm:grid-cols-3" : "sm:grid-cols-2"}`}>
        <Dropzone
          title={`${steps[0].n}. ${twoLocations ? "Таблица офиса Тюмени" : steps[0].title}`}
          hint={legacyExcelAcceptHint}
          file={sourceFile}
          accept={legacyExcelAccept}
          inputLabel="Таблица продаж из 1С"
          tour="source"
          onPick={onSource}
        />
        {twoLocations ? (
          <Dropzone
            title="2. Таблица склада доставки"
            hint={legacyExcelAcceptHint}
            file={warehouseFile}
            accept={legacyExcelAccept}
            inputLabel="Таблица склада доставки"
            onPick={onWarehouse}
          />
        ) : null}
        {(recalculate ? [] : slots).map((slot, index) => (
          <Dropzone
            key={slot.id}
            title={`${index + (twoLocations ? 3 : 2)}. ${slot.optional ? `${slot.label} (необязательно)` : slot.label}`}
            hint={slot.optional ? excelAcceptHint : ".xlsx, .xlsm · .xls для NOVACUTAN"}
            file={blankFiles[slot.id] || null}
            accept={slot.accept}
            inputLabel={slot.label}
            tour={index === 0 ? "blank" : undefined}
            onPick={(file) => onBlank(slot.id, file)}
          />
        ))}
      </div>

      {error ? (
        <div role="alert" className="mt-4 rounded-lg border border-[var(--color-danger)]/25 bg-[var(--color-danger-soft)] px-4 py-3 text-[15px] text-[var(--color-danger)]">
          {error}
        </div>
      ) : null}
      {processing && <ProgressBar value={progress} label={status || "Обработка..."} />}

      <div className="mt-8 flex items-center justify-between">
        <button
          type="button"
          onClick={onHome}
          disabled={processing}
          className="flex items-center gap-1.5 rounded-xl px-4 py-2.5 text-[15px] font-medium text-[var(--color-ink-soft)] transition hover:bg-[var(--color-line-soft)] disabled:opacity-40"
        >
          <IconChevron className="h-4 w-4 rotate-90" />
          К выгрузкам
        </button>
        <PrimaryButton dataTour="process" onClick={onProcess} disabled={!ready || processing}>
          {processing ? status || "Обработка..." : "Обработать"}
          <IconChevron className="h-4 w-4 -rotate-90" />
        </PrimaryButton>
      </div>
    </div>
  );
}

function Dropzone({ title, hint, file, accept, onPick, tour, inputLabel = title }) {
  const [drag, setDrag] = useState(false);
  const inputRef = useRef(null);
  return (
    <div
      data-tour={tour}
      onDragOver={(event) => {
        event.preventDefault();
        setDrag(true);
      }}
      onDragLeave={() => setDrag(false)}
      onDrop={(event) => {
        event.preventDefault();
        setDrag(false);
        const next = event.dataTransfer.files[0];
        if (next && fileMatchesAccept(next, accept)) onPick(next);
      }}
      className={`relative rounded-xl border-2 border-dashed p-6 transition ${
        file
          ? "border-[var(--color-ok)] bg-[var(--color-ok-soft)]"
          : drag
            ? "border-[var(--color-brand)] bg-[var(--color-brand-soft)]"
            : "border-[var(--color-line)] bg-[var(--color-surface)] hover:border-[var(--color-ink-faint)]"
      }`}
    >
      <input
        ref={inputRef}
        type="file"
        accept={accept}
        aria-label={inputLabel}
        className="hidden"
        onChange={(event) => {
          const next = event.target.files?.[0] || null;
          if (!next || fileMatchesAccept(next, accept)) onPick(next);
        }}
      />
      <div className="mb-2 flex items-center justify-between">
        <span className="text-[15px] font-semibold">{title}</span>
        {file && (
          <span className="grid h-5 w-5 place-items-center rounded-full bg-[var(--color-ok)] text-white">
            <IconCheck className="h-3 w-3" />
          </span>
        )}
      </div>
      {file ? (
        <div className="flex items-center gap-2.5">
          <IconFile className="h-8 w-8 shrink-0 text-[var(--color-ok)]" />
          <div className="min-w-0 flex-1">
            <div className="truncate font-mono text-[13px] font-medium">{file.name}</div>
            <button
              type="button"
              onClick={() => {
                if (inputRef.current) inputRef.current.value = "";
                onPick(null);
              }}
              className="mt-0.5 text-[11px] font-medium text-[var(--color-ink-soft)] underline-offset-2 hover:underline"
            >
              Заменить
            </button>
          </div>
        </div>
      ) : (
        <button type="button" onClick={() => inputRef.current?.click()} className="flex w-full flex-col items-start gap-1 text-left">
          <IconUpload className="h-8 w-8 text-[var(--color-ink-faint)]" />
          <span className="mt-1 text-[14px] font-medium text-[var(--color-brand)]">Выбрать файл</span>
          <span className="text-[13px] text-[var(--color-ink-faint)]">{hint}</span>
        </button>
      )}
    </div>
  );
}
