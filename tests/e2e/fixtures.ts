import { spawn, type ChildProcess } from "node:child_process";
import { chmod, copyFile, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test as base, expect, type APIRequestContext, type Page } from "@playwright/test";

const here = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(here, "../..");
const fakePgBackRestSrc = join(repoRoot, "tests/integration/testdata/fake-pgbackrest.py");

export interface PgTestTarget {
  host: string;
  port: number;
  database: string;
  adminUsername: string;
  adminPassword: string;
  queryUsername: string;
  queryPassword: string;
}

export interface BootstrappedWorkspace {
  serverId: string;
  serverName: string;
  systemIdentifier: string;
  pg: PgTestTarget;
}

export interface AgentHarness {
  diskRepoDir: string;
  pgDataDir: string;
  workDir: string;
  stateDir: string;
  stop: () => Promise<void>;
}

export interface SpawnAgentOptions {
  token: string;
  systemIdentifier: string;
  allowRestoreDrills?: boolean;
  fakePgTools?: boolean;
  env?: Record<string, string>;
}

async function getFreePort(): Promise<number> {
  return new Promise((resolvePort, reject) => {
    const srv = createServer();
    srv.listen(0, "127.0.0.1", () => {
      const addr = srv.address();
      if (addr && typeof addr === "object") {
        const { port } = addr;
        srv.close(() => resolvePort(port));
      } else {
        srv.close(() => reject(new Error("Could not allocate free TCP port")));
      }
    });
    srv.on("error", reject);
  });
}

async function waitForHealthz(baseURL: string, timeoutMs = 10_000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${baseURL}/healthz`);
      if (res.ok) return;
    } catch {
      // Server still booting
    }
    await new Promise((r) => setTimeout(r, 50));
  }
  throw new Error(`Timed out waiting for ${baseURL}/healthz`);
}

async function terminateProcess(proc: ChildProcess, timeoutMs = 2000): Promise<void> {
  if (proc.exitCode !== null) return;
  proc.kill("SIGTERM");
  await new Promise((resolveExit) => {
    proc.once("exit", resolveExit);
    setTimeout(() => {
      if (proc.exitCode === null) {
        proc.kill("SIGKILL");
      }
      resolveExit(undefined);
    }, timeoutMs);
  });
}

export function getPgTestTarget(): PgTestTarget {
  return {
    host: process.env.PGONE_TEST_PG_HOST ?? "127.0.0.1",
    port: Number(process.env.PGONE_TEST_PG_PORT ?? "5432"),
    database: process.env.PGONE_TEST_PG_DATABASE ?? "postgres",
    adminUsername: process.env.PGONE_TEST_PG_ADMIN_USER ?? "pgone_admin",
    adminPassword: process.env.PGONE_TEST_PG_ADMIN_PASSWORD ?? "admin-secret-123",
    queryUsername: process.env.PGONE_TEST_PG_QUERY_USER ?? "pgone_reader",
    queryPassword: process.env.PGONE_TEST_PG_QUERY_PASSWORD ?? "reader-secret-123",
  };
}

export function uniqueSuffix(): string {
  return `${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`;
}

async function apiBootstrapAdminAndServer(
  request: APIRequestContext,
  appURL: string,
  serverName = "E2E Primary PG",
): Promise<BootstrappedWorkspace> {
  const pg = getPgTestTarget();
  const headers = { Origin: appURL };

  const setupRes = await request.post(`${appURL}/api/v1/setup`, {
    headers,
    data: { username: "admin", password: "admin-e2e-password" },
  });
  expect(setupRes.status(), await setupRes.text()).toBe(201);

  const loginRes = await request.post(`${appURL}/api/v1/session`, {
    headers,
    data: { username: "admin", password: "admin-e2e-password" },
  });
  expect(loginRes.status(), await loginRes.text()).toBe(200);

  const srvRes = await request.post(`${appURL}/api/v1/servers`, {
    headers,
    data: {
      name: serverName,
      host: pg.host,
      port: pg.port,
      maintenanceDatabase: pg.database,
      tlsMode: "disable",
      adminUsername: pg.adminUsername,
      adminPassword: pg.adminPassword,
      queryConnectionEnabled: false,
    },
  });
  expect(srvRes.status(), await srvRes.text()).toBe(201);

  const created = (await srvRes.json()) as {
    id: string;
    name: string;
    probe?: { systemIdentifier?: string };
  };

  return {
    serverId: created.id,
    serverName: created.name,
    systemIdentifier: created.probe?.systemIdentifier ?? "7100200300400500600",
    pg,
  };
}

export const test = base.extend<{
  appURL: string;
  workspace: BootstrappedWorkspace;
  authedPage: Page;
  spawnAgent: (opts: SpawnAgentOptions) => Promise<AgentHarness>;
}>({
  // Optional Playwright Chromium V8 block-level JS coverage capture when PGONE_E2E_COVERAGE=1
  page: async ({ page }, use, testInfo) => {
    const collectCoverage = process.env.PGONE_E2E_COVERAGE === "1";
    const cdp = collectCoverage ? await page.context().newCDPSession(page) : null;
    if (cdp) {
      await cdp.send("Profiler.enable");
      await cdp.send("Profiler.startPreciseCoverage", { callCount: true, detailed: true });
    }
    try {
      await use(page);
    } finally {
      if (cdp) {
        try {
          const { result } = await cdp.send("Profiler.takePreciseCoverage");
          await cdp.send("Profiler.stopPreciseCoverage");
          const assetEntries = result
            .filter((entry) => entry.url.includes("/assets/") && entry.url.endsWith(".js"))
            .map((entry) => ({ url: entry.url, functions: entry.functions }));
          if (assetEntries.length > 0) {
            const covDir = join(repoRoot, ".coverage", "e2e-v8");
            await mkdir(covDir, { recursive: true });
            const outFile = join(
              covDir,
              `v8-${testInfo.workerIndex}-${Date.now()}-${Math.random().toString(36).slice(2, 8)}.json`,
            );
            await writeFile(outFile, JSON.stringify(assetEntries));
          }
        } catch {
          // Page may already be closed or non-browser unit test skipped navigation
        }
      }
    }
  },

  // 1. Spawn an isolated compiled pg-one binary with a clean SQLite data directory per test
  appURL: async ({}, use) => {
    const binPath = process.env.PGONE_E2E_BINARY;
    if (!binPath) {
      throw new Error("PGONE_E2E_BINARY not set; ensure global-setup.ts ran.");
    }

    const port = await getFreePort();
    const addr = `127.0.0.1:${port}`;
    const baseURL = `http://${addr}`;
    const dataDir = await mkdtemp(join(tmpdir(), "pgone-e2e-data-"));

    const proc = spawn(binPath, [], {
      cwd: repoRoot,
      env: {
        ...process.env,
        PGONE_ADDR: addr,
        PGONE_DATA_DIR: dataDir,
        PGONE_PUBLIC_ORIGIN: baseURL,
      },
      stdio: ["ignore", "pipe", "pipe"],
    });

    await waitForHealthz(baseURL);

    try {
      await use(baseURL);
    } finally {
      await terminateProcess(proc);
      await rm(dataDir, { recursive: true, force: true });
    }
  },

  // 2. Fast API-bootstrapped admin session + registered live PostgreSQL server (skips repetitive UI setup forms)
  workspace: async ({ page, appURL }, use) => {
    const ws = await apiBootstrapAdminAndServer(page.request, appURL);
    await use(ws);
  },

  authedPage: async ({ page, appURL, workspace }, use) => {
    await page.goto(`${appURL}/servers/${workspace.serverId}`);
    await use(page);
  },

  // 3. Managed `pg-one agent` subprocess + simulated PGDATA / pgBackRest harness with automatic cleanup
  spawnAgent: async ({ appURL }, use) => {
    const activeHarnesses: Array<{ proc: ChildProcess; dir: string }> = [];

    const launch = async ({
      token,
      systemIdentifier,
      allowRestoreDrills = false,
      fakePgTools = false,
      env: extraEnv,
    }: SpawnAgentOptions): Promise<AgentHarness> => {
      const binPath = process.env.PGONE_E2E_BINARY!;
      const rootDir = await mkdtemp(join(tmpdir(), "pgone-e2e-agent-"));
      const pgDataDir = join(rootDir, "pgdata");
      const diskRepoDir = join(rootDir, "repo1");
      const workDir = join(rootDir, "agent-work");
      const stateDir = join(rootDir, "fake-state");

      await mkdir(join(pgDataDir, "global"), { recursive: true });
      await mkdir(diskRepoDir, { recursive: true });
      await mkdir(stateDir, { recursive: true });

      const ctrlBuf = Buffer.alloc(64);
      ctrlBuf.writeBigUInt64LE(BigInt(systemIdentifier), 0);
      await writeFile(join(pgDataDir, "global", "pg_control"), ctrlBuf);

      const fakePgBackRest = join(stateDir, "fake-pgbackrest");
      await copyFile(fakePgBackRestSrc, fakePgBackRest);
      await chmod(fakePgBackRest, 0o755);

      const agentEnv: NodeJS.ProcessEnv = { ...process.env, ...extraEnv };
      if (fakePgTools) {
        const fakePostgres = join(stateDir, "postgres");
        const fakePsql = join(stateDir, "psql");
        await writeFile(fakePostgres, "#!/bin/sh\ntrap 'exit 0' INT TERM\nwhile true; do sleep 1; done\n");
        await writeFile(fakePsql, "#!/bin/sh\necho t\nexit 0\n");
        await chmod(fakePostgres, 0o755);
        await chmod(fakePsql, 0o755);
        agentEnv.PATH = `${stateDir}:${agentEnv.PATH ?? ""}`;
      }

      const args = [
        "agent",
        `--server-url=${appURL}`,
        `--token=${token}`,
        `--pg-data=${pgDataDir}`,
        `--work-dir=${workDir}`,
        `--pgbackrest-bin=${fakePgBackRest}`,
        "--poll-wait=5",
        "--heartbeat-sec=1",
      ];
      if (allowRestoreDrills) {
        args.push("--allow-restore-drills");
      }

      const proc = spawn(binPath, args, {
        env: agentEnv,
        stdio: ["ignore", "pipe", "pipe"],
      });

      const record = { proc, dir: rootDir };
      activeHarnesses.push(record);

      return {
        diskRepoDir,
        pgDataDir,
        workDir,
        stateDir,
        stop: async () => {
          await terminateProcess(proc, 1500);
        },
      };
    };

    try {
      await use(launch);
    } finally {
      for (const item of activeHarnesses) {
        await terminateProcess(item.proc, 1500);
        await rm(item.dir, { recursive: true, force: true });
      }
    }
  },
});

export { expect };
