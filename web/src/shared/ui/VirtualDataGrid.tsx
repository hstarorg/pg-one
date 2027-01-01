import { memo, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "./button";
import { Dialog, DialogClose, DialogContent, DialogTitle } from "./dialog";
import { useVirtualRows } from "./useVirtualRows";

export interface VirtualGridColumn {
  name: string;
  typeLabel?: string;
}

function VirtualDataGridInner<T>({
  columns,
  rows,
  getCellValue,
  isLoading = false,
  loadingMessage,
  emptyMessage,
  maxHeightPx = 540,
  onCopyCell,
  onExpandCell,
}: {
  columns: VirtualGridColumn[];
  rows: T[];
  getCellValue: (row: T, colName: string, colIndex: number) => unknown;
  isLoading?: boolean;
  loadingMessage?: string;
  emptyMessage: string;
  maxHeightPx?: number;
  onCopyCell?: (raw: unknown) => void;
  onExpandCell: (title: string, content: string) => void;
}) {
  const { t } = useTranslation();
  const resolvedLoadingMessage = loadingMessage ?? t("common.grid.loadingRows");
  const virtual = useVirtualRows(isLoading ? 0 : rows.length, 36, 16, maxHeightPx);
  const colSpan = Math.max(1, columns.length);
  const visibleRows = virtual.isVirtualized ? rows.slice(virtual.startIndex, virtual.endIndex) : rows;

  return (
    <div
      ref={virtual.containerRef}
      onScroll={virtual.onScroll}
      style={virtual.isVirtualized ? { maxHeight: maxHeightPx } : undefined}
      className={
        virtual.isVirtualized
          ? "overflow-auto rounded-md border border-border"
          : "overflow-x-auto rounded-md border border-border"
      }
    >
      <table className="w-full border-collapse text-left font-mono text-xs">
        <thead className={virtual.isVirtualized ? "sticky top-0 z-10" : undefined}>
          <tr className="border-b border-border bg-[#fbfbf9] text-muted-foreground">
            {columns.map((col, idx) => (
              <th key={`${col.name}-${idx}`} className="px-3 py-2.5 whitespace-nowrap">
                <span className="font-semibold text-foreground">{col.name}</span>
                {col.typeLabel && (
                  <span className="ml-1.5 text-[10px] font-normal text-muted-foreground">{col.typeLabel}</span>
                )}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="divide-y divide-border">
          {isLoading ? (
            <tr>
              <td colSpan={colSpan} className="px-4 py-8 text-center font-sans text-muted-foreground">
                {resolvedLoadingMessage}
              </td>
            </tr>
          ) : rows.length === 0 ? (
            <tr>
              <td colSpan={colSpan} className="px-4 py-7 text-center font-sans text-muted-foreground">
                {emptyMessage}
              </td>
            </tr>
          ) : (
            <>
              {virtual.topPaddingPx > 0 && (
                <tr aria-hidden="true">
                  <td colSpan={colSpan} style={{ height: virtual.topPaddingPx, padding: 0, border: 0 }} />
                </tr>
              )}
              {visibleRows.map((row, idx) => {
                const rIdx = virtual.startIndex + idx;
                return (
                  <tr key={rIdx} className="hover:bg-accent/30">
                    {columns.map((col, cIdx) => {
                      const val = getCellValue(row, col.name, cIdx);
                      return (
                        <td
                          key={`${col.name}-${cIdx}`}
                          className="max-w-[260px] px-3 py-2 align-top"
                          onDoubleClick={onCopyCell ? () => onCopyCell(val) : undefined}
                          title={onCopyCell ? t("common.grid.doubleClickToCopy") : undefined}
                        >
                          <DataCellValue column={col.name} value={val} onExpand={onExpandCell} />
                        </td>
                      );
                    })}
                  </tr>
                );
              })}
              {virtual.bottomPaddingPx > 0 && (
                <tr aria-hidden="true">
                  <td colSpan={colSpan} style={{ height: virtual.bottomPaddingPx, padding: 0, border: 0 }} />
                </tr>
              )}
            </>
          )}
        </tbody>
      </table>
    </div>
  );
}

export const VirtualDataGrid = memo(VirtualDataGridInner) as typeof VirtualDataGridInner;

function DataCellValue({
  column,
  value,
  onExpand,
}: {
  column: string;
  value: unknown;
  onExpand: (title: string, content: string) => void;
}) {
  const { t } = useTranslation();
  if (value === null || value === undefined) {
    return <span className="italic text-muted-foreground">NULL</span>;
  }
  if (value === "") {
    return <span className="text-muted-foreground">&quot;&quot;</span>;
  }
  if (typeof value === "object") {
    const pretty = JSON.stringify(value, null, 2);
    const compact = JSON.stringify(value);
    return (
      <button
        type="button"
        onClick={() => onExpand(t("common.grid.columnJsonTitle", { column }), pretty)}
        className="max-w-full truncate rounded bg-accent/60 px-1.5 py-0.5 text-left text-primary hover:bg-accent"
        title={t("common.grid.clickToInspectJson")}
      >
        {compact}
      </button>
    );
  }
  const text = String(value);
  if (text.length > 46) {
    return (
      <button
        type="button"
        onClick={() => onExpand(t("common.grid.columnTitle", { column }), text)}
        className="max-w-full truncate text-left underline decoration-dotted underline-offset-2"
      >
        {text.slice(0, 46)}…
      </button>
    );
  }
  return <span className="whitespace-nowrap">{text}</span>;
}

export function CellInspectorDialog({
  cell,
  onClose,
  onCopy,
}: {
  cell: { title: string; content: string } | null;
  onClose: () => void;
  onCopy?: (content: string) => boolean | Promise<boolean> | void;
}) {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    setCopied(false);
  }, [cell]);

  async function handleCopy() {
    if (!cell || !onCopy) return;
    const res = await onCopy(cell.content);
    if (res !== false) {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    }
  }

  return (
    <Dialog open={cell !== null} onOpenChange={(open) => !open && onClose()}>
      <DialogContent size="lg">
        <DialogTitle className="font-mono text-base">{cell?.title}</DialogTitle>
        <pre className="max-h-80 overflow-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-xs leading-relaxed">
          {cell?.content}
        </pre>
        <div className="flex justify-end gap-2">
          {onCopy && (
            <Button type="button" variant="ghost" size="sm" onClick={() => void handleCopy()}>
              {copied ? t("common.copied") : t("common.copy")}
            </Button>
          )}
          <DialogClose render={<Button type="button" variant="outline" size="sm" />}>{t("common.close")}</DialogClose>
        </div>
      </DialogContent>
    </Dialog>
  );
}
