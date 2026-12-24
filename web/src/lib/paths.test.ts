import { describe, expect, it } from "vitest";

import { commonParent } from "@/components/app/file-browser/selection";

import {
  edgeSpaces,
  exactPath,
  isWindowsPath,
  joinPath,
  normalizePath,
  parentPath,
  pathCrumbs,
  samePath,
  type PathKind,
} from "./paths";

const steps = (path: string, kind: PathKind) => pathCrumbs(path, kind).map((c) => c.path);
const labels = (path: string, kind: PathKind) => pathCrumbs(path, kind).map((c) => c.label);

describe("a worker's drive", () => {
  it("is the first step, and opens as its root", () => {
    expect(pathCrumbs("C:\\Users\\ada", "worker")).toEqual([
      { label: "C:", path: "C:\\" },
      { label: "Users", path: "C:\\Users" },
      { label: "ada", path: "C:\\Users\\ada" },
    ]);
    expect(steps("C:\\", "worker")).toEqual(["C:\\"]);
    expect(steps("C:/Users/ada", "worker")).toEqual(["C:\\", "C:\\Users", "C:\\Users\\ada"]);
  });

  it("joins, goes up and normalizes", () => {
    expect(joinPath("C:\\", "Users", "worker")).toBe("C:\\Users");
    expect(joinPath("C:\\Users", "ada", "worker")).toBe("C:\\Users\\ada");
    expect(parentPath("C:\\Users\\ada", "worker")).toBe("C:\\Users");
    expect(parentPath("C:\\Users", "worker")).toBe("C:\\");
    expect(parentPath("C:\\", "worker")).toBe("");
    expect(parentPath("D:\\Shared\\x", "worker", ["D:\\Shared"])).toBe("D:\\Shared");
    expect(parentPath("D:\\Shared", "worker", ["D:\\Shared"])).toBe("");
    expect(parentPath("d:\\shared", "worker", ["D:\\Shared\\"])).toBe("");
    expect(normalizePath("C:", "worker")).toBe("C:\\");
    expect(normalizePath("C:\\Users\\", "worker")).toBe("C:\\Users");
    expect(normalizePath("C:/Users//ada/", "worker")).toBe("C:\\Users\\ada");
    expect(commonParent(["C:\\Users\\ada", "C:\\users\\bob\\x"], "worker")).toBe("C:\\Users");
    expect(commonParent(["C:\\a", "D:\\a"], "worker")).toBeUndefined();
  });

  it("is not a name with a colon", () => {
    expect(isWindowsPath("C:")).toBe(true);
    expect(isWindowsPath("C:/x")).toBe(true);
    expect(isWindowsPath("C:x")).toBe(false);
    expect(isWindowsPath("/srv/C:/x")).toBe(false);
  });
});

describe("a worker's network share", () => {
  const share = "\\\\nas\\media";

  it("is one step that is never split", () => {
    expect(pathCrumbs(`${share}\\films\\2026`, "worker")).toEqual([
      { label: share, path: share },
      { label: "films", path: `${share}\\films` },
      { label: "2026", path: `${share}\\films\\2026` },
    ]);
    expect(steps(share, "worker")).toEqual([share]);
    expect(steps(`${share}\\`, "worker")).toEqual([share]);
  });

  it("joins, goes up and normalizes", () => {
    expect(joinPath(share, "films", "worker")).toBe(`${share}\\films`);
    expect(parentPath(`${share}\\films\\2026`, "worker")).toBe(`${share}\\films`);
    expect(parentPath(`${share}\\films`, "worker")).toBe(share);
    // Nothing is above a share: up is the list of allowed folders.
    expect(parentPath(share, "worker")).toBe("");
    expect(parentPath(`${share}\\films`, "worker", [`${share}\\films`])).toBe("");
    expect(normalizePath(`${share}\\films\\`, "worker")).toBe(`${share}\\films`);
    expect(normalizePath(`${share}\\`, "worker")).toBe(share);
  });

  it("holds its items, and shares nothing with another one", () => {
    expect(commonParent([`${share}\\films\\a`, `${share}\\films\\b`], "worker")).toBe(
      `${share}\\films`,
    );
    expect(commonParent([`${share}\\films`, `${share}\\music`], "worker")).toBe(share);
    expect(commonParent([`${share}\\a`, "\\\\nas\\other\\a"], "worker")).toBeUndefined();
    expect(commonParent([`${share}\\a`, "C:\\a"], "worker")).toBeUndefined();
  });
});

describe("a worker's POSIX path", () => {
  it("splits, joins, goes up and normalizes", () => {
    expect(steps("/srv/photos", "worker")).toEqual(["/srv", "/srv/photos"]);
    expect(steps("/", "worker")).toEqual([]);
    expect(joinPath("/srv", "photos", "worker")).toBe("/srv/photos");
    expect(joinPath("/", "srv", "worker")).toBe("/srv");
    expect(parentPath("/srv/photos/2026", "worker", ["/srv/photos"])).toBe("/srv/photos");
    expect(parentPath("/srv/photos", "worker", ["/srv/photos"])).toBe("");
    expect(parentPath("/srv", "worker")).toBe("/");
    expect(normalizePath("/srv/photos/", "worker")).toBe("/srv/photos");
    expect(normalizePath("//", "worker")).toBe("/");
    expect(commonParent(["/srv/a", "/home/b"], "worker")).toBe("/");
  });

  it("keeps a backslash in a name", () => {
    expect(labels("/srv/a\\b", "worker")).toEqual(["srv", "a\\b"]);
    expect(normalizePath("/srv/a\\", "worker")).toBe("/srv/a\\");
  });
});

describe("a remote's path", () => {
  it("splits, joins, goes up and normalizes", () => {
    expect(steps("a/b", "remote")).toEqual(["a", "a/b"]);
    expect(joinPath("", "restic", "remote")).toBe("restic");
    expect(joinPath("restic", "photos", "remote")).toBe("restic/photos");
    expect(parentPath("restic/photos", "remote")).toBe("restic");
    expect(parentPath("restic", "remote")).toBe("");
    expect(normalizePath("/restic/photos/", "remote")).toBe("restic/photos");
    expect(commonParent(["a/b", "c"], "remote")).toBe("");
  });

  it("is never a Windows path, whatever its names look like", () => {
    expect(steps("C:/x", "remote")).toEqual(["C:", "C:/x"]);
    expect(steps("\\\\nas\\media/x", "remote")).toEqual(["\\\\nas\\media", "\\\\nas\\media/x"]);
    expect(normalizePath("a\\b/", "remote")).toBe("a\\b");
  });
});

describe("a snapshot's path", () => {
  it("splits, joins, goes up and normalizes", () => {
    expect(pathCrumbs("/C/Users", "snapshot")).toEqual([
      { label: "C", path: "/C" },
      { label: "Users", path: "/C/Users" },
    ]);
    expect(joinPath("/", "srv", "snapshot")).toBe("/srv");
    expect(parentPath("/srv/photos", "snapshot")).toBe("/srv");
    expect(parentPath("/srv", "snapshot")).toBe("/");
    expect(parentPath("/", "snapshot")).toBe("/");
    expect(normalizePath("srv//photos/", "snapshot")).toBe("/srv/photos");
    expect(commonParent(["/srv/a", "/home/b"], "snapshot")).toBe("/");
  });
});

describe("spaces in a path", () => {
  it("belong to its names, unless there is nothing else", () => {
    expect(exactPath(" photos ")).toBe(" photos ");
    expect(exactPath("  ")).toBe("");
    expect(normalizePath("/photos /", "remote")).toBe("photos ");
    expect(normalizePath("/srv/photos /", "worker")).toBe("/srv/photos ");
    expect(normalizePath("D:/Photos ", "worker")).toBe("D:\\Photos ");
    expect(normalizePath("/srv/photos ", "snapshot")).toBe("/srv/photos ");
    expect(normalizePath("  ", "remote")).toBe("");
    expect(normalizePath("  ", "snapshot")).toBe("/");
    expect(samePath("photos", "photos ", "remote")).toBe(false);
  });

  it("are easy to miss at its start and end", () => {
    expect(edgeSpaces("my photos")).toBeUndefined();
    expect(edgeSpaces("  ")).toBeUndefined();
    expect(edgeSpaces(" photos")).toBe("start");
    expect(edgeSpaces("photos ")).toBe("end");
    expect(edgeSpaces(" photos ")).toBe("both");
  });
});

describe("samePath", () => {
  it.each<[string, string, PathKind, boolean]>([
    ["/srv/a", "/srv/a/", "worker", true],
    ["/srv/a", "/srv/A", "worker", false],
    ["D:\\Data", "d:/data/", "worker", true],
    ["\\\\nas\\media", "\\\\NAS\\Media\\", "worker", true],
    ["a/b", "/a/b/", "remote", true],
    ["C:/a", "C:/A", "remote", false],
  ])("%s and %s in a %s: %s", (a, b, kind, want) => {
    expect(samePath(a, b, kind)).toBe(want);
  });
});
