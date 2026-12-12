import js from "@eslint/js";
import reactHooks from "eslint-plugin-react-hooks";
import reactRefresh from "eslint-plugin-react-refresh";
import { defineConfig, globalIgnores } from "eslint/config";
import globals from "globals";
import tseslint from "typescript-eslint";

// docsModules may import virtual:syncr-docs/*: the docs manifest and loader,
// and the declarations of those modules.
const docsModules = [
  "src/features/docs/manifest.ts",
  "src/features/docs/load.ts",
  "src/features/docs/virtual-modules.d.ts",
];

const docsOnly = {
  group: ["virtual:syncr-docs/*"],
  message: "Import docs manifest/search helpers from features/docs/{manifest,load}.ts only.",
};

/**
 * importRules is one block of no-restricted-imports for files (tests
 * excluded): the layer's forbidden group (if any), the docs isolation
 * (unless docs is false) and the forbidden named imports in paths.
 */
function importRules({ files, ignores = [], group, message, docs = true, paths }) {
  const patterns = [];
  if (group) patterns.push({ group, message });
  if (docs) patterns.push(docsOnly);
  return {
    files,
    ignores: ["**/*.test.{ts,tsx}", ...ignores],
    rules: {
      "no-restricted-imports": ["error", { patterns, ...(paths ? { paths } : {}) }],
    },
  };
}

export default defineConfig([
  globalIgnores([
    "dist",
    "node_modules",
    "src/gen",
    "src/routeTree.gen.ts",
    "src/features/docs/docs.gen.ts",
    "placeholder",
  ]),
  {
    files: ["**/*.{ts,tsx}"],
    extends: [
      js.configs.recommended,
      tseslint.configs.recommendedTypeChecked,
      reactHooks.configs.flat.recommended,
      reactRefresh.configs.vite,
    ],
    languageOptions: {
      ecmaVersion: 2023,
      globals: globals.browser,
      parserOptions: {
        projectService: true,
        tsconfigRootDir: import.meta.dirname,
      },
    },
    rules: {
      "@typescript-eslint/no-unused-vars": [
        "error",
        { argsIgnorePattern: "^_", varsIgnorePattern: "^_" },
      ],
      "@typescript-eslint/no-misused-promises": [
        "error",
        { checksVoidReturn: { attributes: false } },
      ],
      // TanStack Table and react-hook-form are known to the compiler rules;
      // the app does not use the React Compiler.
      "react-hooks/incompatible-library": "off",
      // TanStack Router redirects and not-found results are thrown on purpose.
      "@typescript-eslint/only-throw-error": [
        "error",
        {
          allow: [
            {
              from: "package",
              package: "@tanstack/router-core",
              name: ["Redirect", "NotFoundError"],
            },
          ],
        },
      ],
    },
  },
  {
    // shadcn/ui sources export variants next to components; routes export
    // their Route object; test helpers are not components.
    files: [
      "src/components/ui/**",
      "src/routes/**",
      "src/test/**",
      "src/mock/**",
      "src/**/*.test.tsx",
      "src/lib/**",
      "src/hooks/**",
      // Feature modules are page bundles; their helpers sit next to the page.
      "src/features/**",
      "src/router.tsx",
    ],
    rules: { "react-refresh/only-export-components": "off" },
  },
  // Architectural import rules (ARCHITECTURE.md section 7):
  // gen <- lib <- hooks <- components/ui <- components/app <- features <- routes,
  // and only features/docs/{manifest,load}.ts import virtual:syncr-docs/*.
  // ESLint keeps only the last matching block's options for a rule, so each
  // block lists every import restriction of its files (importRules), and
  // docs-plugin/architecture.test.ts checks the resolved rule per layer.
  importRules({ files: ["src/**/*.{ts,tsx}"], ignores: docsModules, docs: true }),
  importRules({
    files: ["src/lib/**/*.{ts,tsx}"],
    group: ["@/hooks/*", "@/components/*", "@/features/*", "@/routes/*", "@/mock/*"],
    message: "src/lib is a pure leaf layer and may only import src/gen and src/lib.",
  }),
  importRules({
    files: ["src/hooks/**/*.{ts,tsx}"],
    group: ["@/components/*", "@/features/*", "@/routes/*", "@/mock/*"],
    message: "src/hooks may only import src/gen, src/lib and src/hooks.",
  }),
  importRules({
    files: ["src/components/ui/**/*.{ts,tsx}"],
    group: ["@/components/app/*", "@/features/*", "@/routes/*", "@/mock/*"],
    message:
      "src/components/ui primitives may not import app components, features, routes or mock.",
  }),
  importRules({
    files: ["src/components/app/**/*.{ts,tsx}"],
    group: ["@/features/*", "@/routes/*", "@/mock/*"],
    message:
      "src/components/app must not import features, routes or mock; pass feature widgets as props/slots.",
  }),
  importRules({
    files: ["src/features/**/*.{ts,tsx}"],
    ignores: docsModules,
    group: ["@/routes/*", "@/mock/*"],
    message: "src/features must not import routes or mock.",
  }),
  importRules({
    // The docs modules that load virtual:syncr-docs/*: features otherwise.
    files: docsModules,
    docs: false,
    group: ["@/routes/*", "@/mock/*"],
    message: "src/features must not import routes or mock.",
  }),
  importRules({
    // Routes stay thin: RPC queries and mutations belong in src/features/*.
    files: ["src/routes/**/*.{ts,tsx}"],
    paths: [
      {
        name: "@connectrpc/connect-query",
        importNames: ["useQuery", "useMutation", "useInfiniteQuery"],
        message: "Keep route files thin: move RPC hooks into src/features/* page components.",
      },
      {
        name: "@tanstack/react-query",
        importNames: ["useQuery", "useMutation", "useInfiniteQuery"],
        message: "Keep route files thin: move query hooks into src/features/* page components.",
      },
    ],
  }),
  {
    // Only src/lib/transport.ts may call global fetch in production code.
    files: ["src/**/*.{ts,tsx}"],
    ignores: ["src/lib/transport.ts", "src/test/**", "src/mock/**", "**/*.test.{ts,tsx}"],
    rules: {
      "no-restricted-globals": [
        "error",
        {
          name: "fetch",
          message:
            "All HTTP/RPC requests must go through Connect transport (src/lib/transport.ts).",
        },
      ],
      "no-restricted-properties": [
        "error",
        {
          object: "globalThis",
          property: "fetch",
          message:
            "All HTTP/RPC requests must go through Connect transport (src/lib/transport.ts).",
        },
        {
          object: "window",
          property: "fetch",
          message:
            "All HTTP/RPC requests must go through Connect transport (src/lib/transport.ts).",
        },
      ],
    },
  },
  {
    files: ["scripts/**/*.mjs", "*.js"],
    extends: [js.configs.recommended],
    languageOptions: { globals: globals.node },
  },
]);
