import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { ValidationErrorSchema } from "@/gen/syncr/v1/api_pb";
import { RemoteSchema, RemoteService, type Backend } from "@/gen/syncr/v1/remotes_pb";
import * as fx from "@/test/fixtures";
import { mockTransport, renderWithProviders } from "@/test/render";

import { RemoteForm } from "./descriptor-form";
import { SIGN_IN_CHANNEL, signInFormBackend, type SignInMessage } from "./sign-in";

const authURL = "https://accounts.google.com/o/oauth2/v2/auth?state=st-1";

function drive(available = true): Backend {
  const b = fx.backend("drive");
  return { ...b, signIn: b.signIn && { ...b.signIn, available } };
}

/** post sends what /oauth/done would, once the form's listener is open. */
async function post(msg: SignInMessage) {
  const channel = new BroadcastChannel(SIGN_IN_CHANNEL);
  channel.postMessage(msg);
  channel.close();
  // Node delivers BroadcastChannel messages on a later turn.
  await new Promise((r) => setTimeout(r, 20));
}

/** listen records what the form posts on the channel. */
function listen() {
  const got: SignInMessage[] = [];
  const channel = new BroadcastChannel(SIGN_IN_CHANNEL);
  channel.onmessage = (e: MessageEvent<SignInMessage>) => got.push(e.data);
  return { got, close: () => channel.close() };
}

function fakeWindow() {
  const win = { location: { href: "" }, close: vi.fn(), focus: vi.fn() };
  const open = vi.spyOn(window, "open").mockReturnValue(win as unknown as Window);
  return { win, open };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("signInFormBackend", () => {
  it("makes the secrets a sign-in fills optional and advanced", () => {
    const b = signInFormBackend(fx.backend("drive"));
    for (const name of ["client_id", "client_secret", "token"]) {
      const f = b.fields.find((x) => x.name === name);
      expect(f).toMatchObject({ required: false, advanced: true, secret: true });
    }
    expect(b.fields.find((x) => x.name === "scope")?.advanced).toBe(false);
    // Types without sign-in are left as they are.
    const s3 = fx.backend("s3");
    expect(signInFormBackend(s3)).toBe(s3);
  });
});

describe("RemoteForm sign-in", () => {
  it("signs in in a new window and sends the grant with the remote", async () => {
    const user = userEvent.setup();
    const { win, open } = fakeWindow();
    const start = vi.fn().mockResolvedValue({ state: "st-1", authorizationUrl: authURL });
    const transport = mockTransport((r) => r.service(RemoteService, { startRemoteSignIn: start }));
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    renderWithProviders(<RemoteForm backend={drive()} onSubmit={onSubmit} />, { transport });

    // The secrets are optional now: nothing asks for them.
    expect(screen.getByTestId("sign-in-status")).toHaveTextContent("Not signed in yet.");
    await user.click(screen.getByRole("button", { name: "Sign in with Google" }));
    await waitFor(() => expect(start).toHaveBeenCalledTimes(1));
    expect(start.mock.calls[0][0]).toMatchObject({ backendType: "drive", scope: "drive.file" });
    expect(open).toHaveBeenCalledWith("", "syncr-sign-in", expect.stringContaining("popup"));
    await waitFor(() => expect(win.location.href).toBe(authURL));
    // A window reused by its name comes to the front.
    expect(win.focus).toHaveBeenCalled();
    expect(screen.getByRole("link", { name: "Open the Google sign-in" })).toHaveAttribute(
      "href",
      authURL,
    );
    expect(screen.getByTestId("sign-in-status")).toHaveTextContent("Waiting for the Google window");

    // Another form's sign-in is not this one.
    await post({ state: "someone-else", grant: "g-other" });
    expect(screen.getByTestId("sign-in-status")).toHaveTextContent("Waiting");

    const acks = listen();
    await post({ state: "st-1", grant: "g-1" });
    await waitFor(() =>
      expect(screen.getByTestId("sign-in-status")).toHaveTextContent("Signed in."),
    );
    expect(acks.got).toContainEqual({ state: "st-1", ack: true });
    acks.close();
    expect(screen.queryByRole("link", { name: "Open the Google sign-in" })).not.toBeInTheDocument();

    await user.type(screen.getByLabelText("Name"), "Photos");
    await user.click(screen.getByRole("button", { name: "Create remote" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(1));
    expect(onSubmit.mock.calls[0][0]).toMatchObject({
      name: "Photos",
      backendType: "drive",
      oauthGrant: "g-1",
      options: { scope: "drive.file" },
      secrets: {},
    });
  });

  it("shows a failed sign-in from the window", async () => {
    const user = userEvent.setup();
    fakeWindow();
    const transport = mockTransport((r) =>
      r.service(RemoteService, {
        startRemoteSignIn: () => ({ state: "st-1", authorizationUrl: authURL }),
      }),
    );
    renderWithProviders(<RemoteForm backend={drive()} onSubmit={vi.fn()} />, { transport });
    await user.click(screen.getByRole("button", { name: "Sign in with Google" }));
    await screen.findByText(/Waiting for the Google window/);
    await post({ state: "st-1", error: "Google said: access_denied." });
    expect(await screen.findByRole("alert")).toHaveTextContent("Google said: access_denied.");
    expect(screen.getByTestId("sign-in-status")).toHaveTextContent("Not signed in yet.");
  });

  it("closes the window when the controller refuses to start", async () => {
    const user = userEvent.setup();
    const { win } = fakeWindow();
    const transport = mockTransport((r) =>
      r.service(RemoteService, {
        startRemoteSignIn: () => {
          throw new ConnectError("too many sign-ins", Code.ResourceExhausted);
        },
      }),
    );
    renderWithProviders(<RemoteForm backend={drive()} onSubmit={vi.fn()} />, { transport });
    await user.click(screen.getByRole("button", { name: "Sign in with Google" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Too many sign-ins");
    expect(win.close).toHaveBeenCalled();
  });

  it("finishes a sign-in from a pasted address", async () => {
    const user = userEvent.setup();
    fakeWindow();
    const complete = vi.fn().mockResolvedValue({ oauthGrant: "g-2", state: "st-1" });
    const transport = mockTransport((r) =>
      r.service(RemoteService, {
        startRemoteSignIn: () => ({ state: "st-1", authorizationUrl: authURL }),
        completeRemoteSignIn: complete,
      }),
    );
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    renderWithProviders(<RemoteForm backend={drive()} onSubmit={onSubmit} />, { transport });
    await user.click(screen.getByRole("button", { name: "Sign in with Google" }));
    await user.click(await screen.findByRole("button", { name: "The window did not close?" }));
    const pasted = "http://localhost/oauth/callback?state=st-1&code=c";
    await user.type(screen.getByLabelText(/paste it here/), pasted);
    await user.click(screen.getByRole("button", { name: "Finish sign-in" }));
    await waitFor(() =>
      expect(screen.getByTestId("sign-in-status")).toHaveTextContent("Signed in."),
    );
    expect(complete.mock.calls[0][0]).toMatchObject({ callbackUrl: pasted });

    await user.type(screen.getByLabelText("Name"), "Photos");
    await user.click(screen.getByRole("button", { name: "Create remote" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(1));
    expect(onSubmit.mock.calls[0][0]).toMatchObject({ oauthGrant: "g-2" });
  });

  it("warns when the access changes after signing in", async () => {
    const user = userEvent.setup();
    fakeWindow();
    const transport = mockTransport((r) =>
      r.service(RemoteService, {
        startRemoteSignIn: () => ({ state: "st-1", authorizationUrl: authURL }),
      }),
    );
    renderWithProviders(<RemoteForm backend={drive()} onSubmit={vi.fn()} />, { transport });
    await user.click(screen.getByRole("button", { name: "Sign in with Google" }));
    await screen.findByText(/Waiting for the Google window/);
    await post({ state: "st-1", grant: "g-1" });
    await screen.findByText(/Signed in\./);
    expect(screen.queryByText(/You changed the access/)).not.toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: /Access/ }));
    await user.click(await screen.findByRole("option", { name: "Every file in the Drive" }));
    expect(await screen.findByText(/You changed the access/)).toBeInTheDocument();
  });

  it("shows what the controller said about the grant on save", async () => {
    const user = userEvent.setup();
    fakeWindow();
    const transport = mockTransport((r) =>
      r.service(RemoteService, {
        startRemoteSignIn: () => ({ state: "st-1", authorizationUrl: authURL }),
      }),
    );
    const onSubmit = vi.fn().mockRejectedValue(
      new ConnectError("invalid", Code.InvalidArgument, undefined, [
        {
          desc: ValidationErrorSchema,
          value: { violations: [{ field: "oauth_grant", message: "sign in again" }] },
        },
      ]),
    );
    renderWithProviders(<RemoteForm backend={drive()} onSubmit={onSubmit} />, { transport });
    await user.click(screen.getByRole("button", { name: "Sign in with Google" }));
    await screen.findByText(/Waiting for the Google window/);
    await post({ state: "st-1", grant: "g-1" });
    await screen.findByText(/Signed in\./);
    await user.type(screen.getByLabelText("Name"), "Photos");
    await user.click(screen.getByRole("button", { name: "Create remote" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Sign in again");
    // The refused grant is dropped: saving again does not send it.
    expect(screen.getByTestId("sign-in-status")).toHaveTextContent("Not signed in yet.");
    // Signing in again clears the old message.
    await user.click(screen.getByRole("button", { name: "Sign in with Google" }));
    await screen.findByText(/Waiting for the Google window/);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("takes the address of a sign-in page that could not report", async () => {
    const user = userEvent.setup();
    fakeWindow();
    const complete = vi.fn();
    const transport = mockTransport((r) =>
      r.service(RemoteService, {
        // The window comes back to another address than this page's.
        startRemoteSignIn: () => ({
          state: "st-1",
          authorizationUrl: authURL,
          redirectUrl: "https://syncr.example.com/oauth/callback",
        }),
        completeRemoteSignIn: complete,
      }),
    );
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    renderWithProviders(<RemoteForm backend={drive()} onSubmit={onSubmit} />, { transport });
    await user.click(screen.getByRole("button", { name: "Sign in with Google" }));
    expect(
      await screen.findByText(/sends the window back to https:\/\/syncr.example.com/),
    ).toBeInTheDocument();
    // The paste field is open already.
    const field = screen.getByLabelText(/paste it here/);

    await user.type(field, "https://syncr.example.com/oauth/done#state=other&grant=g-x");
    await user.click(screen.getByRole("button", { name: "Finish sign-in" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/from another sign-in/);

    await user.clear(field);
    await user.type(field, "https://syncr.example.com/oauth/done#state=st-1&grant=g-3");
    await user.click(screen.getByRole("button", { name: "Finish sign-in" }));
    await waitFor(() =>
      expect(screen.getByTestId("sign-in-status")).toHaveTextContent("Signed in."),
    );
    expect(complete).not.toHaveBeenCalled();
    await user.type(screen.getByLabelText("Name"), "Photos");
    await user.click(screen.getByRole("button", { name: "Create remote" }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(1));
    expect(onSubmit.mock.calls[0][0]).toMatchObject({ oauthGrant: "g-3" });
  });

  it("refuses a pasted callback of another sign-in", async () => {
    const user = userEvent.setup();
    fakeWindow();
    const complete = vi.fn().mockReturnValue({ oauthGrant: "g-9", state: "st-other" });
    const transport = mockTransport((r) =>
      r.service(RemoteService, {
        startRemoteSignIn: () => ({ state: "st-1", authorizationUrl: authURL }),
        completeRemoteSignIn: complete,
      }),
    );
    renderWithProviders(<RemoteForm backend={drive()} onSubmit={vi.fn()} />, { transport });
    await user.click(screen.getByRole("button", { name: "Sign in with Google" }));
    await user.click(await screen.findByRole("button", { name: "The window did not close?" }));
    await user.type(
      screen.getByLabelText(/paste it here/),
      "http://localhost/oauth/callback?state=st-other&code=c",
    );
    await user.click(screen.getByRole("button", { name: "Finish sign-in" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/from another sign-in/);
    expect(screen.getByTestId("sign-in-status")).not.toHaveTextContent("Signed in.");
    // Refused before the server would use up the other sign-in.
    expect(complete).not.toHaveBeenCalled();
  });

  it("asks to sign in before saving a new remote", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
    renderWithProviders(<RemoteForm backend={drive()} onSubmit={onSubmit} />);
    await user.type(screen.getByLabelText("Name"), "Photos");
    await user.click(screen.getByRole("button", { name: "Create remote" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Sign in with Google first.");
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it("says when the controller has no sign-in set up", () => {
    renderWithProviders(<RemoteForm backend={drive(false)} onSubmit={vi.fn()} />);
    expect(screen.getByRole("button", { name: "Sign in with Google" })).toBeDisabled();
    expect(screen.getByRole("note")).toHaveTextContent(/not set up on this controller/);
  });

  it("shows a stored remote as connected", () => {
    const remote = create(RemoteSchema, {
      id: "r-1",
      name: "Photos",
      backendType: "drive",
      options: { scope: "drive.file" },
      secretsSet: ["client_id", "client_secret", "token"],
    });
    renderWithProviders(<RemoteForm backend={drive()} remote={remote} onSubmit={vi.fn()} />);
    expect(screen.getByTestId("sign-in-status")).toHaveTextContent("Connected.");
    expect(screen.getByRole("button", { name: "Sign in again" })).toBeEnabled();
  });

  it("keeps a connected remote's sign-in secrets without offering to clear them", async () => {
    const user = userEvent.setup();
    const remote = create(RemoteSchema, {
      id: "r-1",
      name: "Photos",
      backendType: "drive",
      options: { scope: "drive.file" },
      secretsSet: ["client_id", "client_secret", "token"],
    });
    renderWithProviders(<RemoteForm backend={drive()} remote={remote} onSubmit={vi.fn()} />);
    await user.click(screen.getByRole("button", { name: /Advanced/ }));
    expect(screen.getAllByText("Saved")).toHaveLength(3);
    expect(screen.queryByRole("button", { name: /^Clear / })).not.toBeInTheDocument();
  });

  it.each([
    ["saved", { scope: "drive.file" }],
    // An API client may leave the scope to its default.
    ["left to its default", {}],
  ])("warns when a connected remote's access (%s) changes", async (_, options) => {
    const user = userEvent.setup();
    const remote = create(RemoteSchema, {
      id: "r-1",
      name: "Photos",
      backendType: "drive",
      options,
      secretsSet: ["client_id", "client_secret", "token"],
    });
    renderWithProviders(<RemoteForm backend={drive()} remote={remote} onSubmit={vi.fn()} />);
    expect(
      screen.queryByText("Changing the access needs signing in again."),
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: /Access/ }));
    await user.click(await screen.findByRole("option", { name: "Every file in the Drive" }));
    expect(
      await screen.findByText("Changing the access needs signing in again."),
    ).toBeInTheDocument();
  });
});
