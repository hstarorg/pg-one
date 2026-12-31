/**
 * Copies plain text to the system clipboard across both HTTPS/localhost
 * (`navigator.clipboard`) and plain HTTP LAN/IP deployments (`execCommand("copy")`).
 */
export async function copyToClipboard(text: string): Promise<boolean> {
  if (typeof window !== "undefined" && window.isSecureContext && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fall through to DOM selection + copy-event fallback if Clipboard API permission is denied.
    }
  }

  return copyViaExecCommand(text);
}

function findCopyContainer(activeEl: HTMLElement | null): HTMLElement {
  const activeDialog = activeEl?.closest<HTMLElement>('[role="dialog"], [role="alertdialog"], dialog[open]');
  if (activeDialog) return activeDialog;

  // On macOS Safari/Firefox (or after clicking static text), clicking a button inside a modal dialog
  // does not move document.activeElement inside the dialog. Always mount inside the topmost open dialog
  // so Base UI's FloatingFocusManager / inert backdrop does not block focus or selection.
  const openDialogs = document.querySelectorAll<HTMLElement>(
    '[role="dialog"]:not([aria-hidden="true"]):not([inert]), [role="alertdialog"]:not([aria-hidden="true"]):not([inert]), dialog[open]',
  );
  if (openDialogs.length > 0) {
    return openDialogs.item(openDialogs.length - 1)!;
  }
  return document.body;
}

function copyViaExecCommand(text: string): boolean {
  if (typeof document === "undefined" || !document.body) return false;

  const activeEl = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  const container = findCopyContainer(activeEl);

  const selection = typeof window !== "undefined" ? window.getSelection() : null;
  const savedRanges: Range[] = [];
  if (selection) {
    for (let i = 0; i < selection.rangeCount; i++) {
      savedRanges.push(selection.getRangeAt(i).cloneRange());
    }
  }

  let copiedByEvent = false;
  const handleCopy = (event: ClipboardEvent) => {
    if (!event.clipboardData) return;
    event.clipboardData.setData("text/plain", text);
    event.preventDefault();
    copiedByEvent = true;
  };
  document.addEventListener("copy", handleCopy, true);

  let tempEl: HTMLElement | null = null;
  try {
    // 1. Primary fallback: off-screen selectable <textarea> mounted inside the active focus scope
    const textarea = document.createElement("textarea");
    textarea.value = text;
    textarea.setAttribute("aria-hidden", "true");
    textarea.tabIndex = -1;
    textarea.style.cssText =
      "position:fixed;top:0;left:0;width:2em;height:2em;padding:0;border:0;margin:0;" +
      "opacity:0.001;font-size:16px;background:transparent;color:transparent;" +
      "user-select:text;-webkit-user-select:text;";
    container.appendChild(textarea);
    tempEl = textarea;

    selection?.removeAllRanges();
    textarea.focus({ preventScroll: true });
    textarea.select();
    textarea.setSelectionRange(0, textarea.value.length);

    if (document.execCommand("copy") || copiedByEvent) {
      return true;
    }

    // 2. Secondary fallback for WebKit/mobile cases where textarea focus/selection is restricted:
    //    select a Range over a temporary <span> and trigger execCommand("copy").
    container.removeChild(textarea);
    tempEl = null;

    const span = document.createElement("span");
    span.textContent = text;
    span.setAttribute("aria-hidden", "true");
    span.style.cssText =
      "position:fixed;top:0;left:0;opacity:0.001;white-space:pre;" +
      "user-select:text;-webkit-user-select:text;";
    container.appendChild(span);
    tempEl = span;

    if (selection) {
      const range = document.createRange();
      range.selectNodeContents(span);
      selection.removeAllRanges();
      selection.addRange(range);
    }

    return document.execCommand("copy") || copiedByEvent;
  } catch {
    return copiedByEvent;
  } finally {
    document.removeEventListener("copy", handleCopy, true);
    if (activeEl && activeEl !== document.body && activeEl.isConnected) {
      activeEl.focus({ preventScroll: true });
    } else if (container !== document.body) {
      container.focus({ preventScroll: true });
    }
    if (tempEl && tempEl.parentNode) {
      tempEl.parentNode.removeChild(tempEl);
    }
    if (selection) {
      selection.removeAllRanges();
      for (const range of savedRanges) {
        try {
          selection.addRange(range);
        } catch {
          // Ignore if previously selected nodes were detached
        }
      }
    }
  }
}
