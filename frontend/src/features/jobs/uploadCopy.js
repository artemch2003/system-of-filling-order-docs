export const excelAcceptHint = "Подходят .xlsx и .xlsm.";
export const legacyExcelAccept = ".xlsx,.xlsm,.xls";
export const legacyExcelAcceptHint = "Подходят .xlsx, .xlsm и .xls.";

export function fileMatchesAccept(file, accept) {
  if (!accept) return true;
  const name = String(file?.name || "").toLowerCase();
  return String(accept)
    .split(",")
    .map((part) => part.trim().toLowerCase())
    .filter(Boolean)
    .some((ext) => name.endsWith(ext));
}

export const northDuplicateFileMessage = "Все выбранные бланки уже добавлены.";

export const northMissingCityBlankMessage = "Добавьте хотя бы один бланк города.";

export function orderUploadSteps() {
  return [
    { n: 1, title: "Таблица продаж из 1С" },
    { n: 2, title: "Бланк поставщика" },
  ];
}

export function northUploadSteps() {
  return [
    { n: 1, title: "Бланки городов" },
    { n: 2, title: "Таблица офиса Тюмени, если нужно учесть остатки" },
    { n: 3, title: "Таблица склада доставки, если Тюмень ведётся в двух местах" },
  ];
}

export function selectedFileCountLabel(count) {
  const n = Number(count) || 0;
  if (n <= 0) return "Файлы не выбраны.";
  if (n === 1) return "Выбран 1 файл.";
  return `Выбрано файлов: ${n}.`;
}

export function orderSelectedCount(sourceFile, blankFiles = {}, warehouseFile = null) {
  return Number(Boolean(sourceFile)) + Object.values(blankFiles).filter(Boolean).length + Number(Boolean(warehouseFile));
}

export function sameSelectedFile(left, right) {
  const leftName = String(left?.name || "").trim().toLowerCase();
  return Boolean(leftName && leftName === String(right?.name || "").trim().toLowerCase());
}

export function northSelectedCount({ files = [], homeFiles = [], proffFiles = [], tyumenFile, warehouseFile } = {}) {
  return files.length + homeFiles.length + proffFiles.length + Number(Boolean(tyumenFile)) + Number(Boolean(warehouseFile));
}
