import type { Run } from "./api";

const units = ["Б", "КиБ", "МиБ", "ГиБ", "ТиБ"];
const decimal = new Intl.NumberFormat("ru-RU", { maximumFractionDigits: 1 });
export function sizeOf(bytes: number) {
  const level =
    bytes > 0
      ? Math.min(Math.floor(Math.log2(bytes) / 10), units.length - 1)
      : 0;
  return decimal.format(bytes / 1024 ** level) + " " + units[level];
}
const date = new Intl.DateTimeFormat("ru-RU", {
  day: "2-digit",
  month: "short",
  year: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
});
export function when(value: string | null | undefined) {
  return value ? date.format(new Date(value)) : "—";
}

export function actorName(login: string) {
  if (login === "legacy_unknown") return "До перехода на учётные записи";
  if (login === "watcher") return "Наблюдатель папки";
  return login;
}

export const statusLabel: Record<Run["status"], string> = {
  queued: "В очереди",
  running: "В работе",
  succeeded: "Завершён",
  failed: "Ошибка",
};
export function pending(run: Run | null | undefined) {
  return run?.status === "running" || run?.status === "queued";
}
const diagnostics: Record<string, string> = {
  invalid_name:
    "Недопустимое имя файла. Переименуйте файл и выберите его заново.",
  file_too_large: "Размер файла превышает лимит.",
  storage_error: "Не удалось сохранить файл. Проверьте доступность хранилища.",
  object_conflict: "Обнаружена ошибка целостности оригинала.",
  missing_original:
    "Оригинал отсутствует в хранилище. Проверьте целостность архива.",
  attempts_exhausted: "Все попытки обработки исчерпаны.",
  invalid_snapshot: "Не удалось прочитать версию конвейера.",
  group_depth: "Превышена допустимая глубина вызовов групп.",
  activation_limit: "Превышено допустимое число шагов.",
  context_limit: "Превышен размер контекста ветки.",
  budget_limit: "Превышен общий лимит распаковки.",
  end_failure: "Одна из веток завершилась с ошибкой.",
  deadline: "Истекло время выполнения графа.",
  yara_timeout: "Истекло время проверки YARA.",
  module_error: "Ошибка при выполнении модуля.",
  invalid_result: "Узел вернул недопустимый результат.",
  invalid_zip: "Не удалось распаковать ZIP-архив.",
  timeout: "Истекло время выполнения шага.",
  memory_limit: "Превышен лимит памяти.",
  output_limit: "Превышен размер ответа.",
  input_unavailable: "Не удалось прочитать данные входного файла.",
  runner_unavailable: "Исполнитель недоступен.",
  stat_failed: "Не удалось получить сведения о файле.",
  inbox_unavailable: "Не удалось открыть отслеживаемую папку.",
  permission_denied: "Нет доступа к файлу.",
  io_error: "Ошибка чтения или записи.",
  truncated_header: "Заголовок обрезан. Часть полей недоступна.",
  header_limit: "Заголовок выходит за пределы области проверки.",
  invalid_pdf_version: "Неверная версия в заголовке PDF.",
  invalid_png_dimensions: "Некорректные размеры PNG.",
  invalid_png_ihdr: "Ошибка в блоке IHDR файла PNG.",
  invalid_pe_offset: "Неверное смещение заголовка PE.",
  invalid_pe_signature: "Неверная сигнатура PE.",
  invalid_elf_ident: "Неверный класс или порядок байтов ELF.",
  split_zip: "Многотомный ZIP. Первая запись недоступна.",
};
export function explain(code?: string | null) {
  return code ? (diagnostics[code] ?? code) : "Файл не принят.";
}
const fieldNames: Record<string, string> = {
  chunk: "Блок",
  width: "Ширина",
  height: "Высота",
  version: "Версия",
  encoding: "Кодировка",
  class: "Разрядность",
  endianness: "Порядок байтов",
  pe_offset: "Смещение PE",
  machine: "Код машины",
  architecture: "Архитектура",
  signature: "Сигнатура",
  flags: "Флаги",
  entries: "Записей",
  method: "Метод сжатия",
  filename_length: "Длина имени",
  extra_length: "Дополнительные данные",
  compressed_size: "Сжатый размер",
  uncompressed_size: "Исходный размер",
};
export function fieldName(name: string) {
  return fieldNames[name] ?? name;
}
export function formatName(format: string) {
  if (format === "UNKNOWN") return "Неизвестный";
  if (format === "EMPTY") return "Пустой";
  return format;
}
