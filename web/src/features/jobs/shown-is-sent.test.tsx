import { create } from "@bufbuild/protobuf";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vitest";

import {
  JobDefinitionSchema,
  type ResticBackupDefinition,
  type Worker,
} from "@/gen/syncr/v1/api_pb";
import { RcloneTransferMode, ResticRemoteSourceMethod } from "@/gen/syncr/v1/link_pb";
import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";
import { renderWithProviders } from "@/test/render";

import {
  emptyTimeLimit,
  emptyTransfer,
  forWorkerOS,
  toDefinition,
  transferState,
  validateTransfer,
  type JobDefinitionState,
} from "./definition";
import { emptyHooks } from "./hooks";
import { JobDefinitionEditor } from "./job-definition-editor";
import { emptyRemoteSource } from "./remote-source";
import { backupState, emptyBackup } from "./restic-definition";

const now = Date.UTC(2026, 10, 10, 12);
const workers = m5.workers(now);
const nas = workers.find((w) => w.id === fx.ids.nas)!;
const windows = workers.find((w) => w.info?.os === "windows")!;
const neverSeen: Worker = { ...nas, id: "w-new", name: "new-01", info: undefined };

const rest = { timeLimit: emptyTimeLimit(), hooks: emptyHooks() };

/** open edits a definition; sent() is what the form would send for the job's worker. */
function open(
  initial: JobDefinitionState,
  { worker, runsOn }: { worker?: Worker; runsOn?: Worker[] } = {},
) {
  let state = initial;
  function Form() {
    const [s, setS] = useState(initial);
    state = s;
    return (
      <JobDefinitionEditor
        value={s}
        onChange={setS}
        errors={{}}
        remotes={[]}
        backends={new Map()}
        repositories={[]}
        worker={worker}
        runTarget={runsOn && { workers: runsOn }}
      />
    );
  }
  renderWithProviders(<Form />);
  return {
    user: userEvent.setup(),
    sent: () => toDefinition(forWorkerOS(state, worker?.info?.os)).operation?.value,
  };
}

describe("the VSS switch of a backup shows what is sent", () => {
  const backup = (useFsSnapshot: boolean): JobDefinitionState => ({
    kind: "restic_backup",
    backup: { ...emptyBackup(), useFsSnapshot },
    ...rest,
  });
  const vss = () => screen.getByRole("switch", { name: "Use a volume snapshot (VSS)" });

  it.each<[string, { worker?: Worker; runsOn?: Worker[] }]>([
    ["a label nobody has", { runsOn: [] }],
    ["a label of Linux workers", { runsOn: [nas] }],
    ["a label of both", { runsOn: [nas, windows] }],
    ["a worker that never connected", { worker: neverSeen, runsOn: [] }],
    ["a Windows worker", { worker: windows, runsOn: [windows] }],
  ])("on for %s, and can be turned off", async (_name, target) => {
    const { user, sent } = open(backup(true), target);
    expect(sent()).toMatchObject({ useFsSnapshot: true });
    expect(vss()).toBeChecked();
    expect(vss()).toBeEnabled();
    await user.click(vss());
    expect(vss()).not.toBeChecked();
    expect(sent()).toMatchObject({ useFsSnapshot: false });
  });

  it("off for a chosen worker that is not Windows, which gets none", () => {
    const { sent } = open(backup(true), { worker: nas, runsOn: [nas] });
    expect(sent()).toMatchObject({ useFsSnapshot: false });
    expect(vss()).not.toBeChecked();
    expect(vss()).toBeDisabled();
  });

  it.each<[string, Worker[], boolean]>([
    ["one of the workers is Windows", [nas, windows], true],
    ["no worker has reported in", [], true],
    ["none of the workers is Windows", [nas], false],
  ])("when it is off and %s", (_name, runsOn, enabled) => {
    open(backup(false), { runsOn });
    expect((vss() as HTMLButtonElement).disabled).toBe(!enabled);
  });
});

describe("a switch of another mode is shown off, as it is sent", () => {
  it("in a transfer", async () => {
    const { user, sent } = open({
      kind: "rclone_transfer",
      transfer: { ...emptyTransfer(), trackRenames: true, deleteEmptySrcDirs: true },
      ...rest,
    });
    await user.click(screen.getByRole("button", { name: "More options and filters" }));
    const both = () => [
      screen.getByRole("switch", { name: "Detect renames" }),
      screen.getByRole("switch", { name: "Remove emptied source folders" }),
    ];
    expect(sent()).toMatchObject({ options: { trackRenames: false, deleteEmptySrcDirs: false } });
    for (const s of both()) expect(s).not.toBeChecked();
    await user.click(screen.getByRole("radio", { name: /^Sync/ }));
    expect(both()[0]).toBeChecked();
    expect(both()[1]).not.toBeChecked();
  });

  it("in a backup of a remote", () => {
    const { sent } = open({
      kind: "restic_backup",
      backup: {
        ...emptyBackup(),
        source: "remote",
        remote: {
          ...emptyRemoteSource(),
          method: ResticRemoteSourceMethod.MOUNT,
          fastList: true,
        },
      },
      ...rest,
    });
    // Advanced opens by itself: something is set there.
    expect(sent()).toMatchObject({ remoteSource: { fastList: false } });
    expect(screen.getByRole("switch", { name: "Fast listing" })).not.toBeChecked();
  });
});

describe("the safety checks of a sync", () => {
  const transfer = (over: Partial<ReturnType<typeof emptyTransfer>>): JobDefinitionState => ({
    kind: "rclone_transfer",
    transfer: { ...emptyTransfer(), ...over },
    ...rest,
  });
  const limit = () => screen.queryByRole("textbox", { name: "Delete limit" });
  const empty = () => screen.queryByRole("switch", { name: "Allow an empty source" });

  it("show for a sync only, and only a sync sends them", async () => {
    const { user, sent } = open(transfer({}));
    expect(limit()).not.toBeInTheDocument();
    expect(empty()).not.toBeInTheDocument();
    expect(sent()).toMatchObject({ options: { allowEmptySource: false, maxDelete: undefined } });

    await user.click(screen.getByRole("radio", { name: /^Sync/ }));
    expect(empty()).not.toBeChecked();
    await user.type(limit()!, "250");
    await user.click(empty()!);
    expect(sent()).toMatchObject({ options: { allowEmptySource: true, maxDelete: 250 } });

    await user.click(screen.getByRole("radio", { name: /^Copy.*Nothing is deleted/ }));
    expect(sent()).toMatchObject({ options: { allowEmptySource: false, maxDelete: undefined } });
  });

  it.each([
    ["", undefined],
    ["1", undefined],
    ["0", /above zero/],
    ["2.5", /above zero/],
    ["-3", /above zero/],
    ["99999999999", /above zero/],
  ])("a delete limit of %j", (maxDelete, error) => {
    const at = { remoteId: "", path: "/srv/a" };
    const s = { ...emptyTransfer(), source: at, destination: { ...at, path: "/srv/b" }, maxDelete };
    const problem = validateTransfer({ ...s, mode: RcloneTransferMode.SYNC }).maxDelete;
    if (error) expect(problem).toMatch(error);
    else expect(problem).toBeUndefined();
    // It is not shown for a copy, so it cannot hold one up.
    expect(validateTransfer({ ...s, mode: RcloneTransferMode.COPY }).maxDelete).toBeUndefined();
  });

  it("come back from a stored job", () => {
    const stored = transfer({
      mode: RcloneTransferMode.SYNC,
      maxDelete: "40",
      allowEmptySource: true,
    });
    const def = create(JobDefinitionSchema, toDefinition(stored));
    expect(transferState(def)).toMatchObject({ maxDelete: "40", allowEmptySource: true });
  });
});

describe("a backup of empty folders", () => {
  it("is allowed for a worker's folders, and never sent for a remote's", async () => {
    const { user, sent } = open({ kind: "restic_backup", backup: emptyBackup(), ...rest });
    const allow = () => screen.queryByRole("switch", { name: "Back up empty folders" });
    expect(sent()).toMatchObject({ allowEmpty: false });
    await user.click(allow()!);
    expect(sent()).toMatchObject({ allowEmpty: true });
    const def = create(JobDefinitionSchema, {
      operation: { case: "resticBackup", value: { allowEmpty: true } },
    });
    expect(backupState(def.operation.value as ResticBackupDefinition).allowEmpty).toBe(true);

    await user.click(screen.getByRole("radio", { name: /^A folder on a remote/ }));
    expect(allow()).not.toBeInTheDocument();
    expect(sent()).not.toHaveProperty("allowEmpty");
  });
});
