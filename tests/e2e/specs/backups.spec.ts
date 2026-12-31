import { unlink, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { expect, test } from "../fixtures";

test("onboard outbound pg-one agent, verify Disk repository, schedule backups, run Full/Diff, and record restore drill", async ({
  authedPage: page,
  workspace,
  spawnAgent,
}) => {
  await page.getByRole("link", { name: "Backups", exact: true }).click();
  await expect(page).toHaveURL(/\/backups$/);
  await expect(page.getByRole("heading", { name: "pgBackRest Physical Backups" })).toBeVisible();

  // 1. Issue one-time outbound pull token for this server
  await page.getByRole("button", { name: "Connect backup agent" }).click();
  await page.getByRole("button", { name: "Generate agent token" }).click();
  const cmdPre = page.locator("pre").filter({ hasText: "./pg-one agent --server-url=" });
  await expect(cmdPre).toBeVisible();
  const cmdText = (await cmdPre.textContent()) ?? "";
  const tokenMatch = /--token=(pga_[a-f0-9]+)/.exec(cmdText);
  expect(tokenMatch).not.toBeNull();
  const agentToken = tokenMatch![1]!;

  // Simulate non-HTTPS LAN access (`isSecureContext === false`, `navigator.clipboard === undefined`) inside open Dialog
  // AND macOS Safari/Firefox behavior where clicking a button does NOT move document.activeElement inside the dialog.
  await page.evaluate(() => {
    Object.defineProperty(window, "isSecureContext", { value: false, configurable: true });
    Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
    if (document.activeElement instanceof HTMLElement) {
      document.activeElement.blur();
    }
    document.addEventListener("mousedown", (e) => e.preventDefault(), { capture: true, once: true });
  });
  await page.getByRole("button", { name: "Copy startup command" }).click();
  await expect(page.getByRole("button", { name: "Copied!" })).toBeVisible();
  // Verify the copied value is actually written into the clipboard by pasting into a real input
  await page.evaluate(() => {
    const dialog = document.querySelector('[role="dialog"]')!;
    const input = document.createElement("textarea");
    input.id = "__e2e_paste_probe";
    dialog.appendChild(input);
  });
  await page.locator("#__e2e_paste_probe").click();
  await page.keyboard.press(process.platform === "darwin" ? "Meta+v" : "Control+v");
  expect(await page.locator("#__e2e_paste_probe").inputValue()).toBe(cmdText);
  await page.evaluate(() => document.getElementById("__e2e_paste_probe")?.remove());

  await page.getByRole("button", { name: "Done" }).click();

  // 2. Launch real compiled `pg-one agent` subprocess against this isolated control plane
  const agent = await spawnAgent({
    token: agentToken,
    systemIdentifier: workspace.systemIdentifier,
  });

  // 3. Configure Disk repository & queue stanza initialization + WAL archive verification
  await page.getByRole("button", { name: "Configure repository" }).click();
  await page.getByLabel("Persistent directory path (on the database host)").fill(agent.diskRepoDir);
  const autoVerifyBox = page.getByRole("checkbox", {
    name: /Immediately queue stanza initialization/,
  });
  if (!(await autoVerifyBox.isChecked())) {
    await autoVerifyBox.click();
  }
  await page.getByRole("button", { name: "Save repository" }).click();
  await expect(page.getByText("Repository readable")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText("Agent online")).toBeVisible();

  // 4. Enable automatic Weekly Full + Daily Differential schedule
  await page.getByRole("button", { name: "Schedule", exact: true }).click();
  await page.getByRole("button", { name: "Save schedules" }).click();
  await expect(page.getByText("Active", { exact: true })).toBeVisible();

  // 5. Run initial Full backup -> then Differential backup
  await page.getByRole("button", { name: "Run Full backup" }).click();
  await expect(page.getByText("Repository backup sets (1 available)")).toBeVisible({ timeout: 10_000 });

  await page.getByRole("button", { name: "Run Differential" }).click();
  await expect(page.getByText("Repository backup sets (2 available)")).toBeVisible({ timeout: 10_000 });

  // 6. Inspect isolated restore guide & record manual restore verification drill
  await page.getByRole("button", { name: "Restore guide & drill" }).first().click();
  await page
    .getByLabel("Verification notes")
    .fill("Restored onto isolated PG 18 container :55432 and verified customers");
  await page.getByRole("button", { name: "Record restore drill" }).click();
  await expect(page.getByText("Restore verified")).toBeVisible();
  await expect(page.getByText("Drill verified")).toBeVisible();

  await page.getByRole("button", { name: "Restore guide & drill" }).first().click();
  await page.getByRole("button", { name: "Run isolated restore drill" }).click();
  await expect(page.getByText("Start the agent with --allow-restore-drills to run an isolated restore.", { exact: true })).toBeVisible();
});

test("configures S3 repository, runs automated isolated restore drill, and cancels active backup run", async ({
  authedPage: page,
  workspace,
  spawnAgent,
}) => {
  await page.getByRole("link", { name: "Backups", exact: true }).click();
  await expect(page).toHaveURL(/\/backups$/);

  // 1. Issue agent token & launch agent with --allow-restore-drills + S3 env credentials
  await page.getByRole("button", { name: "Connect backup agent" }).click();
  await page.getByRole("button", { name: "Generate agent token" }).click();
  const cmdPre = page.locator("pre").filter({ hasText: "./pg-one agent --server-url=" });
  await expect(cmdPre).toBeVisible();
  const tokenMatch = /--token=(pga_[a-f0-9]+)/.exec((await cmdPre.textContent()) ?? "");
  expect(tokenMatch).not.toBeNull();
  await page.getByRole("button", { name: "Done" }).click();

  const agent = await spawnAgent({
    token: tokenMatch![1]!,
    systemIdentifier: workspace.systemIdentifier,
    allowRestoreDrills: true,
    fakePgTools: true,
    env: {
      AWS_ACCESS_KEY_ID: "AKIAE2ETESTKEY123456",
      AWS_SECRET_ACCESS_KEY: "E2ESecretKeyValue987654321",
    },
  });

  // 2. Configure S3 Object Storage repository (also toggling IAM role vs env vars credential modes)
  await page.getByRole("button", { name: "Configure repository" }).click();
  const repoDialog = page.getByRole("dialog");
  await repoDialog.getByLabel("Storage backend").click();
  await page.getByRole("option", { name: "S3 Object Storage" }).click();

  await repoDialog.getByLabel("Agent credential source").click();
  await page.getByRole("option", { name: "IAM instance / pod role" }).click();
  await expect(repoDialog.getByLabel("Access key env var")).not.toBeVisible();
  await repoDialog.getByLabel("Agent credential source").click();
  await page.getByRole("option", { name: "Agent host env vars" }).click();
  await expect(repoDialog.getByLabel("Access key env var")).toBeVisible();

  await repoDialog.getByLabel("S3 bucket").fill("pgone-e2e-backups");
  await repoDialog.getByLabel("Region").fill("us-east-1");
  await repoDialog.getByLabel("Repository path prefix").fill("/e2e-cluster");
  const autoVerifyBox = repoDialog.getByRole("checkbox", {
    name: /Immediately queue stanza initialization/,
  });
  if (!(await autoVerifyBox.isChecked())) {
    await autoVerifyBox.click();
  }
  await repoDialog.getByRole("button", { name: "Save repository" }).click();
  await expect(page.getByText("Repository readable")).toBeVisible({ timeout: 10_000 });

  // 3. Run Full backup -> trigger automated isolated restore drill
  await page.getByRole("button", { name: "Run Full backup" }).click();
  await expect(page.getByText("Repository backup sets (1 available)")).toBeVisible({ timeout: 10_000 });

  await page.getByRole("button", { name: "Restore guide & drill" }).first().click();
  await page.getByRole("button", { name: "Run isolated restore drill" }).click();
  await expect(page.getByText("Restore verified")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText("Drill verified")).toBeVisible();
  await expect(page.getByText("RESTORE DRILL", { exact: true })).toBeVisible();

  // 4. Slow differential backup -> live cancellation from Execution history
  const sleepFlag = join(agent.stateDir, "BACKUP_SLEEP_SEC");
  await writeFile(sleepFlag, "10");
  try {
    await page.getByRole("button", { name: "Run Differential" }).click();
    const cancelBtn = page.getByRole("region", { name: /Execution history/ }).getByRole("button", { name: "Cancel", exact: true });
    await expect(cancelBtn).toBeVisible({ timeout: 5_000 });
    await cancelBtn.click();
    await expect(page.getByText("Cancelled", { exact: true })).toBeVisible({ timeout: 10_000 });
  } finally {
    await unlink(sleepFlag).catch(() => {});
  }
});

test("copies text and runs SQL workbench on a real non-secure HTTP LAN origin", async ({
  page,
  appURL,
  workspace,
}) => {
  const lanURL = appURL.replace("127.0.0.1", "pgone.lan");

  // Sign in through Chromium so requests resolve via --host-resolver-rules (real non-secure HTTP origin)
  await page.goto(`${lanURL}/login`);
  await page.getByLabel("Username").fill("admin");
  await page.getByLabel("Password").fill("admin-e2e-password");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page).toHaveURL(/\/servers/);

  // 1. Open Backups on real plain HTTP (window.isSecureContext === false, navigator.clipboard === undefined)
  await page.goto(`${lanURL}/servers/${workspace.serverId}/backups`);
  expect(await page.evaluate(() => ({ secure: window.isSecureContext, hasClipboard: Boolean(navigator.clipboard) }))).toEqual({
    secure: false,
    hasClipboard: false,
  });

  // Helper that pastes the OS/browser clipboard into a temporary textarea inside the active scope
  const readPastedClipboard = async (insideDialog: boolean): Promise<string> => {
    await page.evaluate((inDlg) => {
      const root = inDlg ? document.querySelector('[role="dialog"]')! : document.body;
      const input = document.createElement("textarea");
      input.id = "__lan_paste_probe";
      root.appendChild(input);
    }, insideDialog);
    await page.locator("#__lan_paste_probe").click();
    await page.keyboard.press(process.platform === "darwin" ? "Meta+v" : "Control+v");
    const val = await page.locator("#__lan_paste_probe").inputValue();
    await page.evaluate(() => document.getElementById("__lan_paste_probe")?.remove());
    return val;
  };

  await page.getByRole("button", { name: "Connect backup agent" }).click();
  await page.getByRole("button", { name: "Generate agent token" }).click();
  const cmdPre = page.locator("pre").filter({ hasText: "./pg-one agent --server-url=" });
  await expect(cmdPre).toBeVisible();
  const cmdText = (await cmdPre.textContent()) ?? "";

  await page.getByRole("button", { name: "Copy startup command" }).click();
  await expect(page.getByRole("button", { name: "Copied!" })).toBeVisible();
  expect(await readPastedClipboard(true)).toBe(cmdText);
  await page.getByRole("button", { name: "Done" }).click();

  // 2. Roles modal on real plain HTTP: Generate & copy random auto-reveals and copies exact password
  await page.getByRole("link", { name: "Roles & Grants", exact: true }).click();
  await page.getByRole("button", { name: "Create role", exact: true }).click();
  const roleDialog = page.getByRole("dialog", { name: "Create PostgreSQL user role" });
  const rolePassInput = roleDialog.getByLabel("Initial password");
  await expect(rolePassInput).toHaveAttribute("type", "password");
  await roleDialog.getByRole("button", { name: "Generate & copy random" }).click();
  await expect(rolePassInput).toHaveAttribute("type", "text");
  await expect(roleDialog.getByRole("button", { name: "Generated & copied!" })).toBeVisible();
  const generatedPass = await rolePassInput.inputValue();
  expect(generatedPass.length).toBeGreaterThanOrEqual(16);
  expect(await readPastedClipboard(true)).toBe(generatedPass);
  await roleDialog.getByRole("button", { name: "Cancel" }).click();

  // 3. SQL Workbench on real plain HTTP (crypto.randomUUID is undefined): new tab, cell dblclick copy & CellInspectorDialog copy
  await page.getByRole("link", { name: "SQL Workbench", exact: true }).click();
  await page.getByRole("button", { name: "+ New tab" }).click();
  const editor = page.getByRole("textbox", { name: "SQL query editor" });
  await editor.fill(`SELECT 'http-cell-token' AS label, '{"mode":"plain-http"}'::jsonb AS info;`);
  await page.getByRole("button", { name: "Run read-only query" }).click();

  await page.getByRole("cell", { name: "http-cell-token", exact: true }).dblclick();
  await expect(page.getByText("Copied cell")).toBeVisible();
  expect(await readPastedClipboard(false)).toBe("http-cell-token");

  await page.getByRole("button", { name: /plain-http/ }).click();
  const inspectorDialog = page.getByRole("dialog");
  await expect(inspectorDialog).toBeVisible();
  await inspectorDialog.getByRole("button", { name: "Copy", exact: true }).click();
  await expect(inspectorDialog.getByRole("button", { name: "Copied!" })).toBeVisible();
  expect(await readPastedClipboard(true)).toContain('"mode": "plain-http"');
  await inspectorDialog.getByRole("button", { name: "Close" }).click();

  // 4. Catalog relation page on real plain HTTP: Copy qualified identifier
  await page.getByRole("link", { name: "Databases", exact: true }).click();
  await page.locator('[role="tree"]').getByRole("link", { name: /customers/ }).click();
  await page.getByRole("button", { name: "Copy identifier" }).click();
  await expect(page.getByText('Copied "public"."customers"')).toBeVisible();
  expect(await readPastedClipboard(false)).toBe('"public"."customers"');
});
