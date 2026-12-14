import { zodResolver } from "@hookform/resolvers/zod";
import { useEffect, useId, useMemo, useRef, useState } from "react";
import { FormProvider, useForm, type FieldPath, type Resolver } from "react-hook-form";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { FieldKind, type Backend, type BackendField, type Remote } from "@/gen/syncr/v1/remotes_pb";
import { errorMessage, fieldViolations } from "@/lib/errors";

import { DescriptorFields } from "./descriptor-fields";
import { FieldShell, MembersField, WrappedRemoteField } from "./fields";
import { providerLabel, signInFormBackend, type SignInGrant } from "./sign-in";
import { SignInPanel } from "./sign-in-panel";
import {
  buildSchema,
  defaultValues,
  fixedSecretFields,
  mapViolations,
  membersField,
  toRemoteInput,
  type DescriptorValues,
  type RemoteInputInit,
} from "./schema";

/** RemoteFormProps configures RemoteForm. */
export interface RemoteFormProps {
  backend: Backend;
  /** remote is the stored remote when editing. */
  remote?: Remote;
  /** remotes and backends feed the union member and wrapped remote pickers. */
  remotes?: Remote[];
  backends?: Map<string, Backend>;
  /**
   * onSubmit sends the input. If it rejects with INVALID_ARGUMENT and a
   * ValidationError, the violations are shown on their fields.
   */
  onSubmit: (input: RemoteInputInit) => Promise<unknown>;
  submitLabel?: string;
  onCancel?: () => void;
  /** footer renders extra actions on the left of the footer (e.g. delete). */
  footer?: React.ReactNode;
  /**
   * extra renders a full-width block above the footer and gets a function
   * that returns the form's current, unsaved input (e.g. "Test remote").
   */
  extra?: (input: () => RemoteInputInit) => React.ReactNode;
  /**
   * renderField overrides a descriptor field's control (e.g. SFTP host keys
   * with a fetch button); undefined falls back to the default control.
   */
  renderField?: (field: BackendField, idPrefix: string) => React.ReactNode | undefined;
}

function capitalize(s: string): string {
  return s.charAt(0).toUpperCase() + s.slice(1);
}

/**
 * RemoteForm renders a remote's form: its name, the backend descriptor's
 * fields (DescriptorFields), for unions the members and for wrapper types
 * where the data is stored. Server field violations land on their fields.
 *
 * A backend with sign_in (Google Drive) shows a sign-in panel (SignInPanel)
 * and sends the grant of a finished sign-in with the input
 * (RemoteInput.oauth_grant); the secrets it fills move to Advanced options.
 *
 * Fixed fields (BackendField.fixed) are read-only when editing, and are
 * never sent changed: fixed secrets are not sent at all. A new remote with
 * a fixed secret asks the user to confirm that they kept a copy before it
 * can be created.
 */
export function RemoteForm({
  backend: descriptor,
  remote,
  remotes = [],
  backends = new Map(),
  onSubmit,
  submitLabel,
  onCancel,
  footer,
  extra,
  renderField,
}: RemoteFormProps) {
  const idPrefix = useId().replaceAll(":", "");
  // A type that signs in to an account shows its sign-in instead of the
  // secrets the sign-in fills (those move to Advanced options, optional).
  const backend = useMemo(() => signInFormBackend(descriptor), [descriptor]);
  const signIn = descriptor.signIn;
  const [grant, setGrant] = useState<SignInGrant | undefined>();
  // The current grant, for a save that ends after another sign-in.
  const grantRef = useRef(grant);
  useEffect(() => {
    grantRef.current = grant;
  });
  const [signInError, setSignInError] = useState<string | undefined>();
  const schema = useMemo(
    () => buildSchema(backend, { secretsSet: remote?.secretsSet, editing: !!remote }),
    [backend, remote],
  );
  const form = useForm<DescriptorValues>({
    resolver: zodResolver(schema) as unknown as Resolver<DescriptorValues>,
    defaultValues: defaultValues(backend, remote),
    mode: "onTouched",
  });
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [formError, setFormError] = useState<string | undefined>();
  // A new remote with secrets that are never shown again waits until the
  // user says they kept a copy, of the values typed now: a changed value
  // (e.g. generated again) needs the box ticked again.
  const kept = remote ? [] : fixedSecretFields(backend);
  const keptValues = JSON.stringify(
    kept.length
      ? form.watch(kept.map((f) => `values.${f.name}` as FieldPath<DescriptorValues>))
      : [],
  );
  const [savedFor, setSavedFor] = useState<string | undefined>();
  const saved = savedFor === keptValues;
  const needsAck = kept.length > 0 && !saved;

  const advanced = backend.fields.filter((f) => f.advanced);
  const errors = form.formState.errors;
  const watchedScope: unknown = signIn?.scopeField
    ? form.watch(`values.${signIn.scopeField}` as FieldPath<DescriptorValues>)
    : undefined;
  const scope = typeof watchedScope === "string" ? watchedScope : "";
  const input = (values: DescriptorValues): RemoteInputInit => ({
    ...toRemoteInput(backend, values, remote),
    ...(grant ? { oauthGrant: grant.id } : {}),
  });

  const connected = !!signIn && signIn.secretFields.every((n) => remote?.secretsSet.includes(n));
  // A remote saved without the scope option (an API client may omit it)
  // has the field's default, as the controller reads it.
  const storedScope =
    signIn?.scopeField && remote
      ? remote.options[signIn.scopeField] ||
        descriptor.fields.find((f) => f.name === signIn.scopeField)?.defaultValue
      : undefined;

  const submit = form.handleSubmit(async (values) => {
    setFormError(undefined);
    setSignInError(undefined);
    // A new remote of a type that signs in needs the sign-in, or every
    // credential typed under Advanced options (the server says which are
    // missing when only some are).
    if (
      signIn &&
      !grant &&
      !connected &&
      signIn.secretFields.every((n) => !String(values.values[n] ?? "").trim())
    ) {
      setSignInError(`Sign in with ${providerLabel(signIn)} first.`);
      return;
    }
    // A sign-in finished while the save runs replaces the grant: only the
    // grant this save sent is used up or refused.
    const sent = grant?.id;
    const dropSent = () => setGrant((g) => (g?.id === sent ? undefined : g));
    try {
      await onSubmit(input(values));
      // The grant is used up once saved.
      dropSent();
    } catch (err) {
      const violations = fieldViolations(err);
      const signInViolations = violations.filter((v) => v.field === "oauth_grant");
      if (signInViolations.length) {
        // The controller refused the grant (expired, used): it is no use.
        if (grantRef.current?.id === sent) {
          setSignInError(signInViolations.map((v) => capitalize(v.message)).join(" "));
        }
        dropSent();
      }
      const { fields, other } = mapViolations(
        backend,
        violations.filter((v) => v.field !== "oauth_grant"),
      );
      for (const f of fields) {
        form.setError(f.path as FieldPath<DescriptorValues>, {
          type: "server",
          message: f.message,
        });
      }
      if (fields.some((f) => advanced.some((a) => f.path === `values.${a.name}`))) {
        setAdvancedOpen(true);
      }
      if (other.length) setFormError(other.map((v) => `${v.field}: ${v.message}`).join(" "));
      else if (!fields.length && !signInViolations.length) setFormError(errorMessage(err));
    }
  });

  const nameId = `${idPrefix}-name`;
  const nameError = errors.name?.message;
  const isUnion = !!membersField(backend);

  return (
    <FormProvider {...form}>
      <form
        onSubmit={(e) => void submit(e)}
        noValidate
        className="flex flex-col gap-6"
        aria-label={`${backend.label} remote`}
      >
        <div className="flex flex-col gap-5">
          <FieldShell
            id={nameId}
            label="Name"
            help="How this remote appears in jobs and pickers. Unique among your remotes."
            error={nameError}
          >
            <Input
              id={nameId}
              className="max-w-md bg-card"
              autoComplete="off"
              placeholder={isUnion ? "Pooled disks" : `My ${backend.label}`}
              aria-invalid={nameError ? true : undefined}
              {...form.register("name")}
            />
          </FieldShell>
          {signIn && (
            <SignInPanel
              backend={descriptor}
              signIn={signIn}
              idPrefix={idPrefix}
              connected={connected}
              scope={scope}
              storedScope={storedScope}
              grant={grant}
              onGrant={(g) => {
                setGrant(g);
                setSignInError(undefined);
              }}
              onStart={() => setSignInError(undefined)}
              serverError={signInError}
            />
          )}
          <DescriptorFields
            descriptor={backend}
            secretsSet={remote?.secretsSet}
            storedOptions={remote?.options}
            keptSecrets={signIn?.secretFields}
            idPrefix={idPrefix}
            openAdvanced={advancedOpen}
            onOpenAdvancedChange={setAdvancedOpen}
            renderField={(f) =>
              f.kind === FieldKind.MEMBERS ? (
                <MembersField
                  field={f}
                  idPrefix={idPrefix}
                  remotes={remotes}
                  backends={backends}
                  selfId={remote?.id}
                />
              ) : f.kind === FieldKind.WRAPPED ? (
                <WrappedRemoteField
                  field={f}
                  idPrefix={idPrefix}
                  remotes={remotes}
                  backends={backends}
                  selfId={remote?.id}
                />
              ) : (
                renderField?.(f, idPrefix)
              )
            }
          />
        </div>

        {formError && (
          <p role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-[13px] text-danger">
            {formError}
          </p>
        )}

        {extra?.(() => input(form.getValues()))}

        {kept.length > 0 && (
          <div className="flex items-start gap-2.5 rounded-lg border bg-muted/50 px-3.5 py-3">
            <Checkbox
              id={`${idPrefix}-kept`}
              checked={saved}
              onCheckedChange={(v) => setSavedFor(v === true ? keptValues : undefined)}
              className="mt-0.5 bg-card"
            />
            <Label htmlFor={`${idPrefix}-kept`} className="text-[13px] leading-5 font-medium">
              I have saved the {kept[0].label.toLowerCase()} somewhere else
            </Label>
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-3 border-t pt-5">
          <div>{footer}</div>
          <div className="flex gap-2">
            {onCancel && (
              <Button type="button" variant="outline" onClick={onCancel}>
                Cancel
              </Button>
            )}
            <Button type="submit" disabled={form.formState.isSubmitting || needsAck}>
              {form.formState.isSubmitting
                ? "Saving…"
                : (submitLabel ?? (remote ? "Save changes" : "Create remote"))}
            </Button>
          </div>
        </div>
      </form>
    </FormProvider>
  );
}
