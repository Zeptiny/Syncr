import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import {
  UserRole,
  UserSchema,
  UserService,
  type UpdateUserRequest,
  type User,
} from "@/gen/syncr/v1/users_pb";
import { signedIn } from "@/test/app-api";
import { mockTransport, renderApp } from "@/test/render";

const now = Date.now();

/** api stores one user besides the admin; UpdateUser checks its version, as the controller does. */
function api() {
  let bob = create(UserSchema, {
    id: "u-bob",
    username: "bob",
    displayName: "Bob",
    role: UserRole.USER,
    version: 3n,
  });
  let gone = false;
  const updates: UpdateUserRequest[] = [];
  /** elsewhere changes the stored user behind the page's back. */
  const elsewhere = (patch: Partial<User>) => {
    bob = { ...bob, ...patch, version: bob.version + 1n };
  };
  const transport = mockTransport((router) => {
    signedIn(router, now);
    router.service(UserService, {
      listUsers: () => ({ users: gone ? [] : [bob] }),
      getUser: () => {
        if (gone) throw new ConnectError("user not found", Code.NotFound);
        return { user: bob };
      },
      updateUser: (req) => {
        updates.push(req);
        if (gone) throw new ConnectError("user not found", Code.NotFound);
        if (req.version !== bob.version)
          throw new ConnectError("user was modified concurrently; retry", Code.Aborted);
        elsewhere({
          ...(req.displayName === undefined ? {} : { displayName: req.displayName }),
          ...(req.role === UserRole.UNSPECIFIED ? {} : { role: req.role }),
          ...(req.disabled === undefined ? {} : { disabled: req.disabled }),
        });
        return { user: bob };
      },
    });
  });
  return { transport, updates, elsewhere, stored: () => bob, remove: () => (gone = true) };
}

async function openEditor(transport: ReturnType<typeof api>["transport"]) {
  const user = userEvent.setup();
  renderApp("/users", transport);
  await user.click(await screen.findByRole("button", { name: "Actions for bob" }));
  await user.click(await screen.findByRole("menuitem", { name: "Edit" }));
  const dialog = within(await screen.findByRole("dialog"));
  const save = () => user.click(dialog.getByRole("button", { name: "Save changes" }));
  return { user, dialog, save };
}

describe("editing a user that changed meanwhile", () => {
  it("saves on the second try after the user signed in", async () => {
    const a = api();
    const { user, dialog, save } = await openEditor(a.transport);
    await user.click(dialog.getByRole("switch", { name: "Disable sign-in" }));
    a.elsewhere({ lastLoginAt: timestampFromMs(now) });
    await save();
    expect(await dialog.findByRole("alert")).toHaveTextContent(/Your changes are kept: save again/);
    expect(dialog.getByRole("switch", { name: "Disable sign-in" })).toBeChecked();
    await save();
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(a.stored().disabled).toBe(true);
  });

  it("keeps someone else's change to a field left alone here", async () => {
    const a = api();
    const { user, dialog, save } = await openEditor(a.transport);
    await user.clear(dialog.getByLabelText(/^Display name/));
    await user.type(dialog.getByLabelText(/^Display name/), "Robert");
    a.elsewhere({ role: UserRole.ADMIN });
    await save();
    expect(await dialog.findByRole("alert")).toHaveTextContent("the role is now Administrator");
    expect(dialog.getByRole("combobox", { name: "Role" })).toHaveTextContent("Administrator");
    expect(dialog.getByLabelText(/^Display name/)).toHaveValue("Robert");
    await save();
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(a.updates.at(-1)).toMatchObject({ displayName: "Robert", role: UserRole.UNSPECIFIED });
    expect(a.stored()).toMatchObject({ displayName: "Robert", role: UserRole.ADMIN });
  });

  it("says so before it replaces someone else's change to the same field", async () => {
    const a = api();
    const { user, dialog, save } = await openEditor(a.transport);
    await user.clear(dialog.getByLabelText(/^Display name/));
    await user.type(dialog.getByLabelText(/^Display name/), "Robert");
    a.elsewhere({ displayName: "Bobby" });
    await save();
    const alert = await dialog.findByRole("alert");
    expect(alert).toHaveTextContent("the display name is now “Bobby”");
    expect(alert).toHaveTextContent("Saving again replaces it with what you entered here.");
    expect(a.stored().displayName).toBe("Bobby");
    expect(dialog.getByLabelText(/^Display name/)).toHaveValue("Robert");
    await save();
    await waitFor(() => expect(a.stored().displayName).toBe("Robert"));
  });

  it("says when the user was deleted", async () => {
    const a = api();
    const { user, dialog, save } = await openEditor(a.transport);
    await user.type(dialog.getByLabelText(/^Display name/), "x");
    a.remove();
    await save();
    expect(await dialog.findByRole("alert")).toHaveTextContent("User not found");
  });
});
