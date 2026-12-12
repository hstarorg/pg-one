import { spawn, type ChildProcess } from "node:child_process";
import { chmod, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test as base, expect, type APIRequestContext, type Page } from "@playwright/test";

const here = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(here, "../..");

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
  stop: () => Promise<void>;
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
  spawnAgent: (opts: { token: string; systemIdentifier: string }) => Promise<AgentHarness>;
}>({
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

    const launch = async ({ token, systemIdentifier }: { token: string; systemIdentifier: string }): Promise<AgentHarness> => {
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

      const fakePgBackRest = join(rootDir, "fake-pgbackrest");
      await writeFile(
        fakePgBackRest,
        `#!/usr/bin/env python3
import json, os, sys, time
state_file = ${JSON.stringify(join(stateDir, "stanza.json"))}
args = sys.argv[1:]
if "version" in args:
    print("pgBackRest 2.53.1")
    sys.exit(0)
stanza = "e2e-primary-pg"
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
    print(json.dumps([{"name": stanza, "status": {"code": 0 if st["created"] else 1, "message": "ok"}, "db": [{"id": 1, "system-id": int(${JSON.stringify(systemIdentifier)}), "version": 180000}], "backup": st["backups"]}]))
    sys.exit(0)
sys.exit(2)
`,
      );
      await chmod(fakePgBackRest, 0o755);

      const proc = spawn(
        binPath,
        [
          "agent",
          `--server-url=${appURL}`,
          `--token=${token}`,
          `--pg-data=${pgDataDir}`,
          `--work-dir=${workDir}`,
          `--pgbackrest-bin=${fakePgBackRest}`,
          "--poll-wait=5",
        ],
        { stdio: ["ignore", "pipe", "pipe"] },
      );

      const record = { proc, dir: rootDir };
      activeHarnesses.push(record);

      return {
        diskRepoDir,
        pgDataDir,
        workDir,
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
