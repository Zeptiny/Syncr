import { describe, expect, it } from "vitest";

import { isWindowsTree, isWithinRoots, treeToLocal } from "./restic-paths";

describe("treeToLocal", () => {
  it.each<[string, string, string | undefined]>([
    ["/srv/photos/2026", "linux", "/srv/photos/2026"],
    ["/", "linux", "/"],
    ["/home/ada", "darwin", "/home/ada"],
    ["/C/Users/ada/Documents", "windows", "C:\\Users\\ada\\Documents"],
    ["/c/Users/ada", "Windows", "C:\\Users\\ada"],
    ["/D", "windows", "D:\\"],
    ["/D/", "windows", "D:\\"],
    // No safe answer: the tree root, a UNC-like or unknown first segment,
    // a segment that could not be a Windows name.
    ["/", "windows", undefined],
    ["/server/share/x", "windows", undefined],
    ["/C/a:b", "windows", undefined],
    ["/C/a\\b", "windows", undefined],
    ["relative/path", "linux", undefined],
    ["", "windows", undefined],
  ])("%s on %s", (tree, os, want) => {
    expect(treeToLocal(tree, os)).toBe(want);
  });

  it("treats an unknown OS as not Windows", () => {
    expect(treeToLocal("/C/Users", undefined)).toBe("/C/Users");
  });
});

describe("isWithinRoots", () => {
  it.each<[string, string[], string, boolean]>([
    ["/srv/restore", ["/srv", "/mnt"], "linux", true],
    ["/srv", ["/srv"], "linux", true],
    ["/srv/", ["/srv"], "linux", true],
    ["/srvx/restore", ["/srv"], "linux", false],
    ["/home/ada", ["/srv", "/mnt"], "linux", false],
    ["/srv/../etc", ["/srv"], "linux", false],
    ["/Srv/restore", ["/srv"], "linux", false],
    ["/anything", ["/"], "linux", true],
    ["", ["/srv"], "linux", false],
    ["/srv/x", [], "linux", false],
    ["D:\\Restore\\x", ["D:\\Restore"], "windows", true],
    ["d:\\restore\\X", ["D:\\Restore"], "windows", true],
    ["D:/Restore/x", ["D:\\Restore"], "windows", true],
    ["D:\\RestoreOther", ["D:\\Restore"], "windows", false],
    ["C:\\Users\\ada", ["C:\\"], "windows", true],
    ["\\\\nas\\media", ["\\\\nas\\media"], "windows", true],
    ["\\\\NAS\\media\\films", ["\\\\nas\\media\\"], "windows", true],
    ["\\\\nas\\media2", ["\\\\nas\\media"], "windows", false],
    ["\\\\nas", ["\\\\nas\\media"], "windows", false],
    ["D:\\Restore\\..\\Windows", ["D:\\Restore"], "windows", false],
  ])("%s in %j on %s", (path, roots, os, want) => {
    expect(isWithinRoots(path, roots, os)).toBe(want);
  });
});

describe("isWindowsTree", () => {
  it("recognizes snapshots made on Windows by their paths", () => {
    expect(isWindowsTree(["C:\\Users\\ada\\Documents"])).toBe(true);
    expect(isWindowsTree(["\\\\nas\\share"])).toBe(true);
    expect(isWindowsTree(["/srv/photos"])).toBe(false);
    expect(isWindowsTree([])).toBe(false);
  });
});
