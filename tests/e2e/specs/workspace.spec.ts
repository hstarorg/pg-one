import { spawn } from "node:child_process";
import { chmod, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, test } from "../fixtures";

test("register real PostgreSQL server, update settings, browse object tree, query SQL workbench, rollout change ticket, and retire", async ({
  page,
  appURL,
}) => {
  const pgHost = process.env.PGONE_TEST_PG_HOST ?? "127.0.0.1";
  const pgPort = process.env.PGONE_TEST_PG_PORT ?? "5432";
  const pgDb = process.env.PGONE_TEST_PG_DATABASE ?? "postgres";
  const adminUser = process.env.PGONE_TEST_PG_ADMIN_USER ?? "pgone_admin";
  const adminPass = process.env.PGONE_TEST_PG_ADMIN_PASSWORD ?? "admin-secret-123";

  // Bootstrap administrator
  await page.goto(appURL);
  await page.getByLabel("Username").fill("admin");
  await page.getByLabel("Password").fill("admin888");
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page).toHaveURL(/\/servers$/);

  // 1. Register a real PostgreSQL server with live connection verification
  await page.getByRole("button", { name: "Add first server" }).click();
  await expect(page).toHaveURL(/\/servers\/new$/);

  await page.getByLabel("Display name").fill("Primary Cluster");
  await page.getByLabel("Host").fill(pgHost);
  await page.getByLabel("Port").fill(pgPort);
  await page.getByLabel("Maintenance database").fill(pgDb);
  await page.getByLabel("Admin role").fill(adminUser);
  await page.locator("#admin-password").fill(adminPass);

  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByText("Verified", { exact: true })).toBeVisible();
  await expect(page.getByText(/PostgreSQL \d+/)).toBeVisible();

  await page.getByRole("button", { name: "Register server" }).click();
  await expect(page).toHaveURL(/\/servers\/srv_[0-9a-f]+$/);
  await expect(page.getByRole("heading", { name: "Primary Cluster" })).toBeVisible();

  // Re-test stored encrypted connection on Overview page
  await page.getByRole("button", { name: "Re-test connection" }).click();
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();

  // 2. Test connection on Server Settings (catch wrong connection password first, then verify stored password & save rename)
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await expect(page).toHaveURL(/\/settings$/);

  await page.getByLabel("Admin connection password").fill("wrong-password-check");
  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByText("Failed", { exact: true })).toBeVisible();
  await expect(page.getByText(/Probe failed at AUTH stage/)).toBeVisible();

  await page.getByLabel("Admin connection password").fill("");
  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByText("Verified", { exact: true })).toBeVisible();

  await page.getByLabel("Display name").fill("Primary Production PG");
  await page.getByRole("button", { name: "Save connection settings" }).click();
  await expect(page.getByText(/Settings verified, saved/)).toBeVisible();
  await expect(page.getByText("server.settings.updated")).toBeVisible();

  await page.reload();
  await expect(page.getByLabel("Display name")).toHaveValue("Primary Production PG");
  await expect(page.getByText("server.registered")).toBeVisible();

  // 3. Real PostgreSQL Databases object tree -> Create database & schema -> Table structure & live data preview
  await page.getByRole("link", { name: "Databases", exact: true }).click();
  await expect(page).toHaveURL(/\/databases$/);

  await page.getByRole("button", { name: "+ New database" }).click();
  await page.getByLabel("Database name").fill("billing_e2e");
  await page.getByRole("button", { name: "Create database" }).click();
  await expect(page).toHaveURL(/\/databases\/dbr_[0-9a-f]+$/);
  await expect(page.getByRole("heading", { name: "billing_e2e" })).toBeVisible();

  await page.getByRole("button", { name: "+ New schema" }).click();
  await page.getByLabel("Schema name").fill("ledger_ops");
  await page.getByRole("button", { name: "Create schema" }).click();
  await expect(page.getByRole("heading", { name: "ledger_ops" })).toBeVisible();

  // Inspect live public.customers table structure + READ ONLY data preview in postgres database
  await page.locator('[role="tree"]').getByRole("link", { name: /customers/ }).click();
  await expect(page.getByRole("heading", { name: "public.customers" })).toBeVisible();

  await page.getByRole("tab", { name: "Data preview" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();

  // 4. Carry preview query into live read-only SQL workbench, verify query history, block DML, and carry into Ticket
  await page.getByRole("button", { name: "Open in SQL workbench" }).click();
  await expect(page).toHaveURL(/\/sql$/);
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();
  await expect(page.getByText(`role: ${adminUser}`)).toBeVisible();

  await page.getByLabel("SQL query editor").fill("UPDATE public.customers SET plan = 'pro' WHERE email = 'lin.mei@acme.io';");
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByText(/blocked in read-only workbench/)).toBeVisible();
  await expect(page.getByText("rejected", { exact: true }).first()).toBeVisible();

  await page.getByRole("button", { name: "Carry into new Ticket" }).click();
  await expect(page).toHaveURL(/\/tickets\/new$/);
  await expect(page.getByText("All policy checks passed")).toBeVisible();

  await page.getByLabel("Change reason / issue reference").fill("Upgrade customer plan to pro");
  await page.getByRole("button", { name: "Create ticket" }).click();
  await expect(page).toHaveURL(/\/tickets\/tkt_[0-9a-f]+$/);
  await expect(page.getByText("Ready to execute")).toBeVisible();

  await page.getByRole("button", { name: "Execute ticket…" }).first().click();
  await page.getByRole("button", { name: "Confirm & execute now" }).click();
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible();
  await expect(page.getByText("Committed", { exact: true })).toBeVisible();
  await expect(page.getByText("1 row(s)")).toBeVisible();

  // 5. Roles & Grants: create LOGIN role with SCRAM-SHA-256, apply app_ro template, and inspect live ACLs + search_path
  await page.getByRole("link", { name: "Roles & Grants", exact: true }).click();
  await expect(page).toHaveURL(/\/roles$/);

  await page.getByRole("button", { name: "Create role" }).click();
  await page.getByLabel("Role name").fill("reporting_bot_e2e");
  await page.getByLabel("Initial password").fill("ReportBot88!");
  await page.getByRole("button", { name: "Create role", exact: true }).last().click();
  await expect(page).toHaveURL(/\/roles\/\d+$/);
  await expect(page.getByRole("heading", { name: "reporting_bot_e2e" })).toBeVisible();

  await page.getByRole("button", { name: "Grant template" }).click();
  await page.getByRole("button", { name: /app_ro/ }).click();
  await page.getByRole("button", { name: "Execute grant manifest" }).click();
  await expect(page.getByText(/Applied app_ro template/)).toBeVisible();
  await expect(page.getByText(/app_ro · Read-Only Query/)).toBeVisible();
  await expect(page.getByText(/Auto-inherited future objects:/)).toBeVisible();
  await expect(page.getByText(/search_path=/).first()).toBeVisible();

  // Verify Catalog & Role UI write actions were recorded as tagged Tickets with redacted password SQL
  await page.getByRole("link", { name: "Tickets", exact: true }).click();
  await expect(page).toHaveURL(/\/tickets$/);
  await expect(page.getByText("Role & Grant").first()).toBeVisible();
  await expect(page.getByText("Catalog UI").first()).toBeVisible();
  await page.getByRole("link", { name: /Create PostgreSQL role "reporting_bot_e2e"/ }).click();
  await expect(page.getByText("PASSWORD '********'")).toBeVisible();
  await expect(page.locator("body")).not.toContainText("ReportBot88!");

  // 6. Backups & Outbound `pg-one agent` Pull workflow:
  //    Issue agent token -> launch real compiled `pg-one agent` subprocess -> configure Disk repository ->
  //    verify stanza -> run Full & Differential backups -> record isolated restore drill!
  await page.getByRole("link", { name: "Backups", exact: true }).click();
  await expect(page).toHaveURL(/\/backups$/);
  await expect(page.getByRole("heading", { name: "pgBackRest Physical Backups" })).toBeVisible();

  // Read system_identifier from Overview or Server Settings so our simulated PGDATA matches the live cluster
  const overviewRes = await page.request.get(`${appURL}/api/v1/servers`);
  const serversJson = (await overviewRes.json()) as { servers: Array<{ probe?: { systemIdentifier?: string } }> };
  const liveSysId = serversJson.servers[0]?.probe?.systemIdentifier ?? "7100200300400500600";

  const e2eBackupDir = await mkdtemp(join(tmpdir(), "pgone-e2e-backup-"));
  const pgDataDir = join(e2eBackupDir, "pgdata");
  const diskRepoDir = join(e2eBackupDir, "repo1");
  const agentWorkDir = join(e2eBackupDir, "agent-work");
  const fakeStateDir = join(e2eBackupDir, "fake-state");
  await mkdir(join(pgDataDir, "global"), { recursive: true });
  await mkdir(diskRepoDir, { recursive: true });
  await mkdir(fakeStateDir, { recursive: true });

  const ctrlBuf = Buffer.alloc(64);
  ctrlBuf.writeBigUInt64LE(BigInt(liveSysId), 0);
  await writeFile(join(pgDataDir, "global", "pg_control"), ctrlBuf);

  const fakePgBackRest = join(e2eBackupDir, "fake-pgbackrest");
  await writeFile(
    fakePgBackRest,
    `#!/usr/bin/env python3
import json, os, sys, time
state_file = ${JSON.stringify(join(fakeStateDir, "stanza.json"))}
args = sys.argv[1:]
if "version" in args:
    print("pgBackRest 2.53.1")
    sys.exit(0)
stanza = "primary-production-pg"
btype = "full"
cmd = ""
for a in args:
    if a.startswith("--stanza="): stanza = a.split("=", 1)[1]
    elif a.startswith("--type="): btype = a.split("=", 1)[1]
    elif not a.startswith("--"): cmd = a
st = json.load(open(state_file)) if os.path.exists(state_file) else {"created": False, "backups": [], "seq": 0}
if cmd == "stanza-create":
    st["created"] = True
    json.dump(st, open(state_file, "w"))
    sys.exit(0)
if cmd == "check":
    sys.exit(0 if st["created"] else 55)
if cmd == "backup":
    st["seq"] += 1
    now_sec = int(time.time())
    fulls = [b for b in st["backups"] if b["type"] == "full"]
    actual = "full" if (btype == "diff" and not fulls) else btype
    prior = fulls[-1]["label"] if actual == "diff" else ""
    ts = time.strftime("%Y%m%d-%H%M%S", time.gmtime(now_sec)) + f"{st['seq']:02d}"
    label = f"{ts}F" if actual == "full" else f"{prior}_{ts}D"
    st["backups"].append({
        "label": label, "type": actual, "prior": prior, "error": False,
        "timestamp": {"start": now_sec, "stop": now_sec + 1},
        "info": {"size": 67108864, "repository": {"size": 33554432, "delta": 33554432 if actual == "full" else 4194304}},
        "archive": {"start": "000000010000000100000001", "stop": "000000010000000100000002"}
    })
    json.dump(st, open(state_file, "w"))
    sys.exit(0)
if cmd == "info":
    print(json.dumps([{"name": stanza, "status": {"code": 0 if st["created"] else 1, "message": "ok"}, "db": [{"id": 1, "system-id": int(${JSON.stringify(liveSysId)}), "version": 180000}], "backup": st["backups"]}]))
    sys.exit(0)
sys.exit(2)
`,
  );
  await chmod(fakePgBackRest, 0o755);

  await page.getByRole("button", { name: "Connect backup agent" }).click();
  await page.getByRole("button", { name: "Generate agent token" }).click();
  const cmdPre = page.locator("pre").filter({ hasText: "./pg-one agent --server-url=" });
  await expect(cmdPre).toBeVisible();
  const cmdText = (await cmdPre.textContent()) ?? "";
  const tokenMatch = /--token=(pga_[a-f0-9]+)/.exec(cmdText);
  expect(tokenMatch).not.toBeNull();
  const agentToken = tokenMatch![1];
  await page.getByRole("button", { name: "Done" }).click();

  const binPath = process.env.PGONE_E2E_BINARY!;
  const agentProc = spawn(
    binPath,
    [
      "agent",
      `--server-url=${appURL}`,
      `--token=${agentToken}`,
      `--pg-data=${pgDataDir}`,
      `--work-dir=${agentWorkDir}`,
      `--pgbackrest-bin=${fakePgBackRest}`,
      "--poll-wait=5",
    ],
    { stdio: ["ignore", "pipe", "pipe"] },
  );

  try {
    // Configure Disk repository & auto-verify stanza
    await page.getByRole("button", { name: "Configure repository" }).click();
    await page.getByLabel("Persistent directory path (on the database host)").fill(diskRepoDir);
    const autoVerifyBox = page.getByRole("checkbox", {
      name: /Immediately queue stanza initialization/,
    });
    if (!(await autoVerifyBox.isChecked())) {
      await autoVerifyBox.click();
    }
    await page.getByRole("button", { name: "Save repository" }).click();
    await expect(page.getByText("Repository readable")).toBeVisible({ timeout: 10_000 });
    await expect(page.getByText("Agent online")).toBeVisible();

    // Configure Weekly Full + Daily Diff schedule
    await page.getByRole("button", { name: "Schedule", exact: true }).click();
    await page.getByRole("button", { name: "Save schedules" }).click();
    await expect(page.getByText("Active", { exact: true })).toBeVisible();

    // Run initial Full backup -> then Differential backup
    await page.getByRole("button", { name: "Run Full backup" }).click();
    await expect(page.getByText("Repository backup sets (1 available)")).toBeVisible({ timeout: 10_000 });

    await page.getByRole("button", { name: "Run Differential" }).click();
    await expect(page.getByText("Repository backup sets (2 available)")).toBeVisible({ timeout: 10_000 });

    // Open Restore guide & record isolated restore drill verification
    await page.getByRole("button", { name: "Restore guide & drill" }).first().click();
    await page.getByLabel("Verification notes").fill("Restored onto isolated PG 18 container :55432 and verified customers");
    await page.getByRole("button", { name: "Record restore drill" }).click();
    await expect(page.getByText("Restore verified")).toBeVisible();
    await expect(page.getByText("Drill verified")).toBeVisible();
  } finally {
    agentProc.kill("SIGTERM");
    await new Promise((r) => {
      agentProc.once("exit", r);
      setTimeout(r, 1500);
    });
    await rm(e2eBackupDir, { recursive: true, force: true });
  }

  // 7. Retire server connection and return to empty state
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await page.getByRole("checkbox", { name: "Confirm no active jobs are running" }).click();
  await page.getByRole("button", { name: "Retire server" }).click();
  await expect(page).toHaveURL(/\/servers$/);
  await expect(page.getByRole("heading", { name: "No PostgreSQL servers registered yet" })).toBeVisible();
});
