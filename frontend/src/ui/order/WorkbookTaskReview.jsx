import { useEffect, useId, useMemo, useRef, useState } from "react";
import { validTaskQuantity, warehouseBalanceQuantity } from "../../features/jobs/workbookTasks.js";
import { IconAlert, IconChevron, IconSearch, IconX } from "../icons.jsx";
import { PrimaryButton } from "../widgets.jsx";

const noRows = [];
const quantityFormatter = new Intl.NumberFormat("ru", { maximumFractionDigits: 10 });
const quantityInput = "min-h-11 rounded-control border border-line bg-surface px-2.5 py-2 text-base font-semibold tabular-nums text-ink focus:outline-none focus-visible:border-brand focus-visible:ring-2 focus-visible:ring-brand-soft disabled:bg-neutral-soft";
const reviewCell = "min-w-0 align-middle text-ink-soft sm:py-2.5 sm:pr-4 sm:text-right";
const mobileCellLabel = "mb-1 block text-xs font-medium leading-tight text-ink-soft sm:hidden";
const manualTarget = "Выберите товар из таблицы.";
const stockHeaders = {
  office_transfer: ["Склад", "Офис", "Цель офиса", "К перемещению"],
  warehouse_balance: ["Доставка", "Тюмень", "К перемещению"],
  transit_invoices: ["В пути", "Товар в таблице"],
};
const columnWidths = {
  office_transfer: [32, 18, 18, 14, 18],
  warehouse_balance: [49, 16, 16, 19],
  transit_invoices: [44, 18, 38],
};

function searchable(value) {
  return value.trim().toLocaleLowerCase("ru").replaceAll("ё", "е").replace(/\s+/g, " ");
}

function productLabel(product) {
  return product.article ? `${product.article} · ${product.name}` : product.name;
}

function formatQuantity(quantity) {
  return quantity == null ? "—" : quantityFormatter.format(quantity);
}

function quantityRules(balance, row) {
  return balance ? { integer: true, maximum: row.delivery_stock ?? Infinity, optional: true } : {};
}

export function WorkbookTaskReview({ task, pending, exported, dirty, error, onFinalize, onChange, headingRef }) {
  const balance = Boolean(task.balance);
  const office = task.kind === "office_transfer";
  const rows = task.balance?.rows || task.transit?.rows || noRows;
  const products = task.transit?.products || noRows;
  const productByRow = useMemo(() => new Map(products.map((product) => [String(product.row), product])), [products]);
  const [quantities, setQuantities] = useState({});
  const [targets, setTargets] = useState({});
  const [share, setShare] = useState(String(task.tyumen_share));
  const [shareChanged, setShareChanged] = useState(false);
  const [ratioSide, setRatioSide] = useState("tyumen");
  const [query, setQuery] = useState("");
  const [onlyWarnings, setOnlyWarnings] = useState(false);
  const [confirmed, setConfirmed] = useState(false);
  const [picker, setPicker] = useState(null);
  const warningFilter = useRef(null);
  const finalizeError = useRef(null);
  const pickerTrigger = useRef(null);
  const restoreFilterFocus = useRef(false);
  const validShare = validTaskQuantity(share, { maximum: 100 });
  const tyumenShare = validShare ? (ratioSide === "tyumen" ? Number(share) : 100 - Number(share)) : null;
  const ratioText = (side) => ratioSide === side ? share : tyumenShare === null ? "" : String(Number((side === "tyumen" ? tyumenShare : 100 - tyumenShare).toFixed(10)));

  const rowViews = rows.map((row) => {
    const target = String(targets[row.key] ?? row.target_row ?? "");
    const warning = balance ? row.warning : target ? "" : row.warning || manualTarget;
    const suggested = balance && shareChanged && tyumenShare !== null && !row.warning
      ? warehouseBalanceQuantity(row.delivery_stock, row.tyumen_stock, tyumenShare)
      : row.quantity;
    const quantity = quantities[row.key] ?? suggested ?? "";
    return { row, target, warning, quantity, invalid: !validTaskQuantity(String(quantity), quantityRules(balance, row)) };
  });
  const warningCount = rowViews.filter((item) => item.warning).length;
  const selectedTargets = rowViews.map((item) => item.target).filter(Boolean);
  const invalidTargets = new Set(selectedTargets).size !== selectedTargets.length || selectedTargets.some((row) => !productByRow.has(row));
  const invalidQuantities = rowViews.some((item) => item.invalid);
  const noOfficeTransfer = office && !rowViews.some((item) => Number(item.quantity) > 0);
  const matchQuery = searchable(query);
  const visible = rowViews.filter(({ row, warning }) => (!onlyWarnings || warning) && searchable(`${row.article} ${row.name}`).includes(matchQuery));
  const needsConfirmation = !balance && warningCount > 0;
  const canFinalize = !pending && (!balance || office || validShare) && !invalidQuantities && !invalidTargets && !noOfficeTransfer && (!needsConfirmation || confirmed);
  const showActions = !exported || dirty;

  useEffect(() => {
    if (picker || !pickerTrigger.current) return;
    const destination = restoreFilterFocus.current ? warningFilter.current : pickerTrigger.current;
    destination?.focus({ preventScroll: true });
    pickerTrigger.current = null;
    restoreFilterFocus.current = false;
  }, [picker]);

  useEffect(() => {
    if (error) finalizeError.current?.focus();
  }, [error]);

  function changeShare(side, input) {
    setRatioSide(side);
    setShare(input);
    setShareChanged(true);
    setQuantities((current) => Object.fromEntries(rows.filter((row) => row.warning && row.key in current).map((row) => [row.key, current[row.key]])));
    onChange();
  }

  function setTarget(value) {
    restoreFilterFocus.current = onlyWarnings && Boolean(value);
    setTargets((current) => ({ ...current, [picker.row.key]: value }));
    setConfirmed(false);
    setPicker(null);
    onChange();
  }

  function submit(event) {
    event.preventDefault();
    if (!showActions || !canFinalize) return;
    const edits = [
      ...Object.entries(quantities).map(([key, value]) => ({ key, field: "quantity", value: value === "" ? "" : String(Number(value)) })),
      ...Object.entries(targets).map(([key, value]) => ({ key, field: "target_row", value })),
    ];
    if (balance && shareChanged) edits.push({ key: "", field: "tyumen_share", value: String(tyumenShare) });
    if (needsConfirmation) edits.push({ key: "", field: "confirm_unmatched", value: "true" });
    onFinalize(edits);
  }

  return (
    <>
      <form aria-label="Сверка позиций" onSubmit={submit} className="min-w-0 rounded-xl border border-line bg-surface">
        <div className="space-y-3 px-3 py-4 sm:px-5">
          <h2 ref={headingRef} tabIndex={-1} className="text-lg font-semibold tracking-tight sm:text-xl">Сверка позиций</h2>
          {balance && !office ? (
            <StockShare tyumenShare={tyumenShare} ratioText={ratioText} pending={pending} onChange={changeShare} />
          ) : null}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex max-w-full gap-0.5 rounded-control bg-neutral-soft p-0.5" role="group" aria-label="Фильтр позиций">
              <button type="button" aria-pressed={!onlyWarnings} onClick={() => setOnlyWarnings(false)} className="min-h-10 rounded-[0.4rem] px-2 text-xs font-semibold text-ink-soft hover:text-ink aria-pressed:bg-surface aria-pressed:text-ink aria-pressed:shadow-xs sm:px-3 sm:text-sm">
                Все позиции <span className="tabular-nums">{rows.length}</span>
              </button>
              <button ref={warningFilter} type="button" aria-pressed={onlyWarnings} onClick={() => setOnlyWarnings(true)} className="min-h-10 rounded-[0.4rem] px-2 text-xs font-semibold text-ink-soft hover:text-ink aria-pressed:bg-surface aria-pressed:text-ink aria-pressed:shadow-xs sm:px-3 sm:text-sm">
                На проверку <span className={`tabular-nums ${warningCount ? "text-amber-800" : ""}`}>{warningCount}</span>
              </button>
            </div>
            <ReviewSearch value={query} onChange={setQuery} label="Поиск по названию или артикулу" />
          </div>
        </div>
        <div tabIndex={0} role="region" aria-label="Таблица сверки" className="max-h-[55svh] min-w-0 overflow-auto border-t border-line [scrollbar-color:#94a3b8_transparent] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-brand">
          <table role="table" className="block w-full border-separate border-spacing-0 text-sm sm:table sm:table-fixed">
            <colgroup className="hidden sm:table-column-group">
              {columnWidths[task.kind].map((width, index) => <col key={index} style={{ width: `${width}%` }} />)}
            </colgroup>
            <thead role="rowgroup" className="sr-only bg-neutral-soft text-ink-soft sm:not-sr-only sm:sticky sm:top-0 sm:z-10">
              <tr role="row">
                <th role="columnheader" scope="col" className="border-b border-line px-5 py-2.5 text-left text-xs font-semibold">{balance ? "Позиция" : "Товар из счёта"}</th>
                {stockHeaders[task.kind].map((label, index) => (
                  <th key={label} role="columnheader" scope="col" className={`border-b border-line py-2.5 pr-4 text-xs font-semibold ${!balance && index === 1 ? "text-left" : "text-right"}`}>
                    {label}
                    {office && index < 2 ? <span className="block font-normal">Было → станет</span> : null}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody role="rowgroup" className="block divide-y divide-line sm:table-row-group sm:divide-y-0">
              {visible.map((item) => (
                <ReviewRow
                  key={item.row.key}
                  item={item}
                  balance={balance}
                  office={office}
                  pending={pending}
                  selectedProduct={productByRow.get(item.target)}
                  onQuantity={(value) => {
                    setQuantities((current) => ({ ...current, [item.row.key]: value }));
                    onChange();
                  }}
                  onPick={(event) => {
                    pickerTrigger.current = event.currentTarget;
                    setPicker(item);
                  }}
                />
              ))}
            </tbody>
          </table>
          {!visible.length ? (
            <div className="space-y-2 px-4 py-5 sm:px-6">
              <p role="status" className="text-sm text-ink-soft">{onlyWarnings && !query ? "Позиций для проверки нет." : "Подходящих позиций нет."}</p>
              {query || onlyWarnings ? <button type="button" className="text-sm font-medium text-brand-strong underline-offset-2 hover:underline" onClick={() => { setQuery(""); setOnlyWarnings(false); }}>Сбросить фильтр</button> : null}
            </div>
          ) : null}
        </div>
        {showActions || error ? (
          <div className="rounded-b-xl border-t border-line bg-ground px-3 py-3 sm:px-5">
            {error ? <ReviewWarning error focusRef={finalizeError}>{error}</ReviewWarning> : null}
            {invalidTargets ? <ReviewWarning error>Одна строка таблицы может соответствовать только одной позиции счёта.</ReviewWarning> : null}
            {invalidQuantities ? <ReviewWarning error>{balance ? "Укажите целое количество от нуля до доступного остатка." : "Укажите неотрицательное количество."}</ReviewWarning> : null}
            {showActions ? (
              <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
                {needsConfirmation ? (
                  <label className="flex min-h-11 min-w-0 cursor-pointer items-center gap-2.5 text-sm leading-snug text-ink">
                    <input type="checkbox" className="h-4 w-4 shrink-0 accent-brand focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand" checked={confirmed} onChange={(event) => setConfirmed(event.target.checked)} disabled={pending} />
                    <span>Отдельно выгрузить несопоставленные позиции ({warningCount})</span>
                  </label>
                ) : null}
                {noOfficeTransfer ? <span className="text-sm text-ink-soft">Нет позиций для перемещения.</span> : null}
                <div className="ml-auto w-full [&>button]:w-full [&>button]:justify-center sm:w-auto">
                  <PrimaryButton type="submit" disabled={!canFinalize}>{pending ? "Готовлю Excel…" : exported ? "Обновить Excel" : "Подготовить Excel"}</PrimaryButton>
                </div>
              </div>
            ) : null}
          </div>
        ) : null}
      </form>
      {picker ? (
        <ProductPicker
          item={picker}
          products={products}
          usedTargets={new Set(selectedTargets.filter((target) => target !== picker.target))}
          onClose={() => setPicker(null)}
          onSelect={setTarget}
        />
      ) : null}
    </>
  );
}

function StockShare({ tyumenShare, ratioText, pending, onChange }) {
  return (
    <fieldset className="min-w-0 rounded-lg bg-ground px-3 pb-3 pt-2.5">
      <legend className="sr-only">Распределение остатков</legend>
      <div className="mb-2 flex items-center justify-between gap-2">
        {[["delivery", "Доставка"], ["tyumen", "Тюмень"]].map(([side, label]) => (
          <label key={side} className="flex min-w-0 flex-col gap-1 text-xs font-semibold text-ink-soft max-sm:last:items-end sm:flex-row sm:items-center sm:gap-2 sm:text-sm">
            <span>{label}</span>
            <span className="relative w-18 sm:w-20">
              <input aria-label={`${label}, %`} className={`${quantityInput} w-full appearance-[textfield] pr-6 text-right [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none`} type="number" min="0" max="100" step="any" value={ratioText(side)} onChange={(event) => onChange(side, event.target.value)} disabled={pending} required />
              <span aria-hidden="true" className="pointer-events-none absolute right-2 top-1/2 -translate-y-1/2 text-xs text-ink-soft">%</span>
            </span>
          </label>
        ))}
      </div>
      <div aria-hidden="true" className="h-1.5 overflow-hidden rounded-full bg-indigo-200">
        {tyumenShare !== null ? <div className="h-full bg-brand" style={{ width: `${100 - tyumenShare}%` }} /> : null}
      </div>
      {tyumenShare === null ? <p role="alert" className="mt-2 text-xs text-red-800">Укажите долю от 0 до 100%.</p> : null}
    </fieldset>
  );
}

function ReviewSearch({ value, onChange, label }) {
  return (
    <label className="relative block w-full min-w-0 sm:w-auto sm:min-w-64">
      <span className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-ink-soft" aria-hidden="true"><IconSearch className="h-4 w-4" /></span>
      <input type="search" aria-label={label} className="w-full rounded-control border border-line bg-surface py-2 pl-8 pr-2 text-base leading-tight outline-none placeholder:text-ink-soft focus-visible:border-brand focus-visible:ring-2 focus-visible:ring-brand-soft sm:text-sm" placeholder="Название или артикул" value={value} onChange={(event) => onChange(event.target.value)} />
    </label>
  );
}

function ReviewRow({ item, balance, office, pending, selectedProduct, onQuantity, onPick }) {
  const { row, warning, quantity, invalid } = item;
  const updatedDelivery = office && !invalid && row.delivery_stock != null ? row.delivery_stock - Number(quantity) : null;
  const updatedTyumen = office && !invalid && row.tyumen_stock != null ? row.tyumen_stock + Number(quantity) : null;
  const mobileColumns = office ? "grid-cols-2" : balance ? "grid-cols-3" : "grid-cols-[minmax(0,1fr)_minmax(0,2fr)]";
  return (
    <tr role="row" className={`grid ${mobileColumns} items-start gap-x-2 gap-y-2.5 px-3 py-3 sm:table-row sm:px-0 sm:py-0 sm:hover:bg-ground/65 sm:[&>*]:border-b sm:[&>*]:border-line-soft sm:last:[&>*]:border-0`}>
      <th role="rowheader" scope="row" className="col-span-full min-w-0 text-left align-middle font-medium sm:py-3 sm:pl-5 sm:pr-4">
        {row.article ? <span className="block text-xs font-semibold text-ink-soft">{row.article}</span> : null}
        <span className="block leading-snug wrap-anywhere">{row.name}</span>
        {warning ? <span className="mt-1 flex items-start gap-1.5 text-xs leading-snug text-amber-900"><span aria-hidden="true"><IconAlert className="h-3.5 w-3.5 shrink-0" /></span><span className="wrap-anywhere">{warning}</span></span> : null}
      </th>
      {balance ? (
        <>
          <StockReading label={office ? "Склад" : "Доставка"} before={row.delivery_stock} after={updatedDelivery} />
          <StockReading label={office ? "Офис" : "Тюмень"} before={row.tyumen_stock} after={updatedTyumen} />
        </>
      ) : null}
      {office ? <StockReading label="Цель офиса" before={row.target_stock} /> : null}
      <td role="cell" className={reviewCell}>
        <span aria-hidden="true" className={mobileCellLabel}>{balance ? "Переместить" : "В пути"}</span>
        <input className={`${quantityInput} w-full max-w-28 text-right aria-invalid:border-danger`} aria-label={`Количество: ${row.name}`} aria-invalid={invalid || undefined} type="number" min="0" step={balance ? "1" : "any"} max={balance ? row.delivery_stock ?? undefined : undefined} value={quantity} disabled={pending} onChange={(event) => onQuantity(event.target.value)} />
      </td>
      {balance ? null : (
        <td role="cell" className={reviewCell}>
          <span aria-hidden="true" className={mobileCellLabel}>Товар в таблице</span>
          <button type="button" aria-label={`Выбрать товар для ${row.article || row.name}`} aria-haspopup="dialog" disabled={pending} onClick={onPick} className={`flex min-h-11 w-full items-center justify-between gap-1.5 rounded-control border px-2.5 py-1.5 text-left text-sm font-medium leading-snug disabled:opacity-60 ${selectedProduct ? "border-line bg-surface text-ink hover:border-brand" : "border-amber-200 bg-warn-soft text-amber-950 hover:border-amber-600"}`}>
            <span className="min-w-0 wrap-anywhere">{selectedProduct ? productLabel(selectedProduct) : "Выбрать товар"}</span>
            <span aria-hidden="true" className="shrink-0"><IconChevron className="h-4 w-4" /></span>
          </button>
        </td>
      )}
    </tr>
  );
}

function StockReading({ label, before, after }) {
  const changed = after != null && after !== before;
  return (
    <td role="cell" className={`${reviewCell} tabular-nums`}>
      <span aria-hidden="true" className={mobileCellLabel}>{label}</span>
      <span className="block py-2.5 wrap-anywhere sm:inline sm:py-0">
        {formatQuantity(before)}
        {changed ? <><span aria-hidden="true"> → </span><span className="sr-only"> станет </span><strong className="font-semibold text-ink">{formatQuantity(after)}</strong></> : null}
      </span>
    </td>
  );
}

function ReviewWarning({ error, focusRef, children }) {
  return (
    <p ref={focusRef} tabIndex={focusRef ? -1 : undefined} role={error ? "alert" : undefined} className="mb-2 flex items-start gap-2 text-sm text-red-800">
      <span aria-hidden="true"><IconAlert className="h-4 w-4" /></span>
      {children}
    </p>
  );
}

function ProductPicker({ item, products, usedTargets, onClose, onSelect }) {
  const dialog = useRef(null);
  const titleId = useId();
  const [query, setQuery] = useState("");
  const [selection, setSelection] = useState(item.target);
  const matchQuery = searchable(query);
  const matches = products.filter((product) => searchable(`${productLabel(product)} ${product.row}`).includes(matchQuery));
  useEffect(() => {
    const element = dialog.current;
    element.showModal();
    return () => { if (element.open) element.close(); };
  }, []);

  return (
    <dialog
      ref={dialog}
      aria-labelledby={titleId}
      onCancel={(event) => { event.preventDefault(); onClose(); }}
      className="fixed inset-x-0 bottom-0 top-auto m-auto mb-0 max-h-[min(88dvh,38rem)] w-full max-w-none overflow-y-auto rounded-t-xl border border-line bg-surface p-0 text-ink shadow-xl backdrop:bg-ink/45 sm:inset-0 sm:mb-auto sm:w-[calc(100%-2rem)] sm:max-w-lg sm:rounded-xl"
    >
      <form
        className="flex max-h-[inherit] min-h-0 flex-col"
        onSubmit={(event) => { event.preventDefault(); onSelect(selection); }}
        onKeyDown={(event) => { if (event.key === "Enter" && event.target.type === "search") event.preventDefault(); }}
      >
        <div className="space-y-3 px-4 pb-3 pt-4 sm:px-5 sm:pt-5">
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <h2 id={titleId} className="text-lg font-semibold leading-tight tracking-tight sm:text-xl">Товар в актуальной таблице</h2>
              <p className="mt-1 line-clamp-2 text-sm text-ink-soft wrap-anywhere">{productLabel(item.row)}</p>
            </div>
            <button type="button" aria-label="Закрыть" onClick={onClose} className="grid h-11 w-11 shrink-0 place-items-center rounded-control text-ink-soft hover:bg-neutral-soft hover:text-ink">
              <span aria-hidden="true"><IconX className="h-5 w-5" /></span>
            </button>
          </div>
          <ReviewSearch value={query} onChange={setQuery} label="Найти товар в актуальной таблице" />
        </div>
        <div role="group" aria-label="Соответствия" className="max-h-80 min-h-0 divide-y divide-line-soft overflow-auto border-y border-line [scrollbar-color:#94a3b8_transparent]">
          <ProductOption name={titleId} label="Оставить несопоставленным" row="" selection={selection} onSelect={setSelection} />
          {matches.map((product) => (
            <ProductOption key={product.row} name={titleId} label={productLabel(product)} row={String(product.row)} selection={selection} onSelect={setSelection} disabled={usedTargets.has(String(product.row))} />
          ))}
          {!matches.length ? <p role="status" className="px-4 py-3 text-sm text-ink-soft sm:px-5">Подходящих товаров нет.</p> : null}
        </div>
        <div className="flex shrink-0 justify-end bg-ground px-4 pt-3 pb-[max(0.75rem,env(safe-area-inset-bottom))] sm:px-5">
          <PrimaryButton type="submit">Применить</PrimaryButton>
        </div>
      </form>
    </dialog>
  );
}

function ProductOption({ name, label, row, selection, onSelect, disabled = false }) {
  const selected = selection === row;
  return (
    <label className={`flex min-h-11 items-center gap-2.5 px-4 py-2.5 text-sm leading-snug focus-within:ring-2 focus-within:ring-inset focus-within:ring-brand sm:px-5 ${selected ? "bg-brand-soft text-brand-strong" : disabled ? "bg-ground/55 text-ink-soft" : "cursor-pointer hover:bg-ground"}`}>
      <input type="radio" name={name} value={row} checked={selected} onChange={() => onSelect(row)} disabled={disabled} className="h-4 w-4 shrink-0 accent-brand" />
      <span className="min-w-0 flex-1 wrap-anywhere">
        <span className="block font-medium">{label}</span>
        {row ? <span className="mt-0.5 block text-xs text-ink-soft">Строка {row}{disabled ? ", уже сопоставлена" : ""}</span> : null}
      </span>
    </label>
  );
}
