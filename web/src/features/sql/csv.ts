function csvField(value: unknown): string {
  if (value === null || value === undefined) return "";
  let text = typeof value === "object" ? JSON.stringify(value) : String(value);
  // Spreadsheet imports can interpret text starting with a formula marker.
  if (typeof value === "string" && /^[\s]*[=+\-@]/.test(text)) text = "'" + text;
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
