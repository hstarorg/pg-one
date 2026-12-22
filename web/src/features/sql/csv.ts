const SIGNED_NUMERIC_LITERAL_RE = /^\s*[+-]?(?:\d+(?:\.\d+)?|\.\d+)(?:[eE][+-]?\d+)?\s*$/;

function shouldEscapeFormula(value: unknown, text: string): boolean {
  if (typeof value !== "string") return false;
  if (!/^[\s\t\r]*[=+\-@]/.test(text)) return false;
  // PostgreSQL numeric/decimal/bigint columns arrive as strings (e.g. "-49.50"); keep pure numbers intact.
  if (SIGNED_NUMERIC_LITERAL_RE.test(text)) return false;
  return true;
}

function csvField(value: unknown): string {
  if (value === null || value === undefined) return "";
  let text = typeof value === "object" ? JSON.stringify(value) : String(value);
  // Spreadsheet imports can interpret non-numeric text starting with a formula marker.
  if (shouldEscapeFormula(value, text)) text = "'" + text;
  return '"' + text.replaceAll('"', '""') + '"';
}

export function downloadQueryCSV(columns: string[], rows: unknown[][], databaseName: string) {
  const records = [columns, ...rows].map((row) => row.map(csvField).join(","));
  const href = URL.createObjectURL(new Blob([records.join("\r\n") + "\r\n"], { type: "text/csv;charset=utf-8" }));
  const link = document.createElement("a");
  link.href = href;
  link.download = (databaseName.replace(/[^a-zA-Z0-9_.-]/g, "_") || "query") + ".csv";
  link.click();
  window.setTimeout(() => URL.revokeObjectURL(href), 1000);
}
