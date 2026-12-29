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
  await page.evaluate(() => {
    Object.defineProperty(window, "isSecureContext", { value: false, configurable: true });
    Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
    (window as unknown as { __httpCopied?: string }).__httpCopied = "";
    document.addEventListener(
      "copy",
      () => {
        const el = document.activeElement as HTMLTextAreaElement | null;
        (window as unknown as { __httpCopied?: string }).__httpCopied =
          el && "selectionStart" in el ? el.value.slice(el.selectionStart ?? 0, el.selectionEnd ?? 0) : "";
      },
      { once: true },
    );
  });
  await page.getByRole("button", { name: "Copy startup command" }).click();
  await expect(page.getByRole("button", { name: "Copied!" })).toBeVisible();
  expect(await page.evaluate(() => (window as unknown as { __httpCopied?: string }).__httpCopied)).toBe(cmdText);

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
