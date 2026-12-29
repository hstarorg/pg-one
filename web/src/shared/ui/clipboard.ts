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
      // Fall through to DOM selection copy if Clipboard API permission is denied.
    }
  }

  if (typeof document === "undefined") return false;

  const activeEl = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  // Mount inside any open modal dialog so Base UI's focus trap does not steal focus before execCommand.
  const container = activeEl?.closest('[role="dialog"]') ?? document.body;

  const textarea = document.createElement("textarea");
  textarea.value = text;
  textarea.setAttribute("readonly", "");
  textarea.setAttribute("aria-hidden", "true");
  textarea.style.cssText =
    "position:fixed;top:0;left:0;width:1px;height:1px;padding:0;border:0;opacity:0;pointer-events:none;";

  container.appendChild(textarea);
  try {
    textarea.focus({ preventScroll: true });
    textarea.select();
    textarea.setSelectionRange(0, textarea.value.length);
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    container.removeChild(textarea);
    activeEl?.focus({ preventScroll: true });
  }
}
