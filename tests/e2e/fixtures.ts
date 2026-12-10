import { spawn, type ChildProcess } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test as base, expect } from "@playwright/test";

const here = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(here, "../..");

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

interface TestInstance {
  baseURL: string;
  dataDir: string;
  proc: ChildProcess;
}

export const test = base.extend<{ appURL: string }>({
  // Spawn an isolated pg-one server process with a clean SQLite directory per test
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

    const instance: TestInstance = { baseURL, dataDir, proc };
    await waitForHealthz(baseURL);

    try {
      await use(baseURL);
    } finally {
      instance.proc.kill("SIGTERM");
      await new Promise((resolveExit) => {
        instance.proc.once("exit", resolveExit);
        setTimeout(() => {
          instance.proc.kill("SIGKILL");
          resolveExit(undefined);
        }, 2000);
      });
      await rm(instance.dataDir, { recursive: true, force: true });
    }
  },
});

export { expect };
