import { execFileSync } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(here, "../..");

export default async function globalSetup() {
  if (!process.env.PGONE_SKIP_WEB_BUILD) {
    execFileSync("pnpm", ["--dir", "web", "build"], {
      cwd: repoRoot,
      stdio: "inherit",
    });
  }

  const binDir = await mkdtemp(join(tmpdir(), "pgone-e2e-bin-"));
  const binPath = join(binDir, "pg-one");
  execFileSync("go", ["build", "-tags", "embedweb", "-o", binPath, "./cmd/pg-one"], {
    cwd: repoRoot,
    stdio: "inherit",
  });

  process.env.PGONE_E2E_BINARY = binPath;

  return async () => {
    await rm(binDir, { recursive: true, force: true });
  };
}
