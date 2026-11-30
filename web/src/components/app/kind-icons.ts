import {
  ArrowRightLeft,
  Archive,
  CalendarClock,
  Copy,
  Eraser,
  FolderSync,
  LockOpen,
  Scissors,
  ShieldCheck,
  Sparkles,
  Tags,
  Wrench,
  type LucideIcon,
} from "lucide-react";

/**
 * kindIcons are the icons of the job kinds a user can start or schedule,
 * and of the maintenance kinds the repository and snapshot pages start.
 */
export const kindIcons: Record<string, LucideIcon> = {
  rclone_transfer: ArrowRightLeft,
  rclone_bisync: FolderSync,
  restic_backup: Archive,
  restic_forget: Scissors,
  restic_check: ShieldCheck,
  restic_prune: Sparkles,
  restic_unlock: LockOpen,
  restic_repair_index: Wrench,
  restic_forget_snapshots: Eraser,
  restic_tag: Tags,
  restic_copy: Copy,
};

/** otherKindIcon stands for a kind without an icon of its own. */
export const otherKindIcon: LucideIcon = CalendarClock;
