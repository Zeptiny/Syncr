// Path arithmetic of the path browser. Three kinds of places are browsed:
// a worker's folders (native paths; "" lists the allowed folders), a remote
// (paths relative to its root, "" being the root) and a snapshot tree
// (absolute, forward slashes, "/" being the root).

/** PathKind says how a browsed path is written. */
export type PathKind = "worker" | "remote" | "snapshot";

/** Crumb is one step of a path, with the path that opens it. */
export interface Crumb {
  label: string;
  path: string;
}

/**
 * exactPath is a typed, picked or stored path as it is sent: byte for
 * byte, because a folder may be named "photos " on Linux and on most
 * remotes, and trimming it names another folder. Only spaces count as
 * nothing typed.
 */
export function exactPath(p: string): string {
  return p.trim() === "" ? "" : p;
}

/** exactPaths is a list of paths as they are sent (exactPath), without empty and repeated ones. */
export function exactPaths(paths: readonly string[]): string[] {
  return [...new Set(paths.map(exactPath).filter(Boolean))];
}

/** edgeSpaces says where a path has a space that is easy to miss: at its start, its end or both. */
export function edgeSpaces(p: string): "start" | "end" | "both" | undefined {
  if (exactPath(p) === "") return undefined;
  const start = /^\s/.test(p);
  const end = /\s$/.test(p);
  if (start && end) return "both";
  return start ? "start" : end ? "end" : undefined;
}

/** isWindowsPath reports whether a worker's path starts with a drive (C:\) or a network share (\\nas\media). */
export function isWindowsPath(p: string): boolean {
  return /^[A-Za-z]:(?=[\\/]|$)/.test(p) || p.startsWith("\\\\");
}

/**
 * splitWindows splits a Windows path into what cannot be split further, a
 * drive (C:\) or a network share (\\nas\media: no folder is above it), and
 * the names below it. Either slash separates names.
 */
function splitWindows(p: string): { root: string; names: string[] } {
  const names = p.split(/[\\/]+/).filter(Boolean);
  if (p.startsWith("\\\\")) return { root: `\\\\${names.splice(0, 2).join("\\")}`, names };
  return { root: `${names.shift() ?? ""}\\`, names };
}

function joinWindows(path: string, name: string): string {
  return /[\\/]$/.test(path) ? path + name : `${path}\\${name}`;
}

/** rootPath is the top of a kind of place. */
export function rootPath(kind: PathKind): string {
  return kind === "snapshot" ? "/" : "";
}

/**
 * normalizePath writes a path in the form listings use: no trailing
 * slashes, and backslashes only in a Windows path. Spaces stay: they are
 * part of a name (see exactPath).
 */
export function normalizePath(path: string, kind: PathKind): string {
  const p = exactPath(path);
  if (kind === "remote") return p.replace(/^\/+|\/+$/g, "");
  if (kind === "snapshot") return "/" + p.split("/").filter(Boolean).join("/");
  if (isWindowsPath(p)) {
    const { root, names } = splitWindows(p);
    return names.reduce(joinWindows, root);
  }
  return p.startsWith("/") ? p.replace(/\/+$/, "") || "/" : p.replace(/\/+$/, "");
}

/**
 * samePath reports whether two paths of a kind of place are written alike:
 * trailing slashes don't count, nor do case and the kind of slash in a
 * Windows path.
 */
export function samePath(a: string, b: string, kind: PathKind): boolean {
  const form = (p: string) => {
    const n = normalizePath(p, kind);
    return kind === "worker" && isWindowsPath(n) ? n.toLowerCase() : n;
  };
  return form(a) === form(b);
}

/** joinPath appends a name to a browsed path. */
export function joinPath(path: string, name: string, kind: PathKind): string {
  if (kind === "remote") return path ? `${path}/${name}` : name;
  if (kind === "worker" && isWindowsPath(path)) return joinWindows(path, name);
  return path.endsWith("/") ? path + name : `${path}/${name}`;
}

/**
 * pathCrumbs splits a path into steps, the root not included. The first
 * step of a Windows path is its drive or its whole network share.
 */
export function pathCrumbs(path: string, kind: PathKind): Crumb[] {
  const crumbs: Crumb[] = [];
  if (kind === "worker" && isWindowsPath(path)) {
    const { root, names } = splitWindows(path);
    crumbs.push({ label: root.replace(/^([A-Za-z]:)\\$/, "$1"), path: root });
    for (const name of names)
      crumbs.push({ label: name, path: joinWindows(crumbs[crumbs.length - 1].path, name) });
    return crumbs;
  }
  const parts = path.split("/").filter(Boolean);
  let at = kind === "remote" ? "" : "/";
  for (const part of parts) {
    at = joinPath(at, part, kind);
    crumbs.push({ label: part, path: at });
  }
  return crumbs;
}

/**
 * parentPath is the folder above path, or the root when there is none. For
 * a worker, roots are its allowed folders: the step above one of them is
 * the list of allowed folders ("").
 */
export function parentPath(path: string, kind: PathKind, roots: string[] = []): string {
  const root = rootPath(kind);
  if (path === root) return root;
  if (kind === "worker") {
    const same = (a: string, b: string) => samePath(a, b, kind);
    if (roots.some((r) => same(r, path))) return root;
  }
  const crumbs = pathCrumbs(path, kind);
  if (crumbs.length >= 2) return crumbs[crumbs.length - 2].path;
  if (kind === "worker" && crumbs.length === 1 && !isWindowsPath(path) && path !== "/") return "/";
  return root;
}
