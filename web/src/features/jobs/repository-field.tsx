import { Link } from "@tanstack/react-router";

import { FieldShell } from "@/components/app/descriptor-form";
import { RepositoryPicker } from "@/components/app/repository-picker";
import type { Repository } from "@/gen/syncr/v1/restic_pb";

/**
 * RepositoryField is the labelled repository picker of the restic editors.
 * label and help replace "Repository" and its usual explanation (a copy
 * has two: From and To); unavailable refuses some repositories, saying why;
 * disabled keeps the chosen one (help then says why).
 */
export function RepositoryField({
  id,
  repositories,
  value,
  onChange,
  error,
  label = "Repository",
  help = "Jobs on the same repository run one after another.",
  unavailable,
  disabled,
}: {
  id: string;
  repositories: Repository[];
  value: string;
  onChange: (id: string) => void;
  error?: string;
  label?: string;
  help?: React.ReactNode;
  unavailable?: (r: Repository) => string | undefined;
  disabled?: boolean;
}) {
  return (
    <FieldShell
      id={id}
      label={label}
      error={error}
      help={
        repositories.length === 0 ? (
          <>
            You have no repository yet.{" "}
            <Link to="/repositories/new" className="text-primary hover:underline">
              Add a repository
            </Link>{" "}
            first.
          </>
        ) : (
          help
        )
      }
    >
      <RepositoryPicker
        id={id}
        repositories={repositories}
        value={value}
        onChange={onChange}
        invalid={!!error}
        unavailable={unavailable}
        disabled={disabled}
        className="bg-card"
      />
    </FieldShell>
  );
}
