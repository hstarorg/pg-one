import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { homedir, tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(here, "../..");

function findDockerBinary(): string | null {
  for (const candidate of ["docker", join(homedir(), ".docker", "bin", "docker"), "/usr/local/bin/docker"]) {
    try {
      if (candidate.includes("/") && !existsSync(candidate)) continue;
      execFileSync(candidate, ["version"], { stdio: "ignore" });
      return candidate;
    } catch {
      // try next
    }
  }
  return null;
}

function resolvePostgresImage(dockerBin: string): string {
  if (process.env.PGONE_TEST_PG_IMAGE) return process.env.PGONE_TEST_PG_IMAGE;
  try {
    const out = execFileSync(dockerBin, ["images", "postgres", "--format", "{{.Repository}}:{{.Tag}}"], {
      encoding: "utf8",
    });
    const first = out
      .split("\n")
      .map((s) => s.trim())
      .find((s) => s && !s.includes("<none>"));
    if (first) return first;
  } catch {
    // ignore
  }
  return "postgres:17-alpine";
}

function waitForContainerPostgres(
  dockerBin: string,
  containerId: string,
  adminUser: string,
  dbName: string,
  queryUser: string,
  queryPass: string,
) {
  const deadline = Date.now() + 25_000;
  while (Date.now() < deadline) {
    try {
      execFileSync(dockerBin, ["exec", containerId, "pg_isready", "-U", adminUser, "-d", dbName], {
        stdio: "ignore",
      });
      execFileSync(
        dockerBin,
        [
          "exec",
          containerId,
          "psql",
          "-U",
          adminUser,
          "-d",
          dbName,
          "-v",
          "ON_ERROR_STOP=1",
          "-c",
          `DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = '${queryUser}') THEN CREATE ROLE ${queryUser} LOGIN PASSWORD '${queryPass}'; ELSE ALTER ROLE ${queryUser} WITH LOGIN PASSWORD '${queryPass}'; END IF; END $$;
           GRANT pg_read_all_data TO ${queryUser};
           CREATE TABLE IF NOT EXISTS public.customers (
             id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
             email text NOT NULL UNIQUE,
             full_name text NOT NULL,
             plan text NOT NULL DEFAULT 'enterprise',
             created_at timestamptz NOT NULL DEFAULT now()
           );
           INSERT INTO public.customers (email, full_name, plan)
           VALUES ('lin.mei@acme.io', 'Lin Mei', 'enterprise')
           ON CONFLICT (email) DO NOTHING;`,
        ],
        { stdio: "ignore" },
      );
      return;
    } catch {
      Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 200);
    }
  }
  throw new Error(`Timed out waiting for E2E PostgreSQL container ${containerId}`);
}

export default async function globalSetup() {
  const collectCoverage = process.env.PGONE_E2E_COVERAGE === "1";
  if (collectCoverage) {
    const covDir = join(repoRoot, ".coverage", "e2e-v8");
    await rm(covDir, { recursive: true, force: true });
    await mkdir(covDir, { recursive: true });
  }

  if (!process.env.PGONE_SKIP_WEB_BUILD) {
    if (collectCoverage) {
      execFileSync("pnpm", ["--dir", "web", "run", "typecheck"], {
        cwd: repoRoot,
        stdio: "inherit",
      });
      execFileSync("pnpm", ["--dir", "web", "exec", "vite", "build", "--sourcemap"], {
        cwd: repoRoot,
        stdio: "inherit",
      });
    } else {
      execFileSync("pnpm", ["--dir", "web", "build"], {
        cwd: repoRoot,
        stdio: "inherit",
      });
    }
  }

  const binDir = await mkdtemp(join(tmpdir(), "pgone-e2e-bin-"));
  const binPath = join(binDir, "pg-one");
  execFileSync("go", ["build", "-tags", "embedweb", "-o", binPath, "./cmd/pg-one"], {
    cwd: repoRoot,
    stdio: "inherit",
  });
  process.env.PGONE_E2E_BINARY = binPath;

  let spawnedContainerId: string | null = null;
  let dockerBin: string | null = null;

  if (!process.env.PGONE_TEST_PG_HOST) {
    dockerBin = findDockerBinary();
    if (!dockerBin) {
      throw new Error("E2E tests require either PGONE_TEST_PG_HOST or Docker to launch an ephemeral PostgreSQL instance.");
    }
    const image = resolvePostgresImage(dockerBin);
    const adminUser = "pgone_admin";
    const adminPass = "admin-secret-123";
    const queryUser = "pgone_reader";
    const queryPass = "reader-secret-123";
    const dbName = "postgres";

    spawnedContainerId = execFileSync(
      dockerBin,
      [
        "run",
        "-d",
        "--rm",
        "-e",
        `POSTGRES_USER=${adminUser}`,
        "-e",
        `POSTGRES_PASSWORD=${adminPass}`,
        "-e",
        `POSTGRES_DB=${dbName}`,
        "-p",
        "127.0.0.1::5432",
        image,
        "-c",
        "fsync=off",
        "-c",
        "full_page_writes=off",
      ],
      { encoding: "utf8" },
    ).trim();

    const mapped = execFileSync(dockerBin, ["port", spawnedContainerId, "5432/tcp"], { encoding: "utf8" })
      .trim()
      .split("\n")[0]!;
    const port = mapped.slice(mapped.lastIndexOf(":") + 1);

    waitForContainerPostgres(dockerBin, spawnedContainerId, adminUser, dbName, queryUser, queryPass);

    process.env.PGONE_TEST_PG_HOST = "127.0.0.1";
    process.env.PGONE_TEST_PG_PORT = port;
    process.env.PGONE_TEST_PG_DATABASE = dbName;
    process.env.PGONE_TEST_PG_ADMIN_USER = adminUser;
    process.env.PGONE_TEST_PG_ADMIN_PASSWORD = adminPass;
    process.env.PGONE_TEST_PG_QUERY_USER = queryUser;
    process.env.PGONE_TEST_PG_QUERY_PASSWORD = queryPass;
  }

  return async () => {
    if (spawnedContainerId && dockerBin) {
      try {
        execFileSync(dockerBin, ["rm", "-f", spawnedContainerId], { stdio: "ignore" });
      } catch {
        // ignore cleanup error
      }
    }
    await rm(binDir, { recursive: true, force: true });
  };
}
