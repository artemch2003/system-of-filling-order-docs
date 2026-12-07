import { useEffect, useId, useMemo, useRef, useState } from "react";
import { validTaskQuantity, warehouseBalanceQuantity } from "../../features/jobs/workbookTasks.js";
import { IconAlert, IconChevron, IconSearch } from "../icons.jsx";
import { GhostButton, PrimaryButton } from "../widgets.jsx";

const noRows = [];
const quantityFormatter = new Intl.NumberFormat("ru", { maximumFractionDigits: 10 });
const quantityInput = "rounded-control border border-line bg-surface px-2.5 py-2 text-base font-semibold tabular-nums text-ink focus:outline-none focus-visible:border-brand focus-visible:ring-2 focus-visible:ring-brand-soft disabled:bg-neutral-soft";
const stockCell = "whitespace-nowrap px-3 py-3 text-right tabular-nums text-ink-soft sm:px-4";
const manualTarget = "Выберите товар из таблицы.";
const stockHeaders = {
  office_transfer: ["Склад", "Офис", "Цель", "К перемещению", "Офис после", "Склад после"],
  warehouse_balance: ["Доставка", "Тюмень", "К перемещению"],
  transit_invoices: ["В пути", "Товар в таблице"],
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

export function WorkbookTaskReview({ task, pending, onFinalize, onChange, headingRef }) {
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

  useEffect(() => {
    if (!picker && restoreFilterFocus.current) {
      warningFilter.current?.focus();
      restoreFilterFocus.current = false;
    }
  }, [picker]);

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
    if (!canFinalize) return;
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
      <form onSubmit={submit} className="min-w-0 overflow-hidden rounded-xl border border-line bg-surface">
        <div className="space-y-4 px-4 pb-4 pt-5 sm:px-6">
          <div>
            <h2 ref={headingRef} tabIndex={-1} className="text-xl font-semibold tracking-tight">Сверка позиций</h2>
            <p className="mt-1 text-sm leading-relaxed text-ink-soft">
              {balance ? "Проверьте остатки и при необходимости измените количество." : "Проверьте количества и выберите товары для позиций без соответствия."}
            </p>
          </div>
          {balance && !office ? (
            <StockShare tyumenShare={tyumenShare} ratioText={ratioText} pending={pending} onChange={changeShare} />
          ) : null}
          <div className="flex flex-wrap items-center gap-2 sm:justify-between">
            <div className="flex flex-wrap gap-1.5" role="group" aria-label="Фильтр позиций">
              <button type="button" aria-pressed={!onlyWarnings} onClick={() => setOnlyWarnings(false)} className="inline-flex min-h-9 items-center gap-1.5 rounded-control border border-line px-2.5 text-sm font-medium text-ink-soft hover:bg-neutral-soft aria-pressed:border-brand/25 aria-pressed:bg-brand-soft aria-pressed:text-brand-strong">
                Все позиции <span className="tabular-nums">{rows.length}</span>
              </button>
              <button ref={warningFilter} type="button" aria-pressed={onlyWarnings} onClick={() => setOnlyWarnings(true)} className="inline-flex min-h-9 items-center gap-1.5 rounded-control border border-line px-2.5 text-sm font-medium text-ink-soft hover:bg-neutral-soft aria-pressed:border-amber-300 aria-pressed:bg-warn-soft aria-pressed:text-amber-900">
                <span aria-hidden="true" className={warningCount ? "text-amber-700" : ""}><IconAlert className="h-4 w-4" /></span>
                На проверку <span className={`tabular-nums ${warningCount ? "font-semibold text-amber-800" : ""}`}>{warningCount}</span>
              </button>
            </div>
            <ReviewSearch value={query} onChange={setQuery} label="Поиск по названию или артикулу" />
          </div>
        </div>
        <div tabIndex={0} role="region" aria-label="Таблица сверки" className="max-h-[55vh] min-w-0 overflow-auto border-y border-line [scrollbar-color:#94a3b8_transparent] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-brand">
          <table className={`w-full border-separate border-spacing-0 text-sm ${office ? "min-w-[700px]" : "min-w-[510px]"}`}>
            <thead className="sticky top-0 z-10 bg-neutral-soft text-ink-soft">
              <tr>
                <th scope="col" className="border-b border-line px-4 py-2.5 text-left text-xs font-semibold sm:px-6">{balance ? "Позиция" : "Товар из счёта"}</th>
                {stockHeaders[task.kind].map((label, index) => (
                  <th key={label} scope="col" className={`border-b border-line px-3 py-2.5 text-xs font-semibold sm:px-4 ${!balance && index === 1 ? "text-left" : "text-right"}`}>{label}</th>
                ))}
              </tr>
            </thead>
            <tbody>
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
                  onPick={() => setPicker(item)}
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
        <div className="space-y-3 rounded-b-xl bg-ground/60 px-4 py-4 sm:px-6">
          {invalidTargets ? <ReviewWarning error>Одна строка таблицы может соответствовать только одной позиции счёта.</ReviewWarning> : null}
          {invalidQuantities ? <ReviewWarning error>{balance ? "Укажите целое количество от нуля до доступного остатка." : "Укажите неотрицательное количество."}</ReviewWarning> : null}
          {needsConfirmation ? (
            <label className="flex items-start gap-2.5 rounded-control border border-amber-200 bg-warn-soft px-3 py-2.5 text-sm leading-relaxed text-amber-950">
              <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0 accent-brand focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand" checked={confirmed} onChange={(event) => setConfirmed(event.target.checked)} disabled={pending} />
              <span>Отдельно выгрузить несопоставленные позиции ({warningCount}) и подготовить основную таблицу</span>
            </label>
          ) : null}
          <div className="flex flex-wrap items-center gap-3">
            {noOfficeTransfer ? <span className="text-sm text-ink-soft">Нет позиций для перемещения.</span> : null}
            {onlyWarnings || query ? <span className="text-sm text-ink-soft">Показано {visible.length} из {rows.length}</span> : null}
            <div className="ml-auto">
              <PrimaryButton type="submit" disabled={!canFinalize}>
                Подготовить Excel
                <span aria-hidden="true"><IconChevron className="h-4 w-4 -rotate-90" /></span>
              </PrimaryButton>
            </div>
          </div>
        </div>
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
    <fieldset className="rounded-lg border border-line bg-ground/70 px-3 pb-3.5 pt-1.5 sm:px-4">
      <legend className="px-1 text-xs font-semibold text-ink-soft">Целевое распределение</legend>
      <div className="grid grid-cols-2 gap-3 sm:flex sm:justify-between">
        {[["delivery", "Доставка, %"], ["tyumen", "Тюмень, %"]].map(([side, label]) => (
          <label key={side} className="flex min-w-0 flex-col gap-1 text-sm font-medium text-ink-soft sm:flex-row sm:items-center sm:gap-2">
            <span>{label}</span>
            <input className={`${quantityInput} w-full max-w-24`} type="number" min="0" max="100" step="any" value={ratioText(side)} onChange={(event) => onChange(side, event.target.value)} disabled={pending} required />
          </label>
        ))}
      </div>
      <div aria-hidden="true" className="mt-3 flex h-2.5 overflow-hidden rounded-full bg-line">
        {tyumenShare !== null ? (
          <>
            <div className="bg-brand" style={{ width: `${100 - tyumenShare}%` }} />
            <div className="bg-indigo-200" style={{ width: `${tyumenShare}%` }} />
          </>
        ) : null}
      </div>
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
  const showAfter = office && !invalid;
  return (
    <tr className={`[&>*]:border-b [&>*]:border-line-soft last:[&>*]:border-0 ${warning ? "bg-warn-soft/45" : "hover:bg-ground/65"}`}>
      <th scope="row" className="max-w-[25rem] px-4 py-3 text-left align-middle font-medium sm:px-6">
        {row.article ? <span className="block text-xs font-semibold text-ink-soft">{row.article}</span> : null}
        <span className="block leading-snug">{row.name}</span>
        {warning ? <span className="mt-1.5 flex items-start gap-1.5 text-xs leading-snug text-amber-900"><span aria-hidden="true"><IconAlert className="h-4 w-4 shrink-0" /></span>{warning}</span> : null}
      </th>
      {balance ? (
        <>
          <td className={stockCell}>{formatQuantity(row.delivery_stock)}</td>
          <td className={stockCell}>{formatQuantity(row.tyumen_stock)}</td>
        </>
      ) : null}
      {office ? <td className={stockCell}>{formatQuantity(row.target_stock)}</td> : null}
      <td className="w-28 px-3 py-2 text-right sm:px-4">
        <input className={`${quantityInput} w-[5.25rem] text-right aria-invalid:border-danger`} aria-label={`Количество: ${row.name}`} aria-invalid={invalid || undefined} type="number" min="0" step={balance ? "1" : "any"} max={balance ? row.delivery_stock ?? undefined : undefined} value={quantity} disabled={pending} onChange={(event) => onQuantity(event.target.value)} />
      </td>
      {office ? (
        <>
          <td className={`${stockCell} font-semibold text-ink`}>{showAfter ? formatQuantity(row.tyumen_stock + Number(quantity)) : "—"}</td>
          <td className={`${stockCell} font-semibold text-ink`}>{showAfter ? formatQuantity(row.delivery_stock - Number(quantity)) : "—"}</td>
        </>
      ) : null}
      {balance ? null : (
        <td className="w-60 px-3 py-2.5 sm:px-4">
          <button type="button" aria-label={`Выбрать товар для ${row.article || row.name}`} aria-haspopup="dialog" disabled={pending} onClick={onPick} className={`flex min-h-10 w-full items-center justify-between gap-2 rounded-control border px-2.5 py-1.5 text-left text-sm font-medium disabled:opacity-60 ${selectedProduct ? "border-line bg-surface text-ink hover:border-brand" : "border-amber-300 bg-warn-soft text-amber-950 hover:border-amber-600"}`}>
            {selectedProduct ? <span>{productLabel(selectedProduct)}</span> : <span>Выбрать товар</span>}
            <span aria-hidden="true"><IconChevron className="h-4 w-4 shrink-0" /></span>
          </button>
        </td>
      )}
    </tr>
  );
}

function ReviewWarning({ error, children }) {
  return (
    <p role={error ? "alert" : undefined} className="flex items-start gap-2 rounded-control border border-amber-200 bg-warn-soft px-3 py-2.5 text-sm text-amber-950">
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
      className="fixed inset-0 m-auto max-h-[calc(100%-2rem)] w-[calc(100%-2rem)] max-w-lg overflow-auto rounded-xl border border-line bg-surface p-0 text-ink shadow-xl backdrop:bg-ink/45"
    >
      <form
        onSubmit={(event) => { event.preventDefault(); onSelect(selection); }}
        onKeyDown={(event) => { if (event.key === "Enter" && event.target.type === "search") event.preventDefault(); }}
      >
        <div className="space-y-3 p-4 sm:p-5">
          <div>
            <h2 id={titleId} className="text-xl font-semibold tracking-tight">Товар в актуальной таблице</h2>
            <p className="mt-1 text-sm text-ink-soft">{productLabel(item.row)}</p>
          </div>
          <ReviewSearch value={query} onChange={setQuery} label="Найти товар в актуальной таблице" />
          <fieldset>
            <legend className="mb-1.5 text-sm font-medium text-ink">Соответствия</legend>
            <div className="max-h-60 divide-y divide-line-soft overflow-auto rounded-control border border-line [scrollbar-color:#94a3b8_transparent]">
              <ProductOption name={titleId} label="Оставить несопоставленным" row="" selection={selection} onSelect={setSelection} />
              {matches.map((product) => (
                <ProductOption key={product.row} name={titleId} label={productLabel(product)} row={String(product.row)} selection={selection} onSelect={setSelection} disabled={usedTargets.has(String(product.row))} />
              ))}
              {!matches.length ? <p role="status" className="px-3 py-2.5 text-sm text-ink-soft">Подходящих товаров нет.</p> : null}
            </div>
          </fieldset>
        </div>
        <div className="flex flex-wrap justify-end gap-2 border-t border-line bg-ground px-4 py-3 sm:px-5">
          <GhostButton onClick={onClose}>Отмена</GhostButton>
          <PrimaryButton type="submit">Применить</PrimaryButton>
        </div>
      </form>
    </dialog>
  );
}

function ProductOption({ name, label, row, selection, onSelect, disabled = false }) {
  const selected = selection === row;
  return (
    <label className={`flex min-h-11 items-center gap-2.5 px-3 py-2 text-sm leading-snug focus-within:ring-2 focus-within:ring-inset focus-within:ring-brand ${selected ? "bg-brand-soft text-brand-strong" : disabled ? "bg-ground/55 text-ink-soft" : "cursor-pointer hover:bg-ground"}`}>
      <input type="radio" name={name} value={row} checked={selected} onChange={() => onSelect(row)} disabled={disabled} className="h-4 w-4 shrink-0 accent-brand" />
      <span className="min-w-0 flex-1 wrap-anywhere">
        <span className="block font-medium">{label}</span>
        {row ? <span className="mt-0.5 block text-xs text-ink-soft">Строка {row}{disabled ? ", уже сопоставлена" : ""}</span> : null}
      </span>
    </label>
  );
}
