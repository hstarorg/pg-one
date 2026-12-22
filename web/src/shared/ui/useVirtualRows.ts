import { useCallback, useEffect, useRef, useState } from "react";

export interface VirtualWindow {
  containerRef: React.RefObject<HTMLDivElement | null>;
  onScroll: () => void;
  isVirtualized: boolean;
  startIndex: number;
  endIndex: number;
  topPaddingPx: number;
  bottomPaddingPx: number;
}

const VIRTUALIZE_THRESHOLD = 80;

/**
 * Lightweight fixed-estimate row virtualizer for native HTML <table> grids.
 * Keeps <= 80-row batches unvirtualized for zero overhead, and virtualizes large
 * 100–1,000+ row result sets using aria-hidden top/bottom spacer rows.
 */
export function useVirtualRows(
  totalRows: number,
  estimatedRowHeight = 36,
  overscan = 16,
  defaultViewportHeight = 560,
): VirtualWindow {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const [scrollTop, setScrollTop] = useState(0);
  const [viewportHeight, setViewportHeight] = useState(defaultViewportHeight);
  const rafRef = useRef<number | null>(null);

  const isVirtualized = totalRows > VIRTUALIZE_THRESHOLD;

  useEffect(() => {
    setScrollTop(0);
    if (containerRef.current) {
      containerRef.current.scrollTop = 0;
    }
  }, [totalRows]);

  useEffect(() => {
    if (!isVirtualized) return;
    const el = containerRef.current;
    if (!el) return;
    setViewportHeight(el.clientHeight || defaultViewportHeight);
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver((entries) => {
      const h = entries[0]?.contentRect.height;
      if (h && h > 0) setViewportHeight(h);
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, [isVirtualized, defaultViewportHeight]);

  useEffect(() => {
    return () => {
      if (rafRef.current !== null) {
        cancelAnimationFrame(rafRef.current);
      }
    };
  }, []);

  const onScroll = useCallback(() => {
    if (!isVirtualized || rafRef.current !== null) return;
    rafRef.current = requestAnimationFrame(() => {
      rafRef.current = null;
      if (containerRef.current) {
        setScrollTop(containerRef.current.scrollTop);
      }
    });
  }, [isVirtualized]);

  if (!isVirtualized) {
    return {
      containerRef,
      onScroll,
      isVirtualized: false,
      startIndex: 0,
      endIndex: totalRows,
      topPaddingPx: 0,
      bottomPaddingPx: 0,
    };
  }

  const rawStart = Math.floor(scrollTop / estimatedRowHeight) - overscan;
  const startIndex = Math.max(0, Math.min(totalRows, rawStart));
  const visibleCount = Math.ceil(viewportHeight / estimatedRowHeight) + overscan * 2;
  const endIndex = Math.max(startIndex, Math.min(totalRows, startIndex + visibleCount));

  return {
    containerRef,
    onScroll,
    isVirtualized: true,
    startIndex,
    endIndex,
    topPaddingPx: startIndex * estimatedRowHeight,
    bottomPaddingPx: Math.max(0, (totalRows - endIndex) * estimatedRowHeight),
  };
}
