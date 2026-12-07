export const workbookModes = {
  warehouse_balance: { label: "Между складами", request: "warehouse-balance" },
  office_transfer: { label: "Склад → офис Тюмени", request: "office-transfer" },
  transit_invoices: { label: "Товар в пути", request: "transit-invoices" },
};

export function isWorkbookTask(type) {
  return Object.hasOwn(workbookModes, type);
}

export function jobTypeLabel(type) {
  if (type === "north_merge") return "Север";
  if (type === "table_recalculate") return "Пересчёт";
  return isWorkbookTask(type) ? workbookModes[type].label : "Бланк";
}

export function warehouseBalanceQuantity(delivery, tyumen, share) {
  const minimum = tyumen <= 1 && delivery >= 4 && delivery <= 20 ? (delivery < 6 ? 2 : 4) : 0;
  const proportional = Math.ceil((delivery + tyumen) * share / 100 - tyumen - 1e-10);
  const quantity = Math.min(Math.floor(delivery), Math.max(minimum, proportional));
  return quantity === 1 ? 0 : quantity;
}

export function validTaskQuantity(value, { integer = false, maximum = Infinity, optional = false } = {}) {
  if (value === "") return optional;
  const number = Number(value);
  return Number.isFinite(number) && number >= 0 && number <= maximum && (!integer || Number.isSafeInteger(number));
}
