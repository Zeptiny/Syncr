// @vitest-environment node
// Architectural invariants for web/src (ARCHITECTURE.md section 7):
// layer DAG, zero feature cycles, zero runtime module cycles, thin routes,
// virtual:syncr-docs/* isolation, and capability-driven backend checks.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { ESLint } from "eslint";
import ts from "typescript";
import { describe, expect, it } from "vitest";

const srcRoot = fileURLToPath(new URL("../src", import.meta.url));

type Layer = "gen" | "lib" | "hooks" | "components/ui" | "components/app" | "features" | "routes";

const LAYER_RANK: Record<Layer, number> = {
  gen: 0,
  lib: 1,
  hooks: 2,
  "components/ui": 3,
  "components/app": 4,
  features: 5,
  routes: 6,
};

function layerOf(rel: string): Layer | "mock" | "test" | "root" {
  if (rel.startsWith("gen/")) return "gen";
  if (rel.startsWith("lib/")) return "lib";
  if (rel.startsWith("hooks/")) return "hooks";
  if (rel.startsWith("components/ui/")) return "components/ui";
  if (rel.startsWith("components/app/")) return "components/app";
  if (rel.startsWith("features/")) return "features";
  if (rel.startsWith("routes/")) return "routes";
  if (rel.startsWith("mock/")) return "mock";
  if (rel.startsWith("test/")) return "test";
  return "root";
}

function walkProdFiles(dir: string): string[] {
  const out: string[] = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...walkProdFiles(full));
      continue;
    }
    if (
      !/\.(ts|tsx)$/.test(entry.name) ||
      /\.test\.(ts|tsx)$/.test(entry.name) ||
      entry.name.endsWith(".d.ts")
    ) {
      continue;
    }
    const rel = path.relative(srcRoot, full).split(path.sep).join("/");
    if (rel.startsWith("test/") || rel.startsWith("mock/")) continue;
    out.push(full);
  }
  return out.sort();
}

interface ParsedEdge {
  specifier: string;
  target: string | undefined;
  typeOnly: boolean;
}

function resolveModule(fromFile: string, specifier: string): string | undefined {
  let base: string;
  if (specifier.startsWith("@/")) {
    base = path.join(srcRoot, specifier.slice(2));
  } else if (specifier.startsWith(".")) {
    base = path.resolve(path.dirname(fromFile), specifier);
  } else {
    return undefined;
  }
  for (const candidate of [
    base,
    `${base}.ts`,
    `${base}.tsx`,
    path.join(base, "index.ts"),
    path.join(base, "index.tsx"),
  ]) {
    if (fs.existsSync(candidate) && fs.statSync(candidate).isFile()) {
      return path.relative(srcRoot, candidate).split(path.sep).join("/");
    }
  }
  return path.relative(srcRoot, base).split(path.sep).join("/");
}

function parseSource(file: string): ts.SourceFile {
  const text = fs.readFileSync(file, "utf8");
  return ts.createSourceFile(
    file,
    text,
    ts.ScriptTarget.Latest,
    true,
    file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
  );
}

function collectEdges(file: string, sf: ts.SourceFile): ParsedEdge[] {
  const edges: ParsedEdge[] = [];
  const visit = (node: ts.Node) => {
    if (ts.isImportDeclaration(node) && ts.isStringLiteral(node.moduleSpecifier)) {
      const spec = node.moduleSpecifier.text;
      const clause = node.importClause;
      let typeOnly = false;
      if (clause) {
        if (clause.isTypeOnly) {
          typeOnly = true;
        } else if (
          !clause.name &&
          clause.namedBindings &&
          ts.isNamedImports(clause.namedBindings) &&
          clause.namedBindings.elements.length > 0 &&
          clause.namedBindings.elements.every((el) => el.isTypeOnly)
        ) {
          typeOnly = true;
        }
      }
      edges.push({ specifier: spec, target: resolveModule(file, spec), typeOnly });
    } else if (
      ts.isExportDeclaration(node) &&
      node.moduleSpecifier &&
      ts.isStringLiteral(node.moduleSpecifier)
    ) {
      const spec = node.moduleSpecifier.text;
      let typeOnly = node.isTypeOnly;
      if (
        !typeOnly &&
        node.exportClause &&
        ts.isNamedExports(node.exportClause) &&
        node.exportClause.elements.length > 0 &&
        node.exportClause.elements.every((el) => el.isTypeOnly)
      ) {
        typeOnly = true;
      }
      edges.push({ specifier: spec, target: resolveModule(file, spec), typeOnly });
    } else if (
      ts.isCallExpression(node) &&
      node.expression.kind === ts.SyntaxKind.ImportKeyword &&
      node.arguments.length === 1 &&
      ts.isStringLiteral(node.arguments[0])
    ) {
      const spec = node.arguments[0].text;
      edges.push({ specifier: spec, target: resolveModule(file, spec), typeOnly: false });
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  return edges;
}

function findCycles(adj: Map<string, Set<string>>): string[] {
  const WHITE = 0;
  const GRAY = 1;
  const BLACK = 2;
  const color = new Map<string, number>();
  const stack: string[] = [];
  const cycles: string[] = [];

  const dfs = (u: string) => {
    color.set(u, GRAY);
    stack.push(u);
    for (const v of adj.get(u) ?? []) {
      const c = color.get(v) ?? WHITE;
      if (c === GRAY) {
        const idx = stack.indexOf(v);
        cycles.push([...stack.slice(idx), v].join(" -> "));
      } else if (c === WHITE) {
        dfs(v);
      }
    }
    stack.pop();
    color.set(u, BLACK);
  };

  for (const node of [...adj.keys()].sort()) {
    if ((color.get(node) ?? WHITE) === WHITE) dfs(node);
  }
  return cycles;
}

const prodFiles = walkProdFiles(srcRoot);
const parsed = prodFiles.map((file) => {
  const sf = parseSource(file);
  return {
    file,
    rel: path.relative(srcRoot, file).split(path.sep).join("/"),
    sf,
    edges: collectEdges(file, sf),
  };
});

describe("web UI architecture invariants", () => {
  it("enforces downward-only layer imports and mock isolation", () => {
    const violations: string[] = [];
    for (const { rel, edges } of parsed) {
      const fromLayer = layerOf(rel);
      for (const e of edges) {
        if (!e.target) continue;
        const toLayer = layerOf(e.target);
        if (toLayer === "mock" && rel !== "main.tsx") {
          violations.push(`${rel} -> ${e.target} (mock import outside main.tsx)`);
        }
        if (
          fromLayer in LAYER_RANK &&
          toLayer in LAYER_RANK &&
          LAYER_RANK[fromLayer as Layer] < LAYER_RANK[toLayer as Layer]
        ) {
          violations.push(`${rel} (${fromLayer}) -> ${e.target} (${toLayer})`);
        }
      }
    }
    expect(violations).toEqual([]);
  });

  it("keeps feature-to-feature imports strictly acyclic", () => {
    const featureAdj = new Map<string, Set<string>>();
    for (const { rel, edges } of parsed) {
      if (!rel.startsWith("features/")) continue;
      const fromFeat = rel.split("/")[1];
      for (const e of edges) {
        if (!e.target?.startsWith("features/")) continue;
        const toFeat = e.target.split("/")[1];
        if (fromFeat === toFeat) continue;
        if (!featureAdj.has(fromFeat)) featureAdj.set(fromFeat, new Set());
        featureAdj.get(fromFeat)!.add(toFeat);
      }
    }
    expect(findCycles(featureAdj)).toEqual([]);
  });

  it("has zero runtime module cycles across production files", () => {
    const fileAdj = new Map<string, Set<string>>();
    for (const { rel, edges } of parsed) {
      if (!fileAdj.has(rel)) fileAdj.set(rel, new Set());
      for (const e of edges) {
        if (e.typeOnly || !e.target) continue;
        fileAdj.get(rel)!.add(e.target);
      }
    }
    expect(findCycles(fileAdj)).toEqual([]);
  });

  it("isolates virtual:syncr-docs/* imports to features/docs/{manifest,load}.ts", () => {
    const allowed = new Set(["features/docs/manifest.ts", "features/docs/load.ts"]);
    const violations: string[] = [];
    for (const { rel, edges } of parsed) {
      for (const e of edges) {
        if (e.specifier.startsWith("virtual:syncr-docs/") && !allowed.has(rel)) {
          violations.push(`${rel} -> ${e.specifier}`);
        }
      }
    }
    expect(violations).toEqual([]);
  });

  it("keeps route files thin (no direct useQuery/useMutation hooks)", () => {
    const violations: string[] = [];
    const forbidden = new Set(["useQuery", "useMutation", "useInfiniteQuery"]);
    for (const { rel, sf } of parsed) {
      if (!rel.startsWith("routes/")) continue;
      const visit = (node: ts.Node) => {
        if (
          ts.isCallExpression(node) &&
          ts.isIdentifier(node.expression) &&
          forbidden.has(node.expression.text)
        ) {
          violations.push(`${rel}: calls ${node.expression.text}()`);
        }
        ts.forEachChild(node, visit);
      };
      visit(sf);
    }
    expect(violations).toEqual([]);
  });

  it("drives backend UI via capabilities instead of hardcoded backendType checks", () => {
    // SFTP SSH host-key handshake is protocol-specific; documented in ARCHITECTURE.md.
    const allowlist = new Set(["features/remotes/host-keys.tsx"]);
    const violations: string[] = [];
    for (const { rel, sf } of parsed) {
      if (allowlist.has(rel)) continue;
      const visit = (node: ts.Node) => {
        if (
          ts.isBinaryExpression(node) &&
          (node.operatorToken.kind === ts.SyntaxKind.EqualsEqualsEqualsToken ||
            node.operatorToken.kind === ts.SyntaxKind.ExclamationEqualsEqualsToken ||
            node.operatorToken.kind === ts.SyntaxKind.EqualsEqualsToken ||
            node.operatorToken.kind === ts.SyntaxKind.ExclamationEqualsToken)
        ) {
          const left = node.left;
          const right = node.right;
          const isBackendTypeProp = (n: ts.Expression) =>
            ts.isPropertyAccessExpression(n) && n.name.text === "backendType";
          if (
            (isBackendTypeProp(left) && ts.isStringLiteral(right) && right.text !== "") ||
            (isBackendTypeProp(right) && ts.isStringLiteral(left) && left.text !== "")
          ) {
            violations.push(`${rel}: ${node.getText(sf)}`);
          }
        }
        ts.forEachChild(node, visit);
      };
      visit(sf);
    }
    expect(violations).toEqual([]);
  });

  // ESLint keeps only the last matching block's options for a rule, so a
  // later block can silently drop a layer's ban: check what each file gets.
  it("resolves every import restriction of a layer in ESLint", async () => {
    const eslint = new ESLint({ cwd: fileURLToPath(new URL("..", import.meta.url)) });
    const restricted = async (file: string) => {
      const config = (await eslint.calculateConfigForFile(file)) as {
        rules?: Record<string, unknown[]>;
      };
      const options = (config.rules?.["no-restricted-imports"]?.[1] ?? {}) as {
        patterns?: { group: string[] }[];
        paths?: { name: string }[];
      };
      return {
        groups: (options.patterns ?? []).flatMap((p) => p.group),
        paths: (options.paths ?? []).map((p) => p.name),
      };
    };
    const docs = "virtual:syncr-docs/*";
    const cases: [file: string, banned: string[], allowed: string[]][] = [
      ["src/main.tsx", [docs], []],
      ["src/lib/x.ts", ["@/hooks/*", "@/features/*", docs], []],
      ["src/hooks/x.ts", ["@/components/*", "@/features/*", docs], []],
      ["src/components/ui/x.tsx", ["@/components/app/*", "@/features/*", docs], []],
      ["src/components/app/x.tsx", ["@/features/*", "@/routes/*", docs], []],
      ["src/features/jobs/x.tsx", ["@/routes/*", "@/mock/*", docs], []],
      ["src/features/docs/manifest.ts", ["@/routes/*", "@/mock/*"], [docs]],
      ["src/features/docs/load.ts", ["@/routes/*", "@/mock/*"], [docs]],
      ["src/routes/x.tsx", [docs], []],
    ];
    for (const [file, banned, allowed] of cases) {
      const { groups } = await restricted(file);
      for (const g of banned) expect(groups, `${file} bans ${g}`).toContain(g);
      for (const g of allowed) expect(groups, `${file} allows ${g}`).not.toContain(g);
    }
    expect((await restricted("src/routes/x.tsx")).paths).toContain("@connectrpc/connect-query");
  });
});
