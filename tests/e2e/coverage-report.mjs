import { readdirSync, readFileSync, writeFileSync, existsSync } from "node:fs";
import { dirname, join, normalize, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(here, "../..");
const v8Dir = join(repoRoot, ".coverage", "e2e-v8");
const assetsDir = join(repoRoot, "web", "dist", "assets");
const webSrcDir = join(repoRoot, "web", "src");
const summaryOutPath = join(repoRoot, ".coverage", "e2e-frontend-coverage.json");

const BASE64_CHARS = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
const BASE64_MAP = new Int8Array(128).fill(-1);
for (let i = 0; i < BASE64_CHARS.length; i++) {
  BASE64_MAP[BASE64_CHARS.charCodeAt(i)] = i;
}

function decodeVLQ(str, idx) {
  let result = 0;
  let shift = 0;
  let continuation = true;
  while (continuation && idx < str.length) {
    const digit = BASE64_MAP[str.charCodeAt(idx++)];
    if (digit < 0) break;
    continuation = (digit & 32) !== 0;
    result += (digit & 31) << shift;
    shift += 5;
  }
  const neg = (result & 1) === 1;
  const val = result >> 1;
  return [neg ? -val : val, idx];
}

function computeLineStarts(text) {
  const starts = [0];
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) === 10) {
      starts.push(i + 1);
    }
  }
  return starts;
}

function normalizeSourcePath(mapDir, rawSource) {
  if (!rawSource || rawSource.startsWith("\0") || rawSource.includes("node_modules")) {
    return null;
  }
  const cleaned = rawSource.replace(/^file:\/\//, "");
  const abs = resolve(mapDir, cleaned);
  const rel = relative(webSrcDir, abs);
  if (rel.startsWith("..") || rel.includes("node_modules")) {
    return null;
  }
  return normalize(rel).replaceAll("\\", "/");
}

function mergeFunctionRanges(coveredBytes, functions) {
  const len = coveredBytes.length;
  // Flatten all ranges in this single V8 script capture and apply outer-to-inner
  // so inner uncalled functions/blocks (count === 0) accurately override their enclosing range.
  const allRanges = [];
  for (const fn of functions) {
    if (!fn.ranges || fn.ranges.length === 0) continue;
    for (const r of fn.ranges) {
      const start = Math.max(0, Math.min(len, r.startOffset));
      const end = Math.max(start, Math.min(len, r.endOffset));
      if (end > start) {
        allRanges.push({ start, end, count: r.count });
      }
    }
  }
  allRanges.sort((a, b) => a.start - b.start || b.end - a.end);

  const runBytes = new Uint8Array(len);
  for (const r of allRanges) {
    runBytes.fill(r.count > 0 ? 1 : 0, r.start, r.end);
  }
  for (let i = 0; i < len; i++) {
    if (runBytes[i] === 1) {
      coveredBytes[i] = 1;
    }
  }
}

if (!existsSync(v8Dir)) {
  console.error(`No V8 coverage directory found at ${v8Dir}. Run with PGONE_E2E_COVERAGE=1.`);
  process.exit(1);
}

const rawFiles = readdirSync(v8Dir).filter((f) => f.endsWith(".json"));
if (rawFiles.length === 0) {
  console.error(`No V8 coverage JSON files found in ${v8Dir}.`);
  process.exit(1);
}

// Group captured V8 entries by built asset filename
const entriesByAsset = new Map();
for (const file of rawFiles) {
  const entries = JSON.parse(readFileSync(join(v8Dir, file), "utf8"));
  for (const entry of entries) {
    const assetName = entry.url.split("/assets/")[1]?.split("?")[0];
    if (!assetName) continue;
    let list = entriesByAsset.get(assetName);
    if (!list) {
      list = [];
      entriesByAsset.set(assetName, list);
    }
    list.push(entry.functions);
  }
}

// Map every built JS asset (even ones never loaded by any test!) via its sourcemap to web/src files
const allBuiltAssets = existsSync(assetsDir)
  ? readdirSync(assetsDir).filter((f) => f.endsWith(".js"))
  : [];

// file -> Map<originalLine, boolean covered>
const fileLineCoverage = new Map();

for (const assetName of allBuiltAssets) {
  const jsPath = join(assetsDir, assetName);
  const mapPath = `${jsPath}.map`;
  if (!existsSync(mapPath)) continue;

  const code = readFileSync(jsPath, "utf8");
  const coveredBytes = new Uint8Array(code.length);
  const capturedRuns = entriesByAsset.get(assetName) ?? [];
  for (const functions of capturedRuns) {
    mergeFunctionRanges(coveredBytes, functions);
  }

  const sourceMap = JSON.parse(readFileSync(mapPath, "utf8"));
  const resolvedSources = (sourceMap.sources ?? []).map((src) => normalizeSourcePath(assetsDir, src));
  const lineStarts = computeLineStarts(code);
  const mappings = sourceMap.mappings ?? "";

  let genLine = 0;
  let genCol = 0;
  let srcIdx = 0;
  let origLine = 0;
  let origCol = 0;
  let idx = 0;

  while (idx < mappings.length) {
    const ch = mappings.charCodeAt(idx);
    if (ch === 59) {
      // ';' next generated line
      genLine++;
      genCol = 0;
      idx++;
      continue;
    }
    if (ch === 44) {
      // ',' next segment
      idx++;
      continue;
    }

    let delta;
    [delta, idx] = decodeVLQ(mappings, idx);
    genCol += delta;

    if (idx < mappings.length && mappings.charCodeAt(idx) !== 44 && mappings.charCodeAt(idx) !== 59) {
      [delta, idx] = decodeVLQ(mappings, idx);
      srcIdx += delta;
      [delta, idx] = decodeVLQ(mappings, idx);
      origLine += delta;
      [delta, idx] = decodeVLQ(mappings, idx);
      origCol += delta;
      if (idx < mappings.length && mappings.charCodeAt(idx) !== 44 && mappings.charCodeAt(idx) !== 59) {
        [, idx] = decodeVLQ(mappings, idx); // optional name index
      }

      const relFile = resolvedSources[srcIdx];
      if (!relFile) continue;

      const genOffset = (lineStarts[genLine] ?? code.length) + genCol;
      const isCovered = genOffset < coveredBytes.length && coveredBytes[genOffset] === 1;

      let lineMap = fileLineCoverage.get(relFile);
      if (!lineMap) {
        lineMap = new Map();
        fileLineCoverage.set(relFile, lineMap);
      }
      if (isCovered || !lineMap.has(origLine)) {
        lineMap.set(origLine, isCovered || Boolean(lineMap.get(origLine)));
      }
    }
  }
}

const files = [...fileLineCoverage.entries()]
  .filter(([rel]) => !rel.endsWith(".json"))
  .map(([file, lineMap]) => {
    let covered = 0;
    for (const hit of lineMap.values()) {
      if (hit) covered++;
    }
    const total = lineMap.size;
    return {
      file,
      covered,
      total,
      pct: total === 0 ? 100 : (covered / total) * 100,
    };
  })
  .sort((a, b) => a.file.localeCompare(b.file));

let totalCovered = 0;
let totalLines = 0;
const byModule = new Map();

for (const item of files) {
  totalCovered += item.covered;
  totalLines += item.total;
  const parts = item.file.split("/");
  const mod = parts[0] === "features" && parts[1] ? `features/${parts[1]}` : parts[0];
  const cur = byModule.get(mod) ?? { covered: 0, total: 0 };
  cur.covered += item.covered;
  cur.total += item.total;
  byModule.set(mod, cur);
}

const totalPct = totalLines === 0 ? 0 : (totalCovered / totalLines) * 100;

writeFileSync(
  summaryOutPath,
  JSON.stringify(
    {
      generatedAt: new Date().toISOString(),
      capturedFiles: rawFiles.length,
      total: { covered: totalCovered, total: totalLines, pct: Number(totalPct.toFixed(1)) },
      modules: Object.fromEntries(
        [...byModule.entries()]
          .sort(([a], [b]) => a.localeCompare(b))
          .map(([k, v]) => [k, { ...v, pct: Number(((v.covered / Math.max(1, v.total)) * 100).toFixed(1)) }]),
      ),
      files: files.map((f) => ({ ...f, pct: Number(f.pct.toFixed(1)) })),
    },
    null,
    2,
  ),
);

console.log("\n=== Frontend E2E V8 Source Coverage (web/src) ===");
for (const [mod, stats] of [...byModule.entries()].sort(([a], [b]) => a.localeCompare(b))) {
  const pct = ((stats.covered / Math.max(1, stats.total)) * 100).toFixed(1).padStart(5);
  console.log(`  ${mod.padEnd(24)} ${pct}%  (${stats.covered}/${stats.total} mapped lines)`);
}
console.log("-------------------------------------------------");
console.log(`  ${"TOTAL".padEnd(24)} ${totalPct.toFixed(1).padStart(5)}%  (${totalCovered}/${totalLines} mapped lines)`);
console.log(`JSON report: ${relative(repoRoot, summaryOutPath)}`);
