import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vitest";

import { LocationEditor } from "@/components/app/location-editor";
import { PathsEditor } from "@/components/app/paths-editor";
import { validateWorkerFilesSearch } from "@/features/files/search";
import {
  emptyRestore,
  restoreSummary,
  toRestoreRequest,
  validateRestore,
} from "@/features/repositories/model";
import {
  emptyRepositoryForm,
  toRepositoryInput,
  validateRepositoryForm,
} from "@/features/repositories/repository-form";
import { FilterAction } from "@/gen/syncr/v1/link_pb";
import * as fx from "@/test/fixtures";
import { renderWithProviders } from "@/test/render";

import {
  emptyBisync,
  filtersNeedResync,
  sidesOverlap,
  toBisync,
  validateBisync,
} from "./bisync-definition";
import { emptyCopy, toCopy } from "./copy-definition";
import { emptyTransfer, toTransferDefinition, validateTransfer } from "./definition";
import { FilterRuleList, PatternList } from "./pattern-list";
import { emptyRemoteSource, toRemoteSource } from "./remote-source";
import { emptyBackup, toBackup, validateBackup } from "./restic-definition";

// A folder may be named "photos " on Linux and on most remotes: a sync to
// it that is sent as "photos" deletes the files there.
describe("paths are sent byte for byte", () => {
  const transfer = (source: string, destination: string) => ({
    ...emptyTransfer(),
    source: { remoteId: "", path: source },
    destination: { remoteId: "r1", path: destination },
  });

  it("in a transfer", () => {
    const op = toTransferDefinition(transfer("/srv/ in ", "photos ")).operation;
    if (op?.case !== "rcloneTransfer") throw new Error("not a transfer");
    expect(op.value.source?.path).toBe("/srv/ in ");
    expect(op.value.destination?.path).toBe("photos ");
    // Two folders, not one.
    const side = (path: string) => ({ remoteId: "r1", path });
    const s = { ...emptyTransfer(), source: side("photos"), destination: side("photos ") };
    expect(validateTransfer(s)).toEqual({});
    expect(validateTransfer({ ...s, source: side("photos ") }).destPath).toMatch(/same/);
    // What would be sent is what is checked.
    expect(validateTransfer(transfer(" /srv/in", "out")).sourcePath).toMatch(/absolute path/);
  });

  it("and only spaces are an empty path", () => {
    const op = toTransferDefinition(transfer("  ", "  ")).operation;
    if (op?.case !== "rcloneTransfer") throw new Error("not a transfer");
    expect(op.value.destination?.path).toBe("");
    expect(validateTransfer(transfer("  ", "  ")).sourcePath).toMatch(/absolute path/);
  });

  it("in a two-way sync", () => {
    const s = {
      ...emptyBisync(),
      path1: { remoteId: "r1", path: "photos" },
      path2: { remoteId: "r1", path: "photos " },
    };
    const d = toBisync(s);
    expect([d.path1?.path, d.path2?.path]).toEqual(["photos", "photos "]);
    expect(sidesOverlap(s.path1, s.path2)).toBe(false);
    expect(validateBisync(s)).toEqual({});
    // Another folder is another pair: its filters are its own.
    const filters = [{ action: FilterAction.EXCLUDE, pattern: "*.tmp" }];
    expect(filtersNeedResync(s, { ...s, filters })).toBe(true);
    expect(filtersNeedResync(s, { ...s, path2: s.path1, filters })).toBe(false);
  });

  it("in a backup and its excludes", () => {
    const s = {
      ...emptyBackup(),
      repositoryId: "p1",
      paths: ["/srv/photos ", "/srv/photos", " ", "/srv/photos"],
      excludes: ["/srv/photos/cache ", ""],
    };
    expect(toBackup(s)).toMatchObject({
      paths: ["/srv/photos ", "/srv/photos"],
      excludes: ["/srv/photos/cache "],
    });
    expect(validateBackup({ ...s, paths: [" /srv/photos"] }).paths).toMatch(/absolute paths/);
    expect(validateBackup({ ...s, paths: ["  "] }).paths).toMatch(/at least one/);
  });

  it("in a backup of a remote, a copy and a restore", () => {
    expect(toRemoteSource({ ...emptyRemoteSource(), path: "/photos /" }).path).toBe("photos ");
    expect(toCopy({ ...emptyCopy(), paths: ["/srv/photos ", " "] }).paths).toEqual([
      "/srv/photos ",
    ]);
    const restore = { ...emptyRestore(), workerId: "w1", target: "/srv/restore " };
    const op = toRestoreRequest("p1", { id: "s1" }, { mode: "snapshot" }, restore).definition
      ?.operation;
    expect(op?.value).toMatchObject({ target: "/srv/restore " });
    expect(restoreSummary({ mode: "snapshot" }, restore, "nas-01")).toContain(
      "/srv/restore  on nas-01",
    );
    expect(validateRestore({ mode: "snapshot" }, { ...restore, target: "  " }).target).toMatch(
      /Choose the folder/,
    );
  });

  it("in the filters of every kind that has them", () => {
    // "- /keep " protects that folder in a sync's destination; "- /keep" another.
    const filters = [
      { action: FilterAction.EXCLUDE, pattern: "/keep " },
      { action: FilterAction.INCLUDE, pattern: " " },
    ];
    const kept = [{ action: FilterAction.EXCLUDE, pattern: "/keep " }];
    expect(toTransferDefinition({ ...emptyTransfer(), filters }).operation?.value).toMatchObject({
      options: { filters: kept },
    });
    expect(toBisync({ ...emptyBisync(), filters }).options?.filters).toEqual(kept);
    expect(toRemoteSource({ ...emptyRemoteSource(), filters }).filters).toEqual(kept);
  });

  it("in the address of a worker's folder", () => {
    expect(validateWorkerFilesSearch({ path: "/srv/photos " })).toEqual({ path: "/srv/photos " });
    expect(validateWorkerFilesSearch({ path: "  " })).toEqual({ path: undefined });
  });

  it("but not for a repository, whose path the controller trims", () => {
    const s = { ...emptyRepositoryForm("r1", "restic/photos "), name: "Photos", password: "x" };
    expect(validateRepositoryForm(s, false).path).toMatch(/cannot start or end with a space/);
    expect(validateRepositoryForm({ ...s, path: "photos /" }, false).path).toBeDefined();
    expect(validateRepositoryForm({ ...s, path: " " }, false).path).toBeUndefined();
    expect(toRepositoryInput({ ...s, path: " " }).path).toBe("");
  });
});

describe("a space at the end of a path", () => {
  it("is pointed out under the field", async () => {
    function Form() {
      const [value, setValue] = useState({ remoteId: "r2", path: "" });
      return (
        <LocationEditor
          id="dst"
          label="To"
          value={value}
          onChange={setValue}
          remotes={fx.remotes(Date.UTC(2026, 10, 10))}
          backends={new Map()}
        />
      );
    }
    renderWithProviders(<Form />);
    const user = userEvent.setup();
    const path = screen.getByLabelText("Path");
    await user.type(path, "photos");
    expect(screen.queryByText(/with a space/)).not.toBeInTheDocument();
    await user.type(path, " ");
    expect(path).toHaveValue("photos ");
    // The hint joins the field's help.
    expect(path).toHaveAccessibleDescription(
      /^Relative to the remote.* Ends with a space\. It counts as part of the name\.$/,
    );
    await user.type(path, "2026");
    expect(screen.queryByText(/with a space/)).not.toBeInTheDocument();
  });

  it("is pointed out on the row it is in", () => {
    renderWithProviders(
      <>
        <PathsEditor id="paths" value={["/srv/a", " /srv/b "]} onChange={() => {}} />
        <PatternList id="excludes" value={["*.tmp", "cache "]} onChange={() => {}} />
        <FilterRuleList
          value={[{ action: FilterAction.EXCLUDE, pattern: "/keep " }]}
          onChange={() => {}}
        />
      </>,
    );
    expect(screen.getByLabelText("Path 1")).not.toHaveAccessibleDescription();
    expect(screen.getByLabelText("Path 2")).toHaveAccessibleDescription(
      "Starts and ends with a space. They count as part of the name.",
    );
    expect(screen.getAllByText(/with a space/)).toHaveLength(3);
  });
});
