#!/usr/bin/env node
// Takes the PR screenshots of the web UI with playwright-core and the
// Chromium build already cached on the host (no download).
//
// Environment:
//   SYNCR_UI_URL            UI base URL (default http://127.0.0.1:5173)
//   SYNCR_SETUP_URL         a fresh controller still in first-run setup, for
//                           01-setup (default: skipped unless SYNCR_UI_MOCK=1)
//   SYNCR_UI_USER           sign-in user (default admin)
//   SYNCR_UI_PASSWORD       sign-in password (default syncr-demo-admin)
//   SYNCR_SCREENSHOT_SET    m6 (default), m5, m4, m3, hooks, bisync, browser,
//                           remote-backup, crypt, remote-types, dashboard,
//                           docs, schedules, maintenance, copy or readme:
//                           which shot list
//   SYNCR_SCREENSHOT_DIR    output directory (default ../docs/screenshots/<set>)
//   SYNCR_SCREENSHOT_ONLY   comma-separated shot names to take (default all)
//   SYNCR_SCREENSHOT_MOBILE 1 to also take 390px-wide shots
//   SYNCR_SCREENSHOT_FULL   1 to capture whole pages instead of the viewport
//   SYNCR_UI_MOCK           1 when the UI runs with VITE_SYNCR_MOCK=1
//   CHROMIUM_PATH           Chromium executable (default: the first cached
//                           ~/.cache/ms-playwright build found, 1217 or 1140;
//                           set it when the host caches another build)
/* global window -- used inside page.addInitScript, which runs in the browser */
import { existsSync } from "node:fs";
import { mkdir } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { chromium } from "playwright-core";

const here = dirname(fileURLToPath(import.meta.url));
const base = (process.env.SYNCR_UI_URL ?? "http://127.0.0.1:5173").replace(/\/$/, "");
const mock = process.env.SYNCR_UI_MOCK === "1";
const setupUrl = (process.env.SYNCR_SETUP_URL ?? (mock ? base : "")).replace(/\/$/, "");
const user = process.env.SYNCR_UI_USER ?? "admin";
const password = process.env.SYNCR_UI_PASSWORD ?? "syncr-demo-admin";
const set = [
  "m3",
  "m4",
  "m5",
  "hooks",
  "bisync",
  "browser",
  "remote-backup",
  "crypt",
  "remote-types",
  "dashboard",
  "docs",
  "schedules",
  "maintenance",
  "copy",
  "readme",
].includes(process.env.SYNCR_SCREENSHOT_SET)
  ? process.env.SYNCR_SCREENSHOT_SET
  : "m6";
const outDir = resolve(
  process.env.SYNCR_SCREENSHOT_DIR ?? join(here, `../../docs/screenshots/${set}`),
);
const only = process.env.SYNCR_SCREENSHOT_ONLY?.split(",").filter(Boolean);
const mobile = process.env.SYNCR_SCREENSHOT_MOBILE === "1";
const fullPage = process.env.SYNCR_SCREENSHOT_FULL === "1";
const cachedChromium = [
  ".cache/ms-playwright/chromium-1217/chrome-linux64/chrome",
  ".cache/ms-playwright/chromium-1140/chrome-linux/chrome",
].map((p) => join(homedir(), p));
const executablePath =
  process.env.CHROMIUM_PATH ?? cachedChromium.find((p) => existsSync(p)) ?? cachedChromium[0];

const wanted = (name) => !only || only.some((o) => name.includes(o));

// newPage opens a page in a new context. storageState (from a signed-in
// context) reuses its session instead of signing in again.
async function newPage(
  browser,
  { width, height, dark = false, init, storageState, timezoneId } = {},
) {
  const context = await browser.newContext({
    viewport: { width: width ?? 1440, height: height ?? 900 },
    timezoneId,
    deviceScaleFactor: 1,
    colorScheme: dark ? "dark" : "light",
    reducedMotion: "reduce",
    storageState,
  });
  await context.addInitScript(
    ({ theme, init }) => {
      try {
        window.localStorage.setItem("syncr-theme", theme);
        for (const [k, v] of Object.entries(init ?? {})) window.localStorage.setItem(k, v);
      } catch {
        // ignore
      }
    },
    { theme: dark ? "dark" : "light", init },
  );
  return context.newPage();
}

async function settle(page, ms = 600) {
  await page.waitForLoadState("networkidle").catch(() => {});
  await page.waitForTimeout(ms);
}

async function shot(page, name, { full = fullPage } = {}) {
  const file = join(outDir, `${name}.png`);
  await page.screenshot({ path: file, fullPage: full });
  // Relative, so the log carries no home directory.
  console.log(`saved ${relative(process.cwd(), file)}`);
}

async function signIn(page) {
  await page.goto(`${base}/login`);
  await page.locator("#username").fill(user);
  await page.locator("#password").fill(password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await page.waitForURL((u) => !u.pathname.startsWith("/login"));
  await settle(page);
}

// openRow opens a list row: by its accessible name (exact), or else the
// first row containing the text.
async function openRow(page, path, text, { exact = false } = {}) {
  await page.goto(`${base}${path}`);
  await settle(page);
  const row = exact
    ? page.getByRole("row", { name: text, exact: true })
    : page.locator("tbody tr", { hasText: text });
  await row.first().click();
  await settle(page);
}

const m3Shots = [
  ["03-jobs", async (p) => (await p.goto(`${base}/jobs`), settle(p))],
  [
    "04-job-live",
    async (p) => {
      await openRow(p, "/jobs", "Running");
      await p.waitForTimeout(4000);
    },
  ],
  ["05-run-job", async (p) => (await p.goto(`${base}/jobs/new`), settle(p))],
  ["06-remotes", async (p) => (await p.goto(`${base}/remotes`), settle(p))],
  [
    "07-remote-form-s3",
    async (p) => {
      await p.goto(`${base}/remotes/new?type=s3`);
      await settle(p);
      await p.getByLabel("Name").first().fill("Wasabi archive");
      await p.getByLabel("Provider").click();
      await p.getByRole("option", { name: "Wasabi" }).click();
      await p.getByLabel("Access key ID").fill("WSB4K2Q9EXAMPLE");
      await p.getByLabel("Region").fill("eu-central-1");
      await p.getByLabel("Endpoint").fill("https://s3.eu-central-1.wasabisys.com");
      await p.getByRole("button", { name: /Advanced options/ }).click();
      await settle(p, 300);
    },
  ],
  ["08-remote-union", async (p) => openRow(p, "/remotes", "Pooled disks", { exact: true })],
  ["09-workers", async (p) => (await p.goto(`${base}/workers`), settle(p))],
  [
    "10-add-worker-active",
    async (p) => {
      await p.goto(`${base}/workers/new`);
      await settle(p);
      await p.getByRole("button", { name: /Generate install command/ }).click();
      await p.getByRole("button", { name: "Copy command" }).first().waitFor();
      await settle(p, 300);
    },
  ],
  [
    "11-add-worker-passive",
    async (p) => (await p.goto(`${base}/workers/new?tab=passive`), settle(p)),
  ],
  ["12-users", async (p) => (await p.goto(`${base}/users`), settle(p))],
  [
    "13-settings-tokens",
    async (p) => {
      await p.goto(`${base}/settings`);
      await settle(p);
      // The dev seed has no API tokens: create one so the list is not empty.
      if (await p.getByText("No API tokens").isVisible()) {
        await p.getByRole("button", { name: "Create token" }).click();
        await p.locator("#tok-name").fill("Home Assistant");
        await p.getByRole("dialog").getByRole("button", { name: "Create token" }).click();
        await p.getByRole("button", { name: "I've copied it" }).click();
        await settle(p);
      }
    },
  ],
];

// scrollTo brings a page section to the top of the viewport.
async function scrollTo(page, locator, offset = 16) {
  await locator.first().evaluate((el, off) => {
    window.scrollTo({ top: el.getBoundingClientRect().top + window.scrollY - off });
  }, offset);
  await page.waitForTimeout(250);
}

// pickTimezone opens the time zone picker and chooses a zone by search.
async function pickTimezone(page, search, zone) {
  await page.locator("#sched-tz").click();
  await page.getByLabel("Search time zones").fill(search);
  await page
    .getByRole("option", { name: new RegExp(zone) })
    .first()
    .click();
}

// The M4 shots. They expect the dev seed of the integration pass (see the
// track D report): schedules "Nightly photos → B2", "Office docs hourly",
// "Weekly archive", "Offsite mirror" and a paused one; contacts "Ops
// Discord", "Admin mail" and "Home Assistant"; worker nas-01 with labels.
const m4Shots = [
  ["01-dashboard", async (p) => (await p.goto(`${base}/?range=7d`), settle(p, 900))],
  ["03-schedules", async (p) => (await p.goto(`${base}/schedules`), settle(p))],
  [
    "04-schedule-new-cron",
    async (p) => {
      await p.goto(`${base}/schedules/new`);
      await settle(p);
      await p.locator("#sched-name").fill("Archive every other month");
      await pickTimezone(p, "berlin", "Berlin");
      await p.locator("#sched-cron").fill("30 2 1 */2 *");
      await settle(p, 900);
    },
  ],
  [
    "05-schedule-new-policies",
    async (p) => {
      await p.goto(`${base}/schedules/new`);
      await settle(p);
      await p.getByRole("radio", { name: "Any worker with a label" }).click();
      await p.locator("#sched-target-label").fill("nas");
      await p.getByRole("radio", { name: "Wait, then run" }).click();
      await scrollTo(p, p.getByRole("heading", { name: "Notifications" }), 300);
      await p.getByRole("combobox", { name: "Notify a contact" }).click();
      await p.getByRole("option", { name: "Ops Discord" }).click();
      await settle(p, 300);
      await scrollTo(p, p.getByRole("heading", { name: "Where it runs" }));
    },
  ],
  [
    "06-timezone-picker",
    async (p) => {
      await p.goto(`${base}/schedules/new`);
      await settle(p);
      await scrollTo(p, p.getByRole("heading", { name: "When" }), 96);
      await p.locator("#sched-tz").click();
      await p.getByLabel("Search time zones").fill("america");
      await settle(p, 300);
    },
  ],
  ["07-schedule-detail", async (p) => openRow(p, "/schedules", "Nightly photos")],
  ["08-notifications", async (p) => (await p.goto(`${base}/notifications`), settle(p))],
  [
    "09-contact-discord",
    async (p) => {
      await p.goto(`${base}/notifications/new?type=discord`);
      await settle(p);
      await p.getByLabel("Name").first().fill("Team Discord");
      await p
        .getByLabel("Webhook URL", { exact: true })
        .fill("https://discord.com/api/webhooks/1290000000000000000/aBcDeFgHiJkLmNoPqRsTuVwXyZ");
      await p.getByRole("button", { name: /Advanced options/ }).click();
      await p.getByRole("checkbox", { name: "Failed" }).click();
      await settle(p, 300);
    },
  ],
  [
    "10-contact-email-test",
    async (p) => {
      await openRow(p, "/notifications", "Admin mail");
      await p.getByRole("button", { name: "Send test" }).click();
      await p.getByText(/Test notification sent|was not delivered/).waitFor({ timeout: 20_000 });
      await settle(p, 300);
      await scrollTo(p, p.getByRole("button", { name: "Send test" }), 360);
    },
  ],
  [
    "11-contact-deliveries",
    async (p) => (await p.goto(`${base}/notifications?tab=deliveries`), settle(p)),
  ],
  [
    "12-worker-labels",
    async (p) => {
      await openRow(p, "/workers", "nas-01");
      await p.getByRole("button", { name: "Edit labels" }).click();
      await p.locator("#worker-labels").fill("media");
      await settle(p, 300);
      await scrollTo(p, p.getByRole("heading", { name: "Labels" }), 260);
    },
  ],
  [
    "13-jobs-scheduled",
    async (p) => {
      await p.goto(`${base}/jobs`);
      await settle(p);
      await p.getByRole("combobox", { name: "Schedule" }).click();
      await p.getByRole("option", { name: "Offsite mirror" }).click();
      await settle(p);
    },
  ],
];

// openSnapshot opens the newest snapshot of a repository in the browser and
// walks into the given folders.
async function openSnapshot(page, repository, folders) {
  await openRow(page, "/repositories", repository, { exact: true });
  await page.getByRole("table", { name: "Snapshots" }).locator("tbody tr").first().click();
  await settle(page);
  for (const f of folders) {
    await page.getByRole("button", { name: f, exact: true }).click();
    await settle(page, 400);
  }
}

// The M5 shots. They expect the dev seed of the integration pass (see the
// track D report): repositories "Photos vault" (on "B2 offsite"), "NAS
// documents" (on "MinIO archive", with a running and a waiting backup),
// "Office laptop" and "Old laptop" (deleting); workers nas-01 (roots /srv
// and /mnt) and office-pc (windows); the fake probes of devseed.Probes.
const m5Shots = [
  ["01-repositories", async (p) => (await p.goto(`${base}/repositories`), settle(p))],
  [
    "02-repository-new",
    async (p) => {
      await p.goto(`${base}/repositories/new`);
      await settle(p);
      await p.getByRole("radio", { name: /^Connect to an existing one/ }).click();
      await p.getByLabel("Name").first().fill("Legacy archive");
      await p.getByRole("combobox", { name: "Remote" }).click();
      await p.getByRole("option", { name: /^MinIO archive/ }).click();
      await p.getByRole("button", { name: /^Browse/ }).click();
      await p.getByRole("dialog").getByRole("button", { name: "restic", exact: true }).click();
      await settle(p, 500);
    },
  ],
  [
    "03-repository-detail",
    async (p) => openRow(p, "/repositories", "Photos vault", { exact: true }),
  ],
  [
    "04-snapshot-browser",
    async (p) => {
      await openSnapshot(p, "Photos vault", ["srv", "photos", "2026"]);
      for (const n of ["01", "02", "03"])
        await p.getByRole("checkbox", { name: `Select ${n}` }).click();
      await settle(p, 300);
    },
  ],
  [
    "05-restore-sheet",
    async (p) => {
      await openSnapshot(p, "Photos vault", ["srv", "photos", "2026"]);
      for (const n of ["01", "02", "03"])
        await p.getByRole("checkbox", { name: `Select ${n}` }).click();
      await p.getByRole("button", { name: /^Restore selected/ }).click();
      await p.getByRole("radiogroup", { name: "If a file already exists" }).waitFor();
      await settle(p, 400);
    },
  ],
  [
    "06-backup-form",
    async (p) => {
      await p.goto(`${base}/jobs/new?kind=restic_backup`);
      await settle(p);
      await p.getByRole("combobox", { name: /^Worker/ }).click();
      await p.getByRole("option", { name: /office-pc/ }).click();
      await p.getByRole("combobox", { name: /^Repository/ }).click();
      await p.getByRole("option", { name: /^Office laptop/ }).click();
      await p.getByLabel("Path to back up 1", { exact: true }).fill("C:\\Users\\ada\\Documents");
      await p.getByRole("button", { name: "Add a path" }).click();
      await p.getByLabel("Path to back up 2", { exact: true }).fill("D:\\Shared\\Projects");
      await p.getByRole("switch", { name: "Use a volume snapshot (VSS)" }).click();
      await settle(p, 300);
      await scrollTo(p, p.getByRole("heading", { name: "Where it runs" }));
    },
  ],
  [
    "07-path-browser-worker",
    async (p) => {
      await openRow(p, "/workers", "nas-01");
      await p.getByRole("button", { name: "Browse files" }).click();
      await p.getByRole("dialog").getByRole("button", { name: "/srv", exact: true }).click();
      await settle(p, 500);
    },
  ],
  [
    "08-schedule-retention",
    async (p) => {
      await p.goto(`${base}/schedules/new?kind=restic_forget`);
      await settle(p);
      await p.getByLabel("Name").first().fill("Weekly retention: documents");
      await p.getByRole("combobox", { name: /^Repository/ }).click();
      await p.getByRole("option", { name: /^NAS documents/ }).click();
      await settle(p, 300);
      await scrollTo(p, p.getByRole("heading", { name: "What kind of job" }));
    },
  ],
  [
    "09-job-backup-detail",
    async (p) => {
      // Succeeded backups only (status 4), newest first.
      await openRow(p, "/jobs?kind=restic_backup&status=4", "Back up /srv/photos");
      await scrollTo(p, p.getByRole("heading", { name: "Backup summary" }), 220);
    },
  ],
  [
    "10-jobs-waiting",
    async (p) => {
      await p.goto(`${base}/jobs`);
      await settle(p);
      await p.getByRole("combobox", { name: "Repository" }).click();
      await p.getByRole("option", { name: "NAS documents" }).click();
      await settle(p);
    },
  ],
  [
    "11-remote-test",
    async (p) => {
      await openRow(p, "/remotes", "B2 offsite", { exact: true });
      await p.getByRole("button", { name: "Test remote" }).click();
      await p.getByText(/The remote answered|The test failed/).waitFor({ timeout: 20_000 });
      await settle(p, 300);
      await scrollTo(p, p.getByRole("button", { name: "Test remote" }), 420);
    },
  ],
  ["12-jobs-restic", async (p) => (await p.goto(`${base}/jobs`), settle(p))],
  [
    "15-repository-delete-dialog",
    async (p) => {
      await openRow(p, "/repositories", "Photos vault", { exact: true });
      await p.getByRole("button", { name: "Delete", exact: true }).click();
      await p.getByRole("checkbox", { name: /Also delete the backup data/ }).click();
      await p.getByLabel(/to confirm/).fill("Photos vault");
      await settle(p, 300);
    },
  ],
  [
    "16-repository-deleting",
    async (p) => {
      await openRow(p, "/repositories", "Old laptop", { exact: true });
      await p.getByText(/Deleting the backup data/).waitFor();
      await settle(p, 500);
    },
  ],
];

// m5 takes the milestone 5 shots: light at 1440×900, then the repository
// page in dark and the snapshot browser at phone width (and every shot at
// 390 px with MOBILE=1).
async function m5(browser) {
  const variants = [{ suffix: "", width: 1440, height: 900 }];
  if (mobile) variants.push({ suffix: "-mobile", width: 390, height: 844 });
  for (const v of variants) {
    const p = await newPage(browser, v);
    await signIn(p);
    for (const [name, go] of m5Shots) {
      if (!wanted(name)) continue;
      await go(p);
      await shot(p, name + v.suffix);
    }
    await p.context().close();
  }
  if (wanted("13-repository-detail-dark")) {
    const p = await newPage(browser, { dark: true });
    await signIn(p);
    await openRow(p, "/repositories", "Photos vault", { exact: true });
    await shot(p, "13-repository-detail-dark");
    await p.context().close();
  }
  if (wanted("14-snapshot-browser-mobile") && !mobile) {
    const p = await newPage(browser, { width: 390, height: 844 });
    await signIn(p);
    await openSnapshot(p, "Photos vault", ["srv", "photos"]);
    // The snapshot's details come first at this width: show the files.
    await scrollTo(p, p.getByRole("button", { name: /^Restore this folder/ }), 72);
    await shot(p, "14-snapshot-browser-mobile");
    await p.context().close();
  }
}

// sftpForm opens a new SFTP remote with its server filled in, so "Fetch
// from server" can run.
async function sftpForm(page) {
  await page.goto(`${base}/remotes/new?type=sftp`);
  await settle(page);
  await page.getByLabel("Name").first().fill("NAS over SSH");
  await page.getByLabel("Host", { exact: true }).fill("nas.example.net");
  await page.getByLabel("User", { exact: true }).fill("backup");
}

// fetchKeys presses "Fetch from server" and waits for the fingerprints.
async function fetchKeys(page) {
  await page.getByRole("button", { name: "Fetch from server" }).click();
  await page.getByText(/The server offered|Could not read the server/).waitFor({ timeout: 20_000 });
  await settle(page, 300);
}

// The M6 shots. They expect the dev seed of the integration pass (see the
// step D report): a transfer that failed by its 6h time limit (source path
// "raw"); the SFTP remotes "Storage box" (no host keys) and "Offsite SSH"
// (with keys); the online, outdated worker attic-nas (linux/amd64); a
// canned sftp_host_keys probe answer.
const m6Shots = [
  [
    "01-time-limit-field",
    async (p) => {
      await p.goto(`${base}/jobs/new`);
      await settle(p);
      await p.getByRole("textbox", { name: /^Stop the job after/ }).fill("6");
      await settle(p, 300);
      await scrollTo(p, p.getByRole("heading", { name: "Options" }));
    },
  ],
  [
    "02-job-failed-time-limit",
    // Failed jobs only (status 5) whose paths mention raw.
    async (p) => openRow(p, "/jobs?status=5&q=raw", "Photos"),
  ],
  [
    "03-sftp-form-unverified",
    async (p) => {
      await sftpForm(p);
      await scrollTo(p, p.locator(`[data-field$="-host_keys"]`), 220);
    },
  ],
  [
    "04-sftp-form-keys-fetched",
    async (p) => {
      await sftpForm(p);
      await fetchKeys(p);
      await scrollTo(p, p.locator(`[data-field$="-host_keys"]`), 96);
    },
  ],
  ["05-remotes-unverified", async (p) => (await p.goto(`${base}/remotes`), settle(p))],
  ["06-workers-outdated", async (p) => (await p.goto(`${base}/workers`), settle(p))],
  [
    "07-worker-upgrade",
    async (p) => {
      await openRow(p, "/workers", "attic-nas");
      await p.getByRole("button", { name: "Copy command" }).first().waitFor();
      await settle(p, 300);
    },
  ],
];

// m6 takes the milestone 6 shots: light at 1440×900, then the upgrade card
// in dark and the fetched host keys at phone width (and every shot at
// 390 px with MOBILE=1).
async function m6(browser) {
  const variants = [{ suffix: "", width: 1440, height: 900 }];
  if (mobile) variants.push({ suffix: "-mobile", width: 390, height: 844 });
  for (const v of variants) {
    const p = await newPage(browser, v);
    await signIn(p);
    for (const [name, go] of m6Shots) {
      if (!wanted(name)) continue;
      await go(p);
      await shot(p, name + v.suffix);
    }
    await p.context().close();
  }
  if (wanted("08-worker-upgrade-dark")) {
    const p = await newPage(browser, { dark: true });
    await signIn(p);
    await openRow(p, "/workers", "attic-nas");
    await p.getByRole("button", { name: "Copy command" }).first().waitFor();
    await settle(p, 300);
    await shot(p, "08-worker-upgrade-dark");
    await p.context().close();
  }
  if (wanted("09-sftp-keys-mobile") && !mobile) {
    const p = await newPage(browser, { width: 390, height: 844 });
    await signIn(p);
    await sftpForm(p);
    await fetchKeys(p);
    // Below the 56 px header: the panel's title, then its keys and button.
    await scrollTo(p, p.getByText(/The server offered/), 72);
    await shot(p, "09-sftp-keys-mobile");
    await p.context().close();
  }
}

// pickHook adds a hook to one of the four lists of a job form.
async function pickHook(page, list, hook) {
  await page.getByRole("combobox", { name: `Add a hook: ${list}` }).click();
  await page.getByRole("option", { name: new RegExp(`^${hook}`) }).click();
}

// hooksBackupForm fills the backup form for the documents on nas-01, up to
// its hooks.
async function hooksBackupForm(page) {
  await page.goto(`${base}/jobs/new?kind=restic_backup`);
  await settle(page);
  await page.getByRole("combobox", { name: /^Worker/ }).click();
  await page.getByRole("option", { name: /nas-01/ }).click();
  await page.getByRole("combobox", { name: /^Repository/ }).click();
  await page.getByRole("option", { name: /^NAS documents/ }).click();
  await page.getByLabel("Path to back up 1", { exact: true }).fill("/srv/docs");
  await pickHook(page, "before the job", "stop-paperless");
  await pickHook(page, "before the job", "dump-paperless-db");
  await pickHook(page, "after success", "ping-healthcheck");
  await pickHook(page, "always, at the end", "start-paperless");
  await settle(page, 300);
}

// openHookedBackup opens a finished backup of the NAS documents with the
// given status (4 succeeded, 5 failed) and brings its hooks into view. The
// status is quoted as the app writes it: the router reads a bare number as
// a number, and the list drops a status that is not a string.
async function openHookedBackup(page, status) {
  await openRow(page, `/jobs?kind=restic_backup&status=%22${status}%22`, "Back up /srv/docs");
  await page.getByRole("heading", { name: "Hooks" }).waitFor();
  await scrollTo(page, page.getByRole("heading", { name: "Hooks" }), 96);
}

// The hooks shots. They expect the dev seed: nas-01 defines four hooks,
// the backups of the NAS documents ran them, and one of those failed
// because its last hook timed out.
const hooksShots = [
  [
    "01-job-form-hooks",
    async (p) => {
      await hooksBackupForm(p);
      await scrollTo(p, p.getByRole("heading", { name: "Hooks" }), 96);
    },
  ],
  [
    "02-job-form-hook-choices",
    async (p) => {
      await hooksBackupForm(p);
      await scrollTo(p, p.getByRole("heading", { name: "Hooks" }), 96);
      await p.getByRole("combobox", { name: "Add a hook: after failure" }).click();
      await settle(p, 300);
    },
  ],
  ["03-job-hook-failed", async (p) => openHookedBackup(p, 5)],
  ["04-job-hooks-succeeded", async (p) => openHookedBackup(p, 4)],
  [
    "05-worker-hooks",
    async (p) => {
      await openRow(p, "/workers", "nas-01");
      await scrollTo(p, p.getByRole("heading", { name: "Hooks" }), 96);
    },
  ],
];

// hooks takes the hooks shots: light at 1440×900, then the failed job in
// dark and the form's hooks at phone width (and every shot at 390 px with
// MOBILE=1).
async function hooks(browser) {
  const variants = [{ suffix: "", width: 1440, height: 900 }];
  if (mobile) variants.push({ suffix: "-mobile", width: 390, height: 844 });
  for (const v of variants) {
    const p = await newPage(browser, v);
    await signIn(p);
    for (const [name, go] of hooksShots) {
      if (!wanted(name)) continue;
      await go(p);
      await shot(p, name + v.suffix);
      // Close a list a shot left open before the next page.
      await p.keyboard.press("Escape");
    }
    await p.context().close();
  }
  if (wanted("06-job-hook-failed-dark")) {
    const p = await newPage(browser, { dark: true });
    await signIn(p);
    await openHookedBackup(p, 5);
    await shot(p, "06-job-hook-failed-dark");
    await p.context().close();
  }
  if (wanted("07-job-form-hooks-mobile") && !mobile) {
    const p = await newPage(browser, { width: 390, height: 844 });
    await signIn(p);
    await hooksBackupForm(p);
    await scrollTo(p, p.getByRole("heading", { name: "Hooks" }), 72);
    await shot(p, "07-job-form-hooks-mobile");
    await p.context().close();
  }
}

// bisyncJob opens the newest two-way sync job of the signed-in user that
// matches want: "conflicts" (a run that kept conflicting versions) or an
// error code name such as "RESYNC_REQUIRED". It asks the controller's API
// (same origin), so it needs a real controller, not the in-browser mock.
async function bisyncJob(page, want) {
  await page.goto(`${base}/jobs`);
  await settle(page);
  const id = await page.evaluate(async (want) => {
    const res = await fetch("/syncr.v1.JobService/ListJobs", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Syncr-CSRF": "1" },
      body: JSON.stringify({ kinds: ["rclone_bisync"], pageSize: 100 }),
    });
    if (!res.ok) throw new Error(`ListJobs: HTTP ${res.status}`);
    const { jobs = [] } = await res.json();
    const job = jobs.find((j) =>
      want === "conflicts"
        ? Number(j.output?.rcloneBisync?.conflicts ?? 0) > 0
        : j.error?.code === `JOB_ERROR_CODE_${want}`,
    );
    return job?.id;
  }, want);
  if (!id) throw new Error(`no two-way sync job with ${want}`);
  await page.goto(`${base}/jobs/${id}`);
  await settle(page);
}

// bisyncForm opens "Run a job" on the Two-way sync kind for nas-01 and,
// with filled, fills the dev seed's pair: /srv/shared and Cloudflare R2's
// shared folder, with filters, a lower delete limit and check access.
async function bisyncForm(page, filled) {
  await page.goto(`${base}/jobs/new?kind=rclone_bisync`);
  await settle(page);
  await page.getByRole("combobox", { name: /^Worker/ }).click();
  await page.getByRole("option", { name: /nas-01/ }).click();
  if (!filled) return;
  await page.locator("#run-a-path").fill("/srv/shared");
  await page.locator("#run-b-remote").click();
  await page.getByRole("option", { name: /^Cloudflare R2/ }).click();
  await page.locator("#run-b-path").fill("shared");
  await page.locator("#run-bisync-max-delete").fill("30");
  await page.getByRole("switch", { name: "Check access" }).click();
  for (const [i, pattern] of ["*.tmp", ".~lock.*#"].entries()) {
    await page.getByRole("button", { name: "Add filter" }).click();
    await page.getByLabel(`Filter ${i + 1} pattern`).fill(pattern);
  }
  await settle(page, 300);
}

// The two-way sync shots. They expect the dev seed
// (internal/devseed/bisync_data.go): the schedule "Shared folder ⇄ R2" on
// nas-01 between /srv/shared and the remote "Cloudflare R2", with a run
// that kept two conflicts, runs that failed with RESYNC_REQUIRED,
// SIDE_UNAVAILABLE and (the newest) SAFETY_ABORT, and the newest
// RESYNC_REQUIRED: the first run of a new pair on backup-host whose folder
// is empty. The recovery actions show only on a pair's newest run, so 05
// and 06 open those.
const bisyncShots = [
  [
    "01-editor",
    async (p) => {
      await bisyncForm(p, false);
      await scrollTo(p, p.getByRole("heading", { name: "What kind of job" }));
    },
  ],
  [
    "02-editor-folders",
    async (p) => {
      await bisyncForm(p, true);
      await scrollTo(p, p.getByRole("heading", { name: "Folders" }));
    },
  ],
  [
    "03-editor-options",
    async (p) => {
      await bisyncForm(p, true);
      await scrollTo(p, p.getByRole("heading", { name: "Safety" }));
    },
  ],
  // The top of the page holds the folders, the warning and the result.
  ["04-job-conflicts", async (p) => bisyncJob(p, "conflicts")],
  [
    "05-job-resync-dialog",
    async (p) => {
      await bisyncJob(p, "RESYNC_REQUIRED");
      await p.getByRole("button", { name: "Resync now" }).click();
      await p.getByRole("alertdialog").waitFor();
      await settle(p, 300);
    },
  ],
  [
    "06-job-safety-abort-dialog",
    async (p) => {
      await bisyncJob(p, "SAFETY_ABORT");
      await p.getByRole("button", { name: "Run once anyway" }).click();
      await p.getByRole("alertdialog").waitFor();
      await settle(p, 300);
    },
  ],
  ["07-job-side-unavailable", async (p) => bisyncJob(p, "SIDE_UNAVAILABLE")],
  [
    "08-schedule",
    async (p) => {
      await openRow(p, "/schedules", "Shared folder ⇄ R2");
      await p.getByText(/^Last run: /).waitFor();
      await settle(p, 300);
    },
  ],
  [
    "09-schedule-runs",
    async (p) => {
      await openRow(p, "/schedules", "Shared folder ⇄ R2");
      await scrollTo(p, p.getByRole("heading", { name: "Run history" }), 96);
    },
  ],
  [
    "10-schedule-form-target",
    async (p) => {
      await p.goto(`${base}/schedules/new?kind=rclone_bisync`);
      await settle(p);
      await p.locator("#sched-name").fill("Shared folder ⇄ R2 (laptop)");
      await scrollTo(p, p.getByRole("heading", { name: "Where it runs" }), 96);
    },
  ],
];

// bisync takes the two-way sync shots, light at 1440×900 (and every shot
// at 390 px with MOBILE=1).
async function bisync(browser) {
  const variants = [{ suffix: "", width: 1440, height: 900 }];
  if (mobile) variants.push({ suffix: "-mobile", width: 390, height: 844 });
  for (const v of variants) {
    const p = await newPage(browser, v);
    await signIn(p);
    for (const [name, go] of bisyncShots) {
      if (!wanted(name)) continue;
      await go(p);
      await shot(p, name + v.suffix);
      // Close a dialog a shot left open before the next page.
      await p.keyboard.press("Escape");
    }
    await p.context().close();
  }
}

// api calls a Connect method of the controller with the page's session
// (same origin), so it needs a real controller, not the in-browser mock.
async function api(page, method, body = {}) {
  return page.evaluate(
    async ({ method, body }) => {
      const res = await fetch(`/syncr.v1.${method}`, {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Syncr-CSRF": "1" },
        body: JSON.stringify(body),
      });
      if (!res.ok) throw new Error(`${method}: HTTP ${res.status}`);
      return res.json();
    },
    { method, body },
  );
}

// seedIds returns the dev seed's worker, remote and repository IDs by name
// (they change with every start).
async function seedIds(page) {
  if (!page.url().startsWith(base)) await page.goto(`${base}/`);
  const byName = (list = []) => Object.fromEntries(list.map((x) => [x.name, x.id]));
  const [w, r, rp] = await Promise.all([
    api(page, "WorkerAdminService/ListWorkers"),
    api(page, "RemoteService/ListRemotes"),
    api(page, "ResticService/ListRepositories"),
  ]);
  return {
    workers: byName(w.workers),
    remotes: byName(r.remotes),
    repos: byName(rp.repositories),
  };
}

// newestSnapshot lists a repository's snapshots again (the seed starts
// with an out-of-date list) and returns the newest one's ID.
async function newestSnapshot(page, repoId) {
  const { snapshots = [] } = await api(page, "ResticService/ListSnapshots", {
    repositoryId: repoId,
    refresh: true,
  });
  const newest = snapshots.reduce((a, b) => (Date.parse(b.time) > Date.parse(a.time) ? b : a));
  return newest.id;
}

// open goes to a page of the UI and waits for it to settle.
async function open(page, path, ms) {
  await page.goto(`${base}${path}`);
  await settle(page, ms);
}

// workerFiles opens nas-01's folder, measures it with "Calculate sizes"
// and selects the named rows.
async function workerFiles(page, path, { measure = false, select = [] } = {}) {
  const { workers } = await seedIds(page);
  await open(page, `/workers/${workers["nas-01"]}/files?path=${encodeURIComponent(path)}`);
  if (measure) {
    await page.getByRole("button", { name: "Calculate sizes" }).click();
    await page.getByRole("button", { name: "Measure again" }).waitFor();
    await settle(page, 400);
  }
  for (const name of select) await page.getByRole("checkbox", { name: `Select ${name}` }).click();
  await settle(page, 300);
}

// transferSheet selects two items of nas-01's /srv/docs and fills the copy
// or move sheet: into B2 offsite's inbox/from-nas, replacing older files.
async function transferSheet(page) {
  await workerFiles(page, "/srv/docs", { select: ["contracts", "budget.xlsx"] });
  await page.getByRole("button", { name: "Copy or move…" }).first().click();
  await page.locator("#transfer-dest-where").click();
  await page.getByRole("option", { name: /^B2 offsite/ }).click();
  await page.locator("#transfer-dest-path").fill("inbox/from-nas");
  await page.getByRole("radio", { name: /^Replace older files/ }).click();
  // Choosing an option scrolled the sheet: show it from the top.
  await page.getByRole("dialog").evaluate((d) => {
    for (const el of [d, ...d.querySelectorAll("*")]) el.scrollTop = 0;
  });
  await settle(page, 300);
}

// snapshotPage opens Photos vault's newest snapshot at path.
async function snapshotPage(page, path) {
  const { repos } = await seedIds(page);
  const repo = repos["Photos vault"];
  const snap = await newestSnapshot(page, repo);
  await open(page, `/repositories/${repo}/snapshots/${snap}?path=${encodeURIComponent(path)}`);
  return repo;
}

// rowMenu opens the row menu (⋯) of a file table row.
async function rowMenu(page, name) {
  await page.getByRole("button", { name: `Actions for ${name}` }).click();
  await page.getByRole("menu").waitFor();
  await settle(page, 200);
}

// The file browser shots (milestone 7). They expect the dev seed
// (internal/devseed: scans.go and probes.go): nas-01 with /srv (one
// unreadable entry) and /mnt (a walk that stops early), B2 offsite with
// usage, Photos vault whose snapshots differ (albums.json changes every few
// snapshots; the newest two differ by added, removed, changed and
// type-changed entries).
const browserShots = [
  [
    "01-worker-files",
    async (p) => workerFiles(p, "/srv", { measure: true, select: ["photos", "docs"] }),
  ],
  ["02-worker-sizes-partial", async (p) => workerFiles(p, "/mnt", { measure: true })],
  [
    "03-remote-usage",
    async (p) => {
      const { remotes } = await seedIds(p);
      await open(p, `/remotes/${remotes["B2 offsite"]}/files`);
      await p.getByRole("button", { name: "Calculate sizes" }).click();
      await p.getByRole("button", { name: "Measure again" }).waitFor();
      await settle(p, 400);
    },
  ],
  ["04-transfer-sheet", async (p) => transferSheet(p)],
  [
    "05-move-confirm",
    async (p) => {
      await transferSheet(p);
      await p.getByRole("radio", { name: /^Move/ }).click();
      await p.getByRole("dialog").getByRole("button", { name: /^Move/ }).last().click();
      await p.getByRole("alertdialog").waitFor();
      await settle(p, 300);
    },
  ],
  [
    "06-job-draft",
    async (p) => {
      await workerFiles(p, "/srv/docs", { select: ["contracts", "taxes"] });
      await p.getByRole("button", { name: "New job" }).click();
      await p.getByRole("menuitem", { name: "Back up with restic…", exact: true }).click();
      await p.waitForURL((u) => u.pathname === "/jobs/new");
      await settle(p);
    },
  ],
  [
    "07-snapshot-browser",
    async (p) => {
      await snapshotPage(p, "/srv/photos/2026");
      await p.getByRole("checkbox", { name: "Select 01" }).click();
      await p.getByRole("checkbox", { name: "Select 02" }).click();
      await rowMenu(p, "albums.json");
    },
  ],
  [
    "08-restore-original",
    async (p) => {
      await snapshotPage(p, "/srv/photos");
      await rowMenu(p, "2026");
      await p.getByRole("menuitem", { name: "Restore to original location…" }).click();
      await p.getByRole("dialog").waitFor();
      await settle(p, 400);
    },
  ],
  [
    "09-snapshot-sizes",
    async (p) => {
      await snapshotPage(p, "/srv/photos");
      await p.getByRole("button", { name: "Calculate sizes" }).click();
      await p.getByRole("button", { name: "Measure again" }).waitFor();
      await settle(p, 400);
    },
  ],
  [
    "10-search-versions",
    async (p) => {
      const { repos } = await seedIds(p);
      // An address alone fills the form: the search runs on its button.
      await open(p, `/repositories/${repos["Photos vault"]}/search?q=albums.json`);
      await p.getByRole("button", { name: "Search", exact: true }).click();
      await p.getByRole("region", { name: "Search results" }).waitFor();
      await settle(p, 900);
      await p
        .getByRole("button", { name: /albums\.json/ })
        .first()
        .click();
      await settle(p, 400);
    },
  ],
  [
    "11-file-versions",
    async (p) => {
      await snapshotPage(p, "/srv/photos/2026");
      await rowMenu(p, "albums.json");
      await p.getByRole("menuitem", { name: "Show versions" }).click();
      await p.getByRole("dialog").waitFor();
      await settle(p, 900);
    },
  ],
  [
    "12-compare",
    async (p) => {
      const { repos } = await seedIds(p);
      const repo = repos["Photos vault"];
      await newestSnapshot(p, repo);
      await open(p, `/repositories/${repo}`);
      await p
        .getByRole("link", { name: /^Compare .* with previous$/ })
        .first()
        .click();
      await p.waitForURL((u) => u.pathname.endsWith("/compare"));
      await settle(p, 900);
    },
  ],
  [
    "13-snapshot-list",
    async (p) => {
      const { repos } = await seedIds(p);
      const repo = repos["NAS documents"];
      await newestSnapshot(p, repo);
      await open(p, `/repositories/${repo}`);
      await p.getByLabel("Group by host and paths").click();
      await scrollTo(p, p.getByRole("tab", { name: "Snapshots" }), 24);
      await p.mouse.move(0, 0);
      await settle(p, 300);
    },
  ],
];

// browserSet takes the file browser shots: light at 1440×900, the compare
// page in dark, and the worker's files with the selection at phone width
// (and every shot at 390 px with MOBILE=1).
async function browserSet(browser) {
  const variants = [{ suffix: "", width: 1440, height: 900 }];
  if (mobile) variants.push({ suffix: "-mobile", width: 390, height: 844 });
  for (const v of variants) {
    const p = await newPage(browser, v);
    await signIn(p);
    for (const [name, go] of browserShots) {
      if (!wanted(name)) continue;
      await go(p);
      await shot(p, name + v.suffix);
      // Close a menu, sheet or dialog a shot left open before the next page.
      await p.keyboard.press("Escape");
    }
    await p.context().close();
  }
  const shots = Object.fromEntries(browserShots);
  const phone = { width: 390, height: 844 };
  const extra = [
    ["14-compare-dark", { dark: true }, shots["12-compare"]],
    ["15-worker-files-mobile", phone, shots["01-worker-files"]],
    [
      "16-selection-mobile",
      phone,
      async (p) => {
        await shots["01-worker-files"](p);
        await p.getByRole("button", { name: "Show selection" }).click();
        await p.getByRole("dialog").waitFor();
        await settle(p, 400);
      },
    ],
  ].filter(([name]) => wanted(name) && !(mobile && name.endsWith("-mobile")));
  for (const [name, opts, go] of extra) {
    const p = await newPage(browser, opts);
    await signIn(p);
    await go(p);
    await shot(p, name);
    await p.context().close();
  }
}

// pick chooses an option of a labelled select.
async function pick(page, label, option) {
  await page.getByRole("combobox", { name: label }).click();
  await page.getByRole("option", { name: option }).first().click();
  await settle(page, 200);
}

// remoteEditor opens Run a job on a backup of a folder of a remote, with
// the worker, repository, remote and folder given (each optional).
async function remoteEditor(page, { worker, repo, remote, folder } = {}) {
  await open(page, "/jobs/new?kind=restic_backup");
  if (worker) await pick(page, /^Worker/, new RegExp(`^${worker}`));
  await page.getByRole("radio", { name: /^A folder on a remote/ }).click();
  if (repo) await pick(page, /^Repository/, new RegExp(`^${repo}`));
  if (remote) await pick(page, /^Remote/, new RegExp(`^${remote}`));
  if (folder) await page.getByRole("textbox", { name: /^Folder/ }).fill(folder);
  await settle(page, 300);
}

// remoteJob opens the newest backup of a remote whose title matches title
// and, with want, whose error code (a name such as "SOURCE_EMPTY") or
// status ("JOB_STATUS_SUCCEEDED") matches. It asks the controller's API.
async function remoteJob(page, title, want) {
  if (!page.url().startsWith(base)) await page.goto(`${base}/`);
  const { jobs = [] } = await api(page, "JobService/ListJobs", {
    kinds: ["restic_backup"],
    pageSize: 200,
  });
  const job = jobs.find(
    (j) =>
      title.test(j.title ?? "") &&
      (!want || j.status === want || j.error?.code === `JOB_ERROR_CODE_${want}`),
  );
  if (!job) throw new Error(`no backup of a remote matching ${title} ${want ?? ""}`);
  await open(page, `/jobs/${job.id}`, 900);
}

// cloudSchedule returns the dev seed's nightly backup of Nextcloud.
async function cloudSchedule(page) {
  if (!page.url().startsWith(base)) await page.goto(`${base}/`);
  const { schedules = [] } = await api(page, "ScheduleService/ListSchedules", { pageSize: 200 });
  const sc = schedules.find((x) => x.name === "Nightly Nextcloud photos backup");
  if (!sc) throw new Error("no schedule Nightly Nextcloud photos backup");
  return sc.id;
}

// cloudSnapshot opens the newest snapshot of the repository Nextcloud
// photos at path.
async function cloudSnapshot(page, path = "") {
  const { repos } = await seedIds(page);
  const repo = repos["Nextcloud photos"];
  const snap = await newestSnapshot(page, repo);
  await open(page, `/repositories/${repo}/snapshots/${snap}?path=${encodeURIComponent(path)}`);
}

// The backups of a remote (v2.2). They expect the dev seed
// (internal/devseed/remote_backup_data.go and probes.go): nas-01 can mirror
// and mount, backup-host only mirror (/dev/fuse is missing), office-pc
// neither; the repository Nextcloud photos on MinIO archive with tagged
// snapshots of Nextcloud/Photos; the schedule Nightly Nextcloud photos
// backup (one night failed source_empty); by hand a mount of Storage
// box/Scans, an allowed empty Nextcloud/Inbox and a mount refused on
// backup-host.
const remoteBackupShots = [
  [
    "01-editor-remote-source",
    async (p) => {
      await remoteEditor(p, {
        worker: "nas-01",
        repo: "Nextcloud photos",
        remote: "Nextcloud",
        folder: "Photos",
      });
      await scrollTo(p, p.getByRole("radio", { name: /^A folder on a remote/ }), 140);
    },
  ],
  [
    "02-editor-mount-refused",
    async (p) => {
      await remoteEditor(p, {
        worker: "backup-host",
        repo: "Nextcloud photos",
        remote: "Nextcloud",
      });
      await scrollTo(p, p.getByText("How the worker reads it"), 24);
    },
  ],
  [
    "03-editor-worker-picker",
    async (p) => {
      await remoteEditor(p, { worker: "nas-01", remote: "Nextcloud" });
      await p.getByRole("radio", { name: /^Mount/ }).click();
      await p.evaluate(() => window.scrollTo({ top: 0 }));
      await p.getByRole("combobox", { name: /^Worker/ }).click();
      await p.getByRole("listbox").waitFor();
      await settle(p, 300);
    },
  ],
  [
    "04-editor-remote-picker",
    async (p) => {
      await remoteEditor(p, { worker: "nas-01" });
      await scrollTo(p, p.getByRole("radio", { name: /^A folder on a remote/ }), 140);
      await p.getByRole("combobox", { name: /^Remote/ }).click();
      await p.getByRole("listbox").waitFor();
      await settle(p, 300);
    },
  ],
  [
    "05-editor-folder-browser",
    async (p) => {
      await remoteEditor(p, { worker: "nas-01", remote: "Nextcloud" });
      await p.getByRole("button", { name: "Browse" }).first().click();
      await p.getByRole("dialog").waitFor();
      await settle(p, 900);
    },
  ],
  [
    "06-editor-overlap",
    async (p) => {
      await remoteEditor(p, {
        worker: "nas-01",
        repo: "Nextcloud photos",
        remote: "MinIO archive",
        folder: "restic",
      });
      await p.getByRole("button", { name: "Run job" }).click();
      await p
        .getByText(/a backup cannot read its own repository/)
        .first()
        .waitFor();
      await scrollTo(p, p.getByRole("textbox", { name: /^Folder/ }), 160);
    },
  ],
  [
    "07-editor-options",
    async (p) => {
      await remoteEditor(p, {
        worker: "nas-01",
        repo: "Nextcloud photos",
        remote: "Nextcloud",
        folder: "Photos",
      });
      for (const [i, pattern] of [".thumbnails/**", "*.tmp"].entries()) {
        await p.getByRole("button", { name: "Add filter" }).click();
        await p.getByLabel(`Filter ${i + 1} pattern`).fill(pattern);
      }
      await p.getByLabel(/^Tags/).fill("phone,");
      await p.getByRole("button", { name: "Advanced" }).click();
      await settle(p, 300);
      await scrollTo(p, p.getByText("How the worker reads it"), 24);
    },
  ],
  [
    "08-schedule-edit",
    async (p) => {
      const id = await cloudSchedule(p);
      await open(p, `/schedules/${id}/edit`, 900);
      await scrollTo(p, p.getByText("Where it runs").first(), 24);
    },
  ],
  [
    "09-schedule-detail",
    async (p) => {
      const id = await cloudSchedule(p);
      await open(p, `/schedules/${id}`, 900);
    },
  ],
  [
    "10-job-mirror-run",
    async (p) => {
      await remoteJob(p, /^Back up Nextcloud\/Photos \(mirror\)/, "JOB_STATUS_SUCCEEDED");
      // The stat cards (the backup phase's average), then the summary.
      await scrollTo(p, p.getByText("Backup average").first(), 40);
    },
  ],
  [
    "11-job-throughput-phases",
    async (p) => {
      await remoteJob(p, /^Back up Nextcloud\/Photos \(mirror\)/, "JOB_STATUS_SUCCEEDED");
      await scrollTo(p, p.getByRole("img", { name: /Throughput and bytes/ }), 160);
    },
  ],
  [
    "12-job-no-snapshot",
    async (p) => remoteJob(p, /^Back up Nextcloud\/Inbox \(mirror\)/, "JOB_STATUS_SUCCEEDED"),
  ],
  [
    "13-job-source-empty",
    async (p) => remoteJob(p, /^Back up Nextcloud\/Photos \(mirror\)/, "SOURCE_EMPTY"),
  ],
  [
    "14-job-mount-refused",
    async (p) => remoteJob(p, /^Back up Storage box\/Scans \(mount\)/, "TOOL_UNAVAILABLE"),
  ],
  [
    "15-snapshots",
    async (p) => {
      const { repos } = await seedIds(p);
      const repo = repos["Nextcloud photos"];
      await newestSnapshot(p, repo);
      await open(p, `/repositories/${repo}`, 900);
      await scrollTo(p, p.getByRole("tab", { name: "Snapshots" }), 24);
    },
  ],
  [
    "16-snapshot-browser",
    async (p) => {
      await cloudSnapshot(p);
      await rowMenu(p, "README.txt");
    },
  ],
  [
    "17-restore-sheet",
    async (p) => {
      await cloudSnapshot(p);
      await rowMenu(p, "2026");
      await p
        .getByRole("menuitem", { name: /^Restore/ })
        .first()
        .click();
      await p.getByRole("dialog").waitFor();
      await settle(p, 400);
    },
  ],
  ["18-workers", async (p) => open(p, "/workers", 900)],
  [
    "19-worker-detail",
    async (p) => {
      const { workers } = await seedIds(p);
      await open(p, `/workers/${workers["office-pc"]}`, 900);
    },
  ],
  [
    "20-remote-browser-menu",
    async (p) => {
      const { remotes } = await seedIds(p);
      await open(p, `/remotes/${remotes["Nextcloud"]}/files?path=Photos`, 900);
      await p.getByRole("button", { name: /New job/ }).click();
      await p.getByRole("menu").waitFor();
      await settle(p, 300);
    },
  ],
  [
    "21-remote-browser-draft",
    async (p) => {
      const { remotes } = await seedIds(p);
      await open(p, `/remotes/${remotes["Nextcloud"]}/files?path=Photos`, 900);
      await p.getByRole("button", { name: /New job/ }).click();
      await p.getByRole("menuitem", { name: "Back up this folder…", exact: true }).click();
      await p.waitForURL((u) => u.pathname === "/jobs/new");
      await settle(p, 600);
      await scrollTo(p, p.getByRole("radio", { name: /^A folder on a remote/ }), 140);
    },
  ],
];

// remoteBackupSet takes the backups of a remote shots: light at 1440×900,
// then the editor and a snapshot dark at phone width, a mirror run's job
// page dark, and a worker's page at phone width (and every shot at 390 px
// with MOBILE=1).
async function remoteBackupSet(browser) {
  const variants = [{ suffix: "", width: 1440, height: 900 }];
  if (mobile) variants.push({ suffix: "-mobile", width: 390, height: 844 });
  for (const v of variants) {
    const p = await newPage(browser, v);
    await signIn(p);
    for (const [name, go] of remoteBackupShots) {
      if (!wanted(name)) continue;
      await go(p);
      await shot(p, name + v.suffix);
      // Close a menu, picker or dialog a shot left open before the next page.
      await p.keyboard.press("Escape");
      await p.keyboard.press("Escape");
    }
    await p.context().close();
  }
  const shots = Object.fromEntries(remoteBackupShots);
  const phoneDark = { width: 390, height: 844, dark: true };
  const extra = [
    ["22-editor-dark-mobile", phoneDark, shots["07-editor-options"]],
    // The tables put the new columns off screen at 390 px: the snapshot
    // browser and a worker's page show them.
    ["23-snapshot-browser-dark-mobile", phoneDark, async (p) => cloudSnapshot(p)],
    ["24-job-mirror-run-dark", { dark: true }, shots["11-job-throughput-phases"]],
    [
      "25-worker-detail-mobile",
      { width: 390, height: 844 },
      async (p) => {
        const { workers } = await seedIds(p);
        await open(p, `/workers/${workers["backup-host"]}`, 900);
        await scrollTo(p, p.getByText("Remote backups").first(), 120);
      },
    ],
  ].filter(([name]) => wanted(name) && !(mobile && name.endsWith("-mobile")));
  for (const [name, opts, go] of extra) {
    const p = await newPage(browser, opts);
    await signIn(p);
    await go(p);
    await shot(p, name);
    await p.context().close();
  }
}

// The encrypted remote shots. They expect the dev seed
// (internal/devseed/crypt_data.go): the crypt remote "Vault" stores its
// data in "B2 offsite" / vault, which also holds the repository "Photos
// vault"; nas-01 can run encrypted remotes.

// cryptForm opens the new-remote form of an encrypted remote, stored in
// MinIO archive / encrypted, with a generated password (the acknowledgement
// left unticked, so Create is still disabled).
async function cryptForm(page) {
  await open(page, "/remotes/new?type=crypt");
  await page.getByLabel("Name").first().fill("Offsite vault");
  await pick(page, "Remote", /^MinIO archive/);
  await page.getByLabel("Folder", { exact: true }).fill("encrypted");
  await page.getByRole("button", { name: "Generate" }).first().click();
  // Move the pointer and focus off the button, so it shows at rest.
  await page.mouse.move(0, 0);
  await page.getByLabel("Name").first().focus();
  await page.getByLabel("Name").first().blur();
  await settle(page, 300);
}

// cryptEdit opens Vault's edit page with its advanced options open.
async function cryptEdit(page) {
  const { remotes } = await seedIds(page);
  await open(page, `/remotes/${remotes["Vault"]}`, 900);
  await page.getByRole("button", { name: /Advanced options/ }).click();
  // Back to the top, so a whole-page shot has the phone's top bar there.
  await page.evaluate(() => window.scrollTo({ top: 0 }));
  await settle(page, 300);
}

// cryptTransfer opens Run a job on a copy from nas-01's /srv/docs into
// Vault / documents. With checksum, Checksum is chosen first (towards
// MinIO archive), so switching to Vault shows the error.
async function cryptTransfer(page, { checksum = false } = {}) {
  await open(page, "/jobs/new");
  await pick(page, /^Worker/, /^nas-01/);
  await page.locator("#run-src-path").fill("/srv/docs");
  if (checksum) {
    await page.locator("#run-dst-remote").click();
    await page.getByRole("option", { name: /^MinIO archive/ }).click();
    await pick(page, "Decide what changed by", /Checksum/);
  }
  await page.locator("#run-dst-remote").click();
  await page.getByRole("option", { name: /^Vault/ }).click();
  await page.locator("#run-dst-path").fill("documents");
  await page.locator("#run-dst-path").blur();
  await settle(page, 300);
  await scrollTo(page, page.getByText("What", { exact: true }), 24);
}

// Each shot: [name, page options, go, whole page]. The forms at 1440 px
// get a taller window instead of a whole-page shot, which would cut the
// sidebar off at the window's height.
const tall = { height: 1100 };
const cryptShots = [
  ["01-new-remote", tall, cryptForm],
  ["02-new-remote-dark", { ...tall, dark: true }, cryptForm],
  ["03-new-remote-mobile", { width: 390, height: 844 }, cryptForm, true],
  ["04-edit-remote", tall, cryptEdit],
  ["05-edit-remote-dark-mobile", { width: 390, height: 844, dark: true }, cryptEdit, true],
  ["06-remotes", {}, async (p) => open(p, "/remotes", 900)],
  [
    "07-delete-refused",
    {},
    async (p) => {
      const { remotes } = await seedIds(p);
      await open(p, `/remotes/${remotes["B2 offsite"]}`, 900);
      await p.getByRole("button", { name: "Delete remote" }).click();
      await p.getByRole("alertdialog").waitFor();
      await settle(p, 300);
    },
  ],
  ["08-transfer-no-checksum", {}, async (p) => cryptTransfer(p)],
  [
    "09-transfer-checksum-error-dark",
    { dark: true },
    async (p) => cryptTransfer(p, { checksum: true }),
  ],
  [
    "10-bisync-no-checksum",
    {},
    async (p) => {
      await bisyncForm(p, false);
      await p.locator("#run-a-path").fill("/srv/docs");
      await p.locator("#run-b-remote").click();
      await p.getByRole("option", { name: /^Vault/ }).click();
      await p.locator("#run-b-path").fill("documents");
      await p.locator("#run-b-path").blur();
      await settle(p, 300);
      await scrollTo(p, p.getByText("How a run tells that a file changed."), 120);
    },
  ],
  [
    "11-delete-encrypted",
    {},
    async (p) => {
      const { remotes } = await seedIds(p);
      await open(p, `/remotes/${remotes["Vault"]}`, 900);
      await p.getByRole("button", { name: "Delete remote" }).click();
      await p.getByRole("alertdialog").waitFor();
      await settle(p, 300);
    },
  ],
];

// cryptSet takes the encrypted remote shots. It signs in once and reuses
// the session for the dark and phone-width pages (repeated sign-ins hit
// the login rate limit).
async function cryptSet(browser) {
  const first = await newPage(browser);
  await signIn(first);
  const storageState = await first.context().storageState();
  await first.context().close();
  for (const [name, opts, go, full] of cryptShots) {
    if (!wanted(name)) continue;
    const p = await newPage(browser, { ...opts, storageState });
    await go(p);
    await shot(p, name, full ? { full: true } : undefined);
    await p.context().close();
  }
}

// The remote types shots. They expect the dev seed
// (internal/devseed/remote_types_data.go): the SMB remote "NAS share" with
// a copy job into "B2 offsite", and nas-01 able to run the new types. No
// credential typed here is real.

// typeForm opens the new-remote form of a type and fills it: fields maps
// a label to a value, switches lists switch labels to turn on.
async function typeForm(page, type, { name, fields = {}, switches = [], advanced = false }) {
  await open(page, `/remotes/new?type=${type}`);
  await page.getByLabel("Name").first().fill(name);
  // A label starts with the field's name; optional ones end in "(optional)".
  const escape = (t) => t.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  for (const [label, value] of Object.entries(fields))
    await page
      .getByLabel(new RegExp(`^${escape(label)}`))
      .first()
      .fill(value);
  for (const label of switches) await page.getByRole("switch", { name: label }).click();
  if (advanced) await page.getByRole("button", { name: /Advanced options/ }).click();
  // Back to the top, with nothing focused or hovered.
  await page.mouse.move(0, 0);
  await page.evaluate(() => {
    window.document.activeElement?.blur();
    window.scrollTo({ top: 0 });
  });
  await settle(page, 300);
}

const smbForm = (p) =>
  typeForm(p, "smb", {
    name: "Office share",
    fields: {
      Host: "fileserver.lan",
      User: "backup",
      Password: "demo-password",
      Share: "backups/office",
    },
    advanced: true,
  });

const ftpForm = (p) =>
  typeForm(p, "ftp", {
    name: "Old FTP mirror",
    fields: { Host: "ftp.example.org", User: "anonymous", "Base path": "/pub/mirror" },
    switches: ["Explicit FTPS"],
  });

// A made-up key: the same shape as Google's, with nothing real in it.
const demoKey = `{
  "type": "service_account",
  "project_id": "syncr-demo",
  "private_key_id": "0000000000000000000000000000000000000000",
  "private_key": "-----BEGIN PRIVATE KEY-----\\nDEMO-ONLY-NOT-A-REAL-KEY\\n-----END PRIVATE KEY-----\\n",
  "client_email": "syncr-backups@syncr-demo.iam.gserviceaccount.com",
  "token_uri": "https://oauth2.googleapis.com/token"
}`;

const remoteTypesShots = [
  ["01-type-picker", { height: 1000 }, async (p) => open(p, "/remotes/new", 600)],
  ["02-smb-form", tall, smbForm],
  [
    "03-azure-form",
    { height: 1160 },
    (p) =>
      typeForm(p, "azureblob", {
        name: "Azure cold storage",
        fields: {
          "Storage account": "syncrdemo",
          "Account key": "demo-account-key",
          Container: "cold-archive/office",
        },
        advanced: true,
      }),
  ],
  [
    "04-gcs-form",
    tall,
    (p) =>
      typeForm(p, "gcs", {
        name: "GCS offsite",
        fields: { "Service account key (JSON)": demoKey, Bucket: "syncr-offsite/office" },
      }),
  ],
  [
    "05-s3-providers",
    tall,
    async (p) => {
      await typeForm(p, "s3", { name: "Hetzner archive" });
      await p.getByRole("combobox", { name: "Provider" }).click();
      await p.getByRole("listbox").waitFor();
      await settle(p, 300);
    },
  ],
  [
    "06-transfer-no-checksum",
    {},
    async (p) => {
      await open(p, "/jobs/new");
      await pick(p, /^Worker/, /^nas-01/);
      await p.locator("#run-src-remote").click();
      await p.getByRole("option", { name: /^NAS share/ }).click();
      await p.locator("#run-src-path").fill("Documents");
      await p.locator("#run-dst-remote").click();
      await p.getByRole("option", { name: /^B2 offsite/ }).click();
      await p.locator("#run-dst-path").fill("nas-share/documents");
      await p.locator("#run-dst-path").blur();
      await settle(p, 300);
      await scrollTo(p, p.getByText("What", { exact: true }), 24);
    },
  ],
  ["07-ftp-form-mobile", { width: 390, height: 844 }, ftpForm, true],
  ["08-type-picker-dark", { height: 1000, dark: true }, async (p) => open(p, "/remotes/new", 600)],
  ["09-smb-form-dark-mobile", { width: 390, height: 844, dark: true }, smbForm, true],
];

// remoteTypesSet takes the remote types shots, signed in once.
async function remoteTypesSet(browser) {
  const first = await newPage(browser);
  await signIn(first);
  const storageState = await first.context().storageState();
  await first.context().close();
  for (const [name, opts, go, full] of remoteTypesShots) {
    if (!wanted(name)) continue;
    const p = await newPage(browser, { ...opts, storageState });
    await go(p);
    await shot(p, name, full ? { full: true } : undefined);
    await p.context().close();
  }
}

// scrollToPanel scrolls the panel titled title to the top of the viewport.
async function scrollToPanel(page, title) {
  await scrollTo(page, page.getByRole("heading", { name: title, exact: true }), 72);
  await settle(page, 300);
}

// The dashboard shots: the overview with the run time and queue wait
// charts, the breakdowns by kind, worker and failure reason, the
// schedules' health and the repositories' growth, in light and dark, and
// the whole page at phone width.
const dashboardShots = [
  ["01-overview", {}, (p) => dashboardAt(p, "7d")],
  [
    "02-run-time-and-wait",
    {},
    async (p) => {
      await dashboardAt(p, "7d");
      await scrollToPanel(p, "Activity");
      await p.mouse.wheel(0, 380);
      await settle(p, 400);
    },
  ],
  [
    "03-breakdowns",
    {},
    async (p) => {
      await dashboardAt(p, "30d");
      await scrollToPanel(p, "By job kind");
    },
  ],
  [
    "04-schedules-and-repositories",
    {},
    async (p) => {
      await dashboardAt(p, "30d");
      await scrollToPanel(p, "Schedules");
    },
  ],
  ["05-full-dark", { dark: true }, (p) => dashboardAt(p, "30d"), true],
  ["06-mobile", { width: 390, height: 844 }, (p) => dashboardAt(p, "7d"), true],
];

// dashboardAt opens the dashboard over a range ("7d", "30d").
async function dashboardAt(page, range) {
  await page.goto(`${base}/?range=${range}`);
  await settle(page, 900);
}

// dashboardSet signs in once and reuses the session for every shot.
async function dashboardSet(browser) {
  const first = await newPage(browser);
  await signIn(first);
  const storageState = await first.context().storageState();
  await first.context().close();
  for (const [name, opts, go, full] of dashboardShots) {
    if (!wanted(name)) continue;
    const p = await newPage(browser, { ...opts, storageState });
    await go(p);
    await shot(p, name, full ? { full: true } : undefined);
    await p.context().close();
  }
}

// The docs in the controller: the viewer signed out and in, search, copy
// buttons, What's new, a help link, the phone layout, the 404 and the
// release notes. Run it against a controller built as a release (for
// example -X .../version.version=v2.3.0), so the version label and the
// What's new notice appear.
const seenNews = { "syncr-whats-new": "v2.3.0" };
const docsShots = [
  ["01-index-signed-out", { signedOut: true }, async (p) => open(p, "/docs", 600)],
  ["02-restic-dark", { dark: true, init: seenNews }, async (p) => open(p, "/docs/restic", 600)],
  [
    "03-search",
    { init: seenNews },
    async (p) => {
      await open(p, "/docs", 400);
      await p.keyboard.press("/");
      const input = p.getByRole("combobox", { name: "Search the docs" });
      await input.pressSequentially("setup code", { delay: 30 });
      await p.getByRole("option").first().waitFor();
      await settle(p, 400);
    },
  ],
  [
    "04-copy-button",
    { init: seenNews, clipboard: true },
    async (p) => {
      await open(p, "/docs/deployment#first-start", 600);
      const block = p.locator(".doc-code").first();
      await block.getByRole("button", { name: /Copy/ }).click();
      await p.getByText("Copied").first().waitFor();
      await settle(p, 100);
    },
  ],
  ["05-whats-new", {}, async (p) => (await p.goto(`${base}/?range=7d`), settle(p, 900))],
  [
    "06-help-link-smb",
    { init: seenNews },
    async (p) => {
      await open(p, "/remotes/new?type=smb", 600);
      await p.getByRole("link", { name: /^Help: Remotes/ }).hover();
      await settle(p, 300);
    },
  ],
  [
    "07-phone-contents",
    { width: 390, height: 844, init: seenNews },
    async (p) => {
      await open(p, "/docs/bisync", 600);
      await p.getByRole("button", { name: "Contents" }).click();
      await p.getByRole("dialog").waitFor();
      await settle(p, 400);
    },
  ],
  ["08-not-found", { init: seenNews }, async (p) => open(p, "/docs/no-such-page", 600)],
  ["09-release-notes", { init: seenNews }, async (p) => open(p, "/docs/releases/v2.3.0", 600)],
];

// docsSet takes the docs shots, signed in once (01 is signed out).
async function docsSet(browser) {
  const first = await newPage(browser);
  await signIn(first);
  const storageState = await first.context().storageState();
  await first.context().close();
  for (const [name, { signedOut, clipboard, ...opts }, go] of docsShots) {
    if (!wanted(name)) continue;
    const p = await newPage(browser, {
      ...opts,
      storageState: signedOut ? undefined : storageState,
    });
    if (clipboard)
      await p.context().grantPermissions(["clipboard-read", "clipboard-write"], { origin: base });
    await go(p);
    await shot(p, name);
    await p.context().close();
  }
}

// The schedule list: groups, filters, a selection with its actions, the
// section menu, group dialogs, the form's group and a schedule's page. The
// seed puts the admin's schedules in three groups (Photos, Office, NAS).
// A fresh seeded controller is needed: the last shot creates a group of
// its own to show its deletion (never a seed's).
async function schedulesAt(page, query = "") {
  await open(page, `/schedules${query}`, 700);
  await page.getByRole("table", { name: "Schedules" }).waitFor();
}

// sectionMenu opens the menu on a section's heading.
async function sectionMenu(page, title) {
  await page.getByRole("button", { name: `Actions for ${title}`, exact: true }).click();
  await page.getByRole("menu").waitFor();
  await settle(page, 200);
}

const schedulesShots = [
  ["01-groups", {}, (p) => schedulesAt(p)],
  ["02-groups-dark", { dark: true }, (p) => schedulesAt(p)],
  [
    "03-filters",
    {},
    async (p) => {
      await schedulesAt(p);
      await p.getByRole("searchbox", { name: /Search/ }).pressSequentially("photos", { delay: 30 });
      await settle(p, 600);
    },
  ],
  [
    "04-selection",
    {},
    async (p) => {
      await schedulesAt(p);
      for (const name of ["Old laptop weekly backup", "Office docs hourly"])
        await p.getByRole("checkbox", { name: `Select ${name}` }).click();
      await p
        .getByRole("region", { name: "Selected schedules" })
        .getByRole("button", { name: "Move to group" })
        .click();
      await p.getByRole("menu").waitFor();
      await settle(p, 300);
    },
  ],
  ["05-needs-attention", {}, (p) => schedulesAt(p, "?status=attention&by=status")],
  ["06-by-worker", {}, (p) => schedulesAt(p, "?by=target")],
  [
    "07-section-menu",
    {},
    async (p) => {
      await schedulesAt(p);
      await sectionMenu(p, "Photos");
    },
  ],
  [
    "08-new-group",
    {},
    async (p) => {
      await schedulesAt(p);
      await p.getByRole("checkbox", { name: "Select Old laptop weekly backup" }).click();
      await p
        .getByRole("region", { name: "Selected schedules" })
        .getByRole("button", { name: "Move to group" })
        .click();
      await p.getByRole("menuitem", { name: "New group…" }).click();
      await p.getByRole("dialog").getByLabel("Name").pressSequentially("Laptops", { delay: 30 });
      await settle(p, 300);
    },
  ],
  [
    "09-form-group",
    {},
    async (p) => {
      await schedulesAt(p);
      await sectionMenu(p, "Photos");
      await p.getByRole("menuitem", { name: "New schedule in this group" }).click();
      await settle(p, 700);
    },
  ],
  [
    "10-schedule-page",
    {},
    async (p) => {
      await schedulesAt(p);
      await p.getByRole("row", { name: "Nightly photos → B2", exact: true }).click();
      await settle(p, 900);
    },
  ],
  ["11-phone", { width: 390, height: 844 }, (p) => schedulesAt(p), true],
  // Last: it leaves a group of its own behind (the delete is not confirmed).
  [
    "12-delete-group",
    {},
    async (p) => {
      await schedulesAt(p);
      await p.getByRole("button", { name: "New group" }).click();
      await p.getByRole("dialog").getByLabel("Name").fill("Old machines");
      await p.getByRole("dialog").getByRole("button", { name: "Create group" }).click();
      await p.getByRole("dialog").waitFor({ state: "detached" });
      await p.getByRole("checkbox", { name: "Select Old laptop weekly backup" }).click();
      await p
        .getByRole("region", { name: "Selected schedules" })
        .getByRole("button", { name: "Move to group" })
        .click();
      await p.getByRole("menuitem", { name: "Old machines" }).click();
      await settle(p, 600);
      await p.getByRole("button", { name: "Clear selection" }).click();
      await sectionMenu(p, "Old machines");
      await p.getByRole("menuitem", { name: "Delete group…" }).click();
      await p.getByRole("alertdialog").waitFor();
      await settle(p, 300);
    },
  ],
];

// schedulesSet signs in once and reuses the session for every shot. The
// browser is in the seed's zone, so a new schedule's default zone is too.
async function schedulesSet(browser) {
  const first = await newPage(browser);
  await signIn(first);
  const storageState = await first.context().storageState();
  await first.context().close();
  for (const [name, opts, go, full] of schedulesShots) {
    if (!wanted(name)) continue;
    const p = await newPage(browser, { ...opts, storageState, timezoneId: "Europe/Berlin" });
    await go(p);
    await shot(p, name, full ? { full: true } : undefined);
    await p.context().close();
  }
}

// The restic maintenance shots. They expect the dev seed
// (internal/devseed/maintenance_data.go): NAS documents measured an hour
// before the seed, its maintenance jobs on nas-01 (a prune that met a lock
// of ada-laptop, the unlock, a prune that needed the index repaired, the
// repair, a forget and a tag) and its snapshots after them (one forgotten,
// one retagged keep).

// nasDocs opens the NAS documents repository's page and returns its ID.
async function nasDocs(page) {
  const { repos } = await seedIds(page);
  const repo = repos["NAS documents"];
  await open(page, `/repositories/${repo}`, 700);
  await page.getByRole("group", { name: "Data in snapshots" }).waitFor();
  return repo;
}

// maintenanceMenu opens the repository's Maintenance menu and, with item,
// the dialog of that item.
async function maintenanceMenu(page, item) {
  await page.getByRole("button", { name: "Maintenance" }).click();
  await page.getByRole("menu").waitFor();
  if (item) {
    await page.getByRole("menuitem", { name: item }).click();
    await page.getByRole("dialog").waitFor();
  }
  await settle(page, 300);
}

// cachedSnapshots is a repository's cached snapshot list, newest first.
async function cachedSnapshots(page, repoId) {
  const { snapshots = [] } = await api(page, "ResticService/ListSnapshots", {
    repositoryId: repoId,
  });
  return snapshots.toSorted((a, b) => Date.parse(b.time) - Date.parse(a.time));
}

// selectSnapshots brings the snapshot list to the top of the page, ticks
// the snapshots and opens the selection's action (Edit tags…, Forget…).
async function selectSnapshots(page, snapshots, action) {
  await scrollTo(page, page.getByRole("tab", { name: "Snapshots" }), 24);
  for (const s of snapshots)
    await page.getByRole("checkbox", { name: `Select snapshot ${s.id.slice(0, 8)}` }).click();
  await page
    .getByRole("region", { name: "Selected snapshots" })
    .getByRole("button", { name: action })
    .click();
  await page.getByRole("dialog").waitFor();
  await settle(page, 300);
}

// maintenanceJob opens the newest job of kind on NAS documents that match
// accepts.
async function maintenanceJob(page, kind, match = () => true) {
  const { repos } = await seedIds(page);
  const { jobs = [] } = await api(page, "JobService/ListJobs", {
    repositoryId: repos["NAS documents"],
    kinds: [kind],
    pageSize: 100,
  });
  const job = jobs.find(match);
  if (!job) throw new Error(`no ${kind} job on NAS documents`);
  await open(page, `/jobs/${job.id}`, 700);
}

const maintenanceShots = [
  ["01-repository-size", {}, async (p) => nasDocs(p)],
  [
    "02-maintenance-menu",
    {},
    async (p) => {
      await nasDocs(p);
      await maintenanceMenu(p);
    },
  ],
  [
    "03-unlock-dialog",
    {},
    async (p) => {
      await nasDocs(p);
      await maintenanceMenu(p, "Remove stale locks…");
      await p.getByRole("checkbox", { name: /Remove all locks/ }).click();
      await settle(p, 300);
    },
  ],
  [
    "04-forget-selection",
    {},
    async (p) => {
      const snaps = await cachedSnapshots(p, await nasDocs(p));
      await selectSnapshots(p, snaps.slice(2, 5), /^Forget 3 snapshots/);
    },
  ],
  [
    "05-tag-dialog",
    {},
    async (p) => {
      // The retagged snapshot (keep) and the one after it: keep is added to
      // the one that lacks it.
      const snaps = await cachedSnapshots(p, await nasDocs(p));
      const kept = snaps.findIndex((s) => s.tags?.includes("keep"));
      await selectSnapshots(p, snaps.slice(kept - 1, kept + 1), "Edit tags…");
      await p.locator("#tags-add").pressSequentially("keep", { delay: 30 });
      await p.keyboard.press("Enter");
      await settle(p, 300);
    },
  ],
  [
    "06-job-locked",
    {},
    async (p) =>
      maintenanceJob(
        p,
        "restic_prune",
        (j) => j.error?.code === "JOB_ERROR_CODE_REPOSITORY_LOCKED",
      ),
  ],
  [
    "07-job-tag-result",
    {},
    async (p) => {
      await maintenanceJob(p, "restic_tag");
      await p.getByRole("heading", { name: "Tag result" }).waitFor();
    },
  ],
];

// maintenanceSet signs in once and reuses the session for every shot.
async function maintenanceSet(browser) {
  const first = await newPage(browser);
  await signIn(first);
  const storageState = await first.context().storageState();
  await first.context().close();
  for (const [name, opts, go, full] of maintenanceShots) {
    if (!wanted(name)) continue;
    const p = await newPage(browser, { ...opts, storageState });
    await go(p);
    await shot(p, name, full ? { full: true } : undefined);
    await p.context().close();
  }
}

// The restic copy shots. They expect the dev seed
// (internal/devseed/copy_data.go): Offsite B2 holds copies of NAS
// documents, made on nas-01 by three copies by hand (the first copied every
// snapshot, the second skipped them all, the third met a lock of ada-laptop
// in NAS documents) and the Daily offsite copy schedule.

// copyJob opens the copy by hand into Offsite B2 that match accepts, the
// oldest first.
async function copyJob(page, match) {
  const { repos } = await seedIds(page);
  const { jobs = [] } = await api(page, "JobService/ListJobs", {
    repositoryId: repos["Offsite B2"],
    kinds: ["restic_copy"],
    pageSize: 100,
  });
  const job = jobs.toReversed().find((j) => !j.scheduleId && match(j));
  if (!job) throw new Error("no such copy into Offsite B2");
  await open(page, `/jobs/${job.id}`, 700);
}

const copyShots = [
  [
    "01-copy-editor",
    tall,
    async (p) => {
      const { repos } = await seedIds(p);
      await open(p, `/jobs/new?kind=restic_copy&repository=${repos["NAS documents"]}`, 700);
      await pick(p, /^Worker/, /^nas-01/);
      await pick(p, /^To$/, /^Offsite B2/);
      await scrollTo(p, p.getByRole("heading", { name: "What kind of job" }));
    },
  ],
  [
    "02-copy-menu",
    tall,
    async (p) => {
      await nasDocs(p);
      await p.locator('button[aria-haspopup="menu"]', { hasText: /^Copy$/ }).click();
      await p.getByRole("menu").waitFor();
      await settle(p, 300);
    },
  ],
  [
    "03-copy-result",
    {},
    async (p) => {
      await copyJob(p, (j) => j.status === "JOB_STATUS_SUCCEEDED");
      const card = p.getByRole("heading", { name: "Copy result" });
      await card.waitFor();
      await scrollTo(p, card, 160);
    },
  ],
  [
    "04-copy-locked",
    {},
    async (p) => {
      await copyJob(p, (j) => j.error?.code === "JOB_ERROR_CODE_REPOSITORY_LOCKED");
      await p.getByRole("button", { name: "Remove stale locks from NAS documents…" }).waitFor();
      await settle(p, 300);
    },
  ],
  ["05-schedules", tall, (p) => schedulesAt(p)],
  [
    "06-chunker-params",
    {},
    async (p) => {
      await open(p, "/repositories/new", 600);
      await p.locator("#repo-name").fill("Offsite archive");
      await p
        .locator("#repo-desc")
        .fill("Copies of the NAS documents, with backups of the office PCs beside them.");
      await pick(p, /^Copy chunker parameters from/, /^NAS documents/);
      await pick(p, "Remote", /^Cloudflare R2/);
      await p.locator("#repo-path").fill("restic/offsite-archive");
      await settle(p, 300);
    },
  ],
];

// copySet signs in once and reuses the session for every shot.
async function copySet(browser) {
  const first = await newPage(browser);
  await signIn(first);
  const storageState = await first.context().storageState();
  await first.context().close();
  for (const [name, opts, go, full] of copyShots) {
    if (!wanted(name)) continue;
    const p = await newPage(browser, { ...opts, storageState });
    await go(p);
    await shot(p, name, full ? { full: true } : undefined);
    await p.context().close();
  }
}

// The README shots: one page per feature from the same seeded controller,
// each in light and dark so the README can follow the reader's theme.
const readmeShots = [
  ["dashboard", async (p) => (await p.goto(`${base}/?range=7d`), settle(p, 900))],
  [
    "job-live",
    async (p) => {
      await openRow(p, "/jobs", "Running");
      await p.waitForTimeout(4000);
    },
  ],
  [
    "snapshot-browser",
    async (p) => {
      await openSnapshot(p, "Photos vault", ["srv", "photos", "2026"]);
      for (const n of ["01", "02", "03"])
        await p.getByRole("checkbox", { name: `Select ${n}` }).click();
      await settle(p, 300);
    },
  ],
  ["schedule", async (p) => openRow(p, "/schedules", "Nightly photos")],
  ["workers", async (p) => (await p.goto(`${base}/workers`), settle(p))],
  ["files", async (p) => workerFiles(p, "/srv", { measure: true, select: ["photos", "docs"] })],
];

// readme takes every README shot at 1440×900, light then dark.
async function readme(browser) {
  for (const v of [
    { suffix: "", dark: false },
    { suffix: "-dark", dark: true },
  ]) {
    const p = await newPage(browser, { dark: v.dark });
    await signIn(p);
    for (const [name, go] of readmeShots) {
      if (!wanted(name)) continue;
      await go(p);
      await shot(p, name + v.suffix);
    }
    await p.context().close();
  }
}

async function main() {
  await mkdir(outDir, { recursive: true });
  const browser = await chromium.launch({ executablePath, args: ["--no-sandbox"] });
  try {
    if (set === "readme") {
      await readme(browser);
      return;
    }
    if (set === "m6") {
      await m6(browser);
      return;
    }
    if (set === "hooks") {
      await hooks(browser);
      return;
    }
    if (set === "bisync") {
      await bisync(browser);
      return;
    }
    if (set === "browser") {
      await browserSet(browser);
      return;
    }
    if (set === "remote-backup") {
      await remoteBackupSet(browser);
      return;
    }
    if (set === "crypt") {
      await cryptSet(browser);
      return;
    }
    if (set === "schedules") {
      await schedulesSet(browser);
      return;
    }
    if (set === "docs") {
      await docsSet(browser);
      return;
    }
    if (set === "maintenance") {
      await maintenanceSet(browser);
      return;
    }
    if (set === "copy") {
      await copySet(browser);
      return;
    }
    if (set === "remote-types") {
      await remoteTypesSet(browser);
      return;
    }
    if (set === "dashboard") {
      await dashboardSet(browser);
      return;
    }
    if (set === "m5") {
      await m5(browser);
      return;
    }
    if (set === "m4") {
      await m4(browser);
      return;
    }
    if (setupUrl && wanted("01-setup")) {
      const p = await newPage(browser, { init: mock ? { "syncr.mock.setup": "1" } : undefined });
      await p.goto(`${setupUrl}/setup`);
      await settle(p);
      await shot(p, "01-setup");
      await p.context().close();
    }
    if (wanted("02-login")) {
      const p = await newPage(browser);
      await p.goto(`${base}/login`);
      await settle(p);
      await shot(p, "02-login");
      await p.context().close();
    }

    const variants = [{ suffix: "", width: 1440, height: 900 }];
    if (mobile) variants.push({ suffix: "-mobile", width: 390, height: 844 });
    for (const v of variants) {
      const p = await newPage(browser, v);
      await signIn(p);
      for (const [name, go] of m3Shots) {
        if (!wanted(name)) continue;
        await go(p);
        await shot(p, name + v.suffix);
      }
      await p.context().close();
    }

    if (wanted("04-job-live")) {
      const p = await newPage(browser, { dark: true });
      await signIn(p);
      await openRow(p, "/jobs", "Running");
      await p.waitForTimeout(4000);
      await shot(p, "04-job-live-dark");
      await p.context().close();
    }
  } finally {
    await browser.close();
  }
}

// m4 takes the milestone 4 shots: light at 1440×900, then the dashboard in
// dark and at phone width (and every shot at 390 px with MOBILE=1).
async function m4(browser) {
  const variants = [{ suffix: "", width: 1440, height: 900 }];
  if (mobile) variants.push({ suffix: "-mobile", width: 390, height: 844 });
  for (const v of variants) {
    const p = await newPage(browser, v);
    await signIn(p);
    for (const [name, go] of m4Shots) {
      if (!wanted(name)) continue;
      await go(p);
      await shot(p, name + v.suffix);
    }
    await p.context().close();
  }
  if (wanted("02-dashboard-dark")) {
    const p = await newPage(browser, { dark: true });
    await signIn(p);
    await p.goto(`${base}/?range=7d`);
    await settle(p, 900);
    await shot(p, "02-dashboard-dark");
    await p.context().close();
  }
  if (wanted("14-dashboard-mobile") && !mobile) {
    const p = await newPage(browser, { width: 390, height: 844 });
    await signIn(p);
    await p.goto(`${base}/?range=7d`);
    await settle(p, 900);
    await shot(p, "14-dashboard-mobile");
    await p.context().close();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
