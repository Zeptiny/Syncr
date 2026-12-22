package tools

// DefaultManifest returns the tools pinned by this release of Syncr.
//
// # Bumping a version
//
//  1. Pick the new release. rclone: https://github.com/rclone/rclone/releases,
//     restic: https://github.com/restic/restic/releases.
//  2. Download the release's SHA256SUMS file and check its OpenPGP
//     signature:
//     rclone:  https://downloads.rclone.org/vX.Y.Z/SHA256SUMS (clear-signed;
//     keys at https://rclone.org/KEYS, fingerprint
//     FBF7 37EC E9F8 AB18 604B D2AC 9393 5E02 FF3B 54FA);
//     restic:  https://github.com/restic/restic/releases/download/vX.Y.Z/SHA256SUMS
//     with SHA256SUMS.asc (key https://restic.net/gpg-key-alex.asc,
//     fingerprint CF8F 18F2 8445 7597 3F79 D4E1 91A6 868B D3F7 A907).
//  3. In the Spec below, update Version, and for every platform the URL, the
//     SHA256 (the digest of the archive, copied from SHA256SUMS) and, for
//     zip archives, Entry (rclone's zip nests the binary in a directory named
//     after the release).
//  4. Run `go test ./internal/worker/tools/...` (the manifest is validated
//     offline), then `go test -tags integration ./internal/worker/tools/...`,
//     which downloads the real linux/amd64 archives and runs them, and
//     `make test-integration` for the runners.
//
// Adding a tool, an OS or an architecture is adding a Spec or an Artifact
// entry here; no other code changes. The checksums are compiled in on
// purpose: the worker never trusts a digest fetched at runtime.
func DefaultManifest() Manifest {
	const (
		rcloneVersion = "1.76.1"
		resticVersion = "0.20.0"
		rcloneBase    = "https://downloads.rclone.org/v" + rcloneVersion + "/rclone-v" + rcloneVersion + "-"
		resticBase    = "https://github.com/restic/restic/releases/download/v" + resticVersion + "/restic_" + resticVersion + "_"
	)
	return Manifest{Tools: []Spec{
		{
			Name:           "rclone",
			Version:        rcloneVersion,
			VersionArgs:    []string{"version"},
			VersionPattern: `^rclone v(\S+)`,
			Artifacts: map[Platform]Artifact{
				{OS: "linux", Arch: "amd64"}: {
					URL:    rcloneBase + "linux-amd64.zip",
					SHA256: "76e009a1d5d9325eeec3f9e0f6140c48f7b06a8cc66cec4d8ce8f1024ffa6c31",
					Format: FormatZip,
					Entry:  "rclone-v" + rcloneVersion + "-linux-amd64/rclone",
				},
				{OS: "linux", Arch: "arm64"}: {
					URL:    rcloneBase + "linux-arm64.zip",
					SHA256: "3eef4b7ed3f71f9d8c37ab63939caafb35f61441819bb91c53b4ce5c1181c698",
					Format: FormatZip,
					Entry:  "rclone-v" + rcloneVersion + "-linux-arm64/rclone",
				},
				{OS: "windows", Arch: "amd64"}: {
					URL:    rcloneBase + "windows-amd64.zip",
					SHA256: "dd427474e0cdb8bf1461c742340c893f153ec7bede92e5c1c80659248ec1dfa8",
					Format: FormatZip,
					Entry:  "rclone-v" + rcloneVersion + "-windows-amd64/rclone.exe",
				},
			},
		},
		{
			Name:           "restic",
			Version:        resticVersion,
			VersionArgs:    []string{"version"},
			VersionPattern: `^restic (\S+)`,
			Artifacts: map[Platform]Artifact{
				{OS: "linux", Arch: "amd64"}: {
					URL:    resticBase + "linux_amd64.bz2",
					SHA256: "0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7",
					Format: FormatBzip2,
				},
				{OS: "linux", Arch: "arm64"}: {
					URL:    resticBase + "linux_arm64.bz2",
					SHA256: "1188daded239bccb5952a01d2ad33e77a0d3dc34f9d9fc1e7fdda618d44938ef",
					Format: FormatBzip2,
				},
				{OS: "windows", Arch: "amd64"}: {
					URL:    resticBase + "windows_amd64.zip",
					SHA256: "bba9061c3dce081701ab353ec8cb73a78be73b71a538aad560f2d1067602b7fe",
					Format: FormatZip,
					Entry:  "restic_" + resticVersion + "_windows_amd64.exe",
				},
			},
		},
	}}
}
